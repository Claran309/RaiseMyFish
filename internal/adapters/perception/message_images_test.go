package perceptionadapter

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/watch"
)

type attachmentTestTransport func(*http.Request) (*http.Response, error)

func (f attachmentTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestMessageImagesSendBytesAndKeepPartialEvidence(t *testing.T) {
	var pngBytes bytes.Buffer
	if err := png.Encode(&pngBytes, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Content []struct {
					Type  string
					Image struct {
						URL string
					} `json:"image_url"`
				}
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		wantImage := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes.Bytes())
		if len(body.Messages) != 1 || len(body.Messages[0].Content) != 2 || body.Messages[0].Content[1].Image.URL != wantImage {
			t.Error("视觉模型必须收到原始 PNG 字节，且只有成功读取的图片")
		}
		fmt.Fprint(w, `{"choices":[{"message":{"content":"一张透明图"}}]}`)
	}))
	defer model.Close()
	vision, err := watch.NewOpenAIDescriber(model.URL, "synthetic", "vision", nil, time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	reader := NewMessageImages(vision)
	var requested []string
	reader.client.Transport = attachmentTestTransport(func(r *http.Request) (*http.Response, error) {
		requested = append(requested, r.URL.Path)
		if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
			t.Error("下载附图不应携带账号或模型凭据")
		}
		switch r.URL.Path {
		case "/visible":
			return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(pngBytes.Bytes()))}, nil
		case "/redirect":
			return &http.Response{StatusCode: 302, Header: http.Header{"Location": {"https://elsewhere.test/"}}, Body: http.NoBody}, nil
		default:
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("not a picture"))}, nil
		}
	})
	text, read := reader.DescribeMessageImages(context.Background(), []string{
		"https://elsewhere.test/not-called", "https://i0.hdslb.com/visible",
		"https://i0.hdslb.com/redirect", "https://i1.hdslb.com/not-image",
	})
	if text != "一张透明图" || read != 1 || !slices.Equal(requested, []string{"/visible", "/redirect", "/not-image"}) {
		t.Fatalf("图片降级或下载范围不符：%q, %d, %v", text, read, requested)
	}
}
