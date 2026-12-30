package watch

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"RaiseMyFish/internal/core/reasoner"
)

const (
	maxFrameBytes       = 4 << 20
	maxVisionBytes      = 2 << 20
	maxVisionErrorBytes = 64 << 10
	visionMaxTokens     = 512
	visionTemp          = 0.3
	visionHTTPTimeout   = 30 * time.Second
)

// VisionUsage 是一次视觉调用的 token 用量；字段为 nil 表示服务端没给（未知），不是 0。
type VisionUsage struct {
	InputTokens       *int
	OutputTokens      *int
	CachedInputTokens *int
	Model             string
	Endpoint          string
	RequestID         string
	ErrorCode         string
}

// UsageSink 记录一次视觉调用；成功与失败都要记（与 Brain/ReAct 口径一致）。
//
// usage 在失败时通常为零值（服务端没回），由装配层写成 nil token；
// elapsed 是本次调用耗时，ok 表示是否拿到有效描述。
type UsageSink func(ctx context.Context, usage VisionUsage, ok bool, elapsed time.Duration)

// OpenAIDescriber 以 OpenAI 兼容的 image_url（base64）方式读帧。
// 它不复用 Brain 的纯文本 Provider，避免把视觉语义塞进弹幕请求路径。
type OpenAIDescriber struct {
	endpoint string
	key      string
	model    string
	client   *http.Client
	thinking *visionThinking
	// sink 可选：把每次调用的 token 用量写进账本（O08）。
	sink UsageSink
}

// NewOpenAIDescriber 校验端点与模型；密钥只来自环境。
// sink 为 nil 表示不计账（测试或未启用账本）。
func NewOpenAIDescriber(baseURL, apiKey, model string, client *http.Client, timeout time.Duration, sink UsageSink) (*OpenAIDescriber, error) {
	u, err := url.Parse(baseURL)
	if err != nil || u == nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		strings.TrimSpace(model) == "" || strings.ContainsAny(apiKey, "\r\n") {
		return nil, errors.New("视觉模型端点或模型配置无效")
	}
	loopback := u.Hostname() == "localhost"
	if ip := net.ParseIP(u.Hostname()); ip != nil {
		loopback = ip.IsLoopback()
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !loopback) {
		return nil, errors.New("视觉模型只允许HTTPS或本机HTTP端点")
	}
	if timeout <= 0 {
		timeout = visionHTTPTimeout
	}
	base := http.DefaultClient
	if client != nil {
		base = client
	}
	copied := *base
	copied.Timeout = timeout
	copied.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	u.Path = strings.TrimRight(u.Path, "/") + "/chat/completions"
	d := &OpenAIDescriber{endpoint: u.String(), key: apiKey, model: model, client: &copied, sink: sink}
	if strings.EqualFold(u.Hostname(), "api.deepseek.com") && strings.EqualFold(model, "deepseek-flash") {
		// DeepSeek 默认启用推理，短摘要的输出预算应留给可见描述。
		d.thinking = &visionThinking{Type: "disabled"}
	}
	return d, nil
}

type visionPart struct {
	Type     string      `json:"type"`
	Text     string      `json:"text,omitempty"`
	ImageURL *visionLink `json:"image_url,omitempty"`
}

type visionLink struct {
	URL string `json:"url"`
}

type visionRequest struct {
	Model       string          `json:"model"`
	Messages    []visionMsg     `json:"messages"`
	MaxTokens   int             `json:"max_tokens"`
	Temperature float64         `json:"temperature"`
	Stream      bool            `json:"stream"`
	Thinking    *visionThinking `json:"thinking,omitempty"`
}

type visionThinking struct {
	Type string `json:"type"`
}

type visionMsg struct {
	Role    string       `json:"role"`
	Content []visionPart `json:"content"`
}

