package bilibili

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"time"

	"RaiseMyFish/internal/collector/dm"
	"RaiseMyFish/internal/collector/msgfeed"
)

// 仅观察入站查询，复用客户端的签名、分页、凭据快照和响应大小限制。
type inboundTransport struct{ http.RoundTripper }

func inboundHTTP(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, Transport: inboundTransport{http.DefaultTransport}}
}

func (t inboundTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.RoundTripper.RoundTrip(req)
	if err != nil || req.Method != http.MethodGet || resp.StatusCode != http.StatusOK {
		return resp, err
	}
	switch req.URL.Path {
	case "/session_svr/v1/session_svr/get_sessions", "/svr_sync/v1/svr_sync/fetch_session_msgs", "/x/msgfeed/at", "/x/msgfeed/reply":
	default:
		return resp, nil
	}
	const limit = 1 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	_ = resp.Body.Close()
	if err != nil || len(body) > limit {
		return nil, errors.New("入站响应读取失败或超限")
	}
	switch req.URL.Path {
	case "/x/msgfeed/at", "/x/msgfeed/reply":
		msgfeed.CaptureContext(req.Context(), body)
	default:
		body = dm.DecodeMedia(req.Context(), req.URL.Query().Get("talker_id"), body)
	}
	if len(body) > limit {
		return nil, errors.New("入站响应转换超限")
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	resp.ContentLength = int64(len(body))
	return resp, nil
}
