package reasoner

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
)

// FilterImageURLs 限制本轮图片数与单链接长度，不接受凭据和非 HTTP(S) 链接。
func FilterImageURLs(raw []string) []string {
	var out []string
	for _, s := range raw {
		s = strings.TrimSpace(s)
		if len(s) > 2048 || strings.ContainsAny(s, " \\\r\n\t") {
			continue
		}
		u, err := url.Parse(s)
		if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") || slices.Contains(out, s) {
			continue
		}
		out = append(out, s)
		if len(out) == 4 {
			break
		}
	}
	return out
}

// TurnImages 由单轮串行调用共享。拒绝多模态后，本轮后续步骤只发文本。
type TurnImages struct{ URLs []string }

func (v *TurnImages) Attach(messages []Message) []Message {
	if v == nil || len(v.URLs) == 0 {
		return messages
	}
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "user" {
			messages = slices.Clone(messages)
			messages[i].ImageURLs = v.URLs
			break
		}
	}
	return messages
}
func (v *TurnImages) Reject(err error) bool {
	if v == nil || len(v.URLs) == 0 || err == nil {
		return false
	}
	var e *Error
	if !errors.As(err, &e) {
		return false
	}
	switch strings.TrimPrefix(e.Code, "provider_") {
	case "http_400", "http_415", "http_422", "unsupported_image", "unsupported_image_input", "unsupported_multimodal", "multimodal_not_supported", "vision_unsupported":
		v.URLs = nil
		return true
	}
	return false
}
func (v *TurnImages) Generate(ctx context.Context, model Reasoner, r Request) (Response, error) {
	if v == nil || len(v.URLs) == 0 {
		return model.Generate(ctx, r)
	}
	with := r
	with.ImageURLs = v.URLs
	with.Messages = v.Attach(r.Messages)
	resp, err := model.Generate(ctx, with)
	if ctx.Err() == nil && v.Reject(err) {
		return model.Generate(ctx, r)
	}
	return resp, err
}