type visionUsage struct {
	// 用指针区分「服务端没给」与「给了 0」：前者记 unknown，后者是真实的 0。
	PromptTokens         *int `json:"prompt_tokens"`
	CompletionTokens     *int `json:"completion_tokens"`
	PromptCacheHitTokens *int `json:"prompt_cache_hit_tokens"`
	PromptTokensDetails  *struct {
		CachedTokens *int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
}

type visionResponse struct {
	ID      string `json:"id"`
	Model   string `json:"model"`
	Choices []struct {
		FinishReason string `json:"finish_reason"`
		Message      struct {
			Content *string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	Usage visionUsage `json:"usage"`
}

// Describe 一次请求携带全部帧；模型返回空文本视为失败，不编造描述。
//
// O08：成功与失败都会把 usage 交给 sink —— 视觉调用以前只解析 choices，
// 费用总览里完全看不到这部分开销。
func (d *OpenAIDescriber) Describe(ctx context.Context, frames []string, prompt string) (text string, err error) {
	return d.describe(ctx, len(frames), prompt, func(index int) ([]byte, string, error) {
		return readFrame(frames[index])
	})
}

// Image 是从消息附件读取的图片字节及其媒体类型。
type Image struct {
	Data []byte
	MIME string
}

// DescribeImages 与读帧共用模型协议及用量账本。
func (d *OpenAIDescriber) DescribeImages(ctx context.Context, images []Image, prompt string) (string, error) {
	return d.describe(ctx, len(images), prompt, func(index int) ([]byte, string, error) {
		image := images[index]
		if len(image.Data) == 0 || len(image.Data) > maxFrameBytes {
			return nil, "", errors.New("附件图片大小无效")
		}
		switch image.MIME {
		case "image/jpeg", "image/png", "image/webp", "image/gif":
			return image.Data, image.MIME, nil
		default:
			return nil, "", errors.New("不支持的附件图片格式")
		}
	})
}

func (d *OpenAIDescriber) describe(ctx context.Context, count int, prompt string, read func(int) ([]byte, string, error)) (text string, err error) {
	start := time.Now()
	usage := VisionUsage{Model: d.model, Endpoint: d.endpoint}
	defer func() {
		if d.sink == nil {
			return
		}
		// ctx 可能已被取消（超时/关闭），记账用它也无妨：装配层会脱离取消再落库。
		d.sink(ctx, usage, err == nil, time.Since(start))
	}()
	if strings.TrimSpace(prompt) == "" || count == 0 {
		usage.ErrorCode = "invalid_input"
		return "", errors.New("读帧缺少提示词或帧")
	}
	parts := make([]visionPart, 0, count+1)
	parts = append(parts, visionPart{Type: "text", Text: prompt})
	for index := range count {
		data, mime, err := read(index)
		if err != nil {
			usage.ErrorCode = "read_frame"
			return "", err
		}
		parts = append(parts, visionPart{
			Type:     "image_url",
			ImageURL: &visionLink{URL: "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)},
		})
	}
	payload, err := json.Marshal(visionRequest{
		Model:       d.model,
		Messages:    []visionMsg{{Role: "user", Content: parts}},
		MaxTokens:   visionMaxTokens,
		Temperature: visionTemp,
		Thinking:    d.thinking,
	})
	if err != nil {
		usage.ErrorCode = "marshal_request"
		return "", errors.New("构造视觉模型请求失败")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.endpoint, bytes.NewReader(payload))
	if err != nil {
		usage.ErrorCode = "build_request"
		return "", errors.New("构造视觉模型请求失败")
	}
	req.Header.Set("Content-Type", "application/json")
	if d.key != "" {
		req.Header.Set("Authorization", "Bearer "+d.key)
	}
	res, err := d.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			usage.ErrorCode = "timeout"
			return "", fmt.Errorf("视觉模型调用被中止：%w", ctx.Err())
		}
		usage.ErrorCode = "network"
		return "", errors.New("视觉模型网络请求失败")
	}
	defer func() { _ = res.Body.Close() }()
	if reqID := strings.TrimSpace(res.Header.Get("X-Request-Id")); reqID != "" {
		usage.RequestID = reqID
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		usage.ErrorCode = fmt.Sprintf("http_%d", res.StatusCode)
		if errBody, readErr := io.ReadAll(io.LimitReader(res.Body, maxVisionErrorBytes)); readErr == nil && len(errBody) > 0 {
			var decoded visionResponse
			if json.Unmarshal(errBody, &decoded) == nil {
				applyDecodedVisionUsage(&usage, decoded)
			}
		}
		return "", fmt.Errorf("视觉模型调用失败：HTTP %d", res.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxVisionBytes+1))
	if err != nil {
		usage.ErrorCode = "read_body"
		return "", errors.New("读取视觉模型响应失败")
	}
	if len(body) > maxVisionBytes {
		usage.ErrorCode = "response_too_large"
		return "", errors.New("视觉模型响应过大")
	}
	var decoded visionResponse
	if err := json.Unmarshal(body, &decoded); err != nil {
		usage.ErrorCode = "parse_response"
		return "", errors.New("视觉模型响应格式无法识别")
	}
	// 先记用量：即使后面发现 choices 异常，这次调用也已经产生了费用。
	applyDecodedVisionUsage(&usage, decoded)
	if len(decoded.Choices) != 1 || decoded.Choices[0].Message.Content == nil {
		usage.ErrorCode = "no_choices"
		return "", errors.New("视觉模型响应缺少描述")
	}
	text = strings.TrimSpace(*decoded.Choices[0].Message.Content)
	// 检测到长度截断时只保留完整句，避免将半句话当成观察事实。
	if reasoner.OutputTruncated(decoded.Choices[0].FinishReason, reasoner.Usage{CompletionTokens: usage.OutputTokens}, visionMaxTokens) {
		i := strings.LastIndexAny(text, "。！？!?")
		if i < 0 {
			usage.ErrorCode = "truncated"
			return "", errors.New("视觉描述被截断")
		}
		_, size := utf8.DecodeRuneInString(text[i:])
		text = text[:i+size]
	}
	if text == "" {
		usage.ErrorCode = "empty_output"
		return "", errors.New("视觉模型返回空描述")
	}
	return text, nil
}

func applyDecodedVisionUsage(usage *VisionUsage, decoded visionResponse) {
	if id := strings.TrimSpace(decoded.ID); id != "" {
		usage.RequestID = id
	}
	if model := strings.TrimSpace(decoded.Model); model != "" {
		usage.Model = model
	}
	inputTokens := positiveTokens(decoded.Usage.PromptTokens)
	outputTokens := positiveTokens(decoded.Usage.CompletionTokens)
	var cachedTokens *int
	if decoded.Usage.PromptTokensDetails != nil && decoded.Usage.PromptTokensDetails.CachedTokens != nil {
		cachedTokens = positiveTokens(decoded.Usage.PromptTokensDetails.CachedTokens)
	} else if decoded.Usage.PromptCacheHitTokens != nil {
		cachedTokens = positiveTokens(decoded.Usage.PromptCacheHitTokens)
	}
	if inputTokens != nil && cachedTokens != nil && *cachedTokens > *inputTokens {
		cachedTokens = nil
	}
	usage.InputTokens = inputTokens
	usage.OutputTokens = outputTokens
	usage.CachedInputTokens = cachedTokens
}

// positiveTokens 把负数/越界 token 当作未知（nil），不让脏数据进账本。
func positiveTokens(n *int) *int {
	if n == nil || *n < 0 || int64(*n) > 2147483647 {
		return nil
	}
	return n
}

func readFrame(path string) ([]byte, string, error) {
	var mime string
	switch strings.ToLower(filepath.Ext(path)) {
	case ".jpg", ".jpeg":
		mime = "image/jpeg"
	case ".png":
		mime = "image/png"
	case ".webp":
		// 评论图床常见 webp；data URI 直接带 image/webp 即可。
		mime = "image/webp"
	default:
		return nil, "", fmt.Errorf("不支持的帧格式：%s", filepath.Ext(path))
	}
	info, err := os.Stat(path)
	if err != nil || info.Size() == 0 {
		return nil, "", fmt.Errorf("读取帧失败：%s", filepath.Base(path))
	}
	if info.Size() > maxFrameBytes {
		return nil, "", fmt.Errorf("帧文件过大：%s", filepath.Base(path))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, "", fmt.Errorf("读取帧失败：%s", filepath.Base(path))
	}
	return data, mime, nil
}
