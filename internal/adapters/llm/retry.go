package llm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"RaiseMyFish/internal/core/reasoner"
)

// 四区布局以消息下标（从零开始）标记断点。仅通过扩展头传递，不影响兼容接口正文。
func breakpointHeader(points []int, n int) string {
	seen := make(map[int]bool)
	var indices []int
	for _, v := range points {
		if v >= 0 && v < n && !seen[v] {
			indices = append(indices, v)
			seen[v] = true
		}
	}
	sort.Ints(indices)
	values := make([]string, len(indices))
	for i, v := range indices {
		values[i] = strconv.Itoa(v)
	}
	return strings.Join(values, ",")
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func retryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if seconds, err := strconv.ParseUint(value, 10, 63); err == nil {
		return time.Duration(min(seconds, uint64((1<<63-1)/time.Second))) * time.Second
	}
	if date, err := http.ParseTime(value); err == nil {
		return max(0, date.Sub(now))
	}
	return 0
}

func transient(err error) bool {
	var n net.Error
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNREFUSED) || errors.As(err, &n) && n.Timeout()
}

func (c *OpenAI) reportPrompt(estimated, actual int) {
	if c.onPromptUsage != nil && actual > 0 {
		c.onPromptUsage(estimated, actual)
	}
}

func (c *OpenAI) post(ctx context.Context, raw []byte, points string, estimate int) ([]byte, http.Header, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, nil, &reasoner.Error{Code: classifyNet(err), Cause: err}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(raw))
		if err != nil {
			return nil, nil, fmt.Errorf("创建 LLM 请求：%w", err)
		}
		req.Header.Set("Content-Type", "application/json")
		if strings.TrimSpace(c.apiKey) != "" {
			req.Header.Set("Authorization", "Bearer "+c.apiKey)
		}
		if points != "" {
			req.Header.Set("X-RMF-Cache-Breakpoints", points)
		}
		data, header, failure := c.attempt(req)
		if failure == nil {
			return data, header, nil
		}
		if len(data) > 0 {
			_, _, _, prompt, completion := parseErrorResponseMeta(data, header, c.model)
			c.reportPrompt(estimate, prompt)
			// 已计量的服务端失败必须携带原始请求 ID 和用量交由上层记账、重试。
			if strings.HasPrefix(failure.Code, "http_5") && (prompt > 0 || completion > 0) {
				return data, header, failure
			}
		}
		if !failure.Retryable || attempt >= c.retries || ctx.Err() != nil {
			return data, header, failure
		}
		base := c.backoff << attempt
		delay := max(base+rand.N(base/2+1), retryAfter(header.Get("Retry-After"), time.Now()))
		if err := c.sleep(ctx, delay); err != nil {
			return data, header, &reasoner.Error{Code: classifyNet(err), Cause: err}
		}
	}
}

func (c *OpenAI) attempt(req *http.Request) ([]byte, http.Header, *reasoner.Error) {
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, nil, &reasoner.Error{Code: classifyNet(err), Retryable: transient(err), Cause: err}
	}
	defer resp.Body.Close()
	const maxResponseBytes = 2 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	status := resp.StatusCode
	if status < 200 || status >= 300 {
		return data, resp.Header, &reasoner.Error{Code: fmt.Sprintf("http_%d", status), Retryable: status == 429 || status >= 500 && status < 600, Cause: err}
	}
	if err != nil {
		return nil, resp.Header, &reasoner.Error{Code: "read_body", Retryable: transient(err), Cause: err}
	}
	if len(data) > maxResponseBytes {
		return nil, resp.Header, &reasoner.Error{Code: "response_too_large"}
	}
	return data, resp.Header, nil
}
