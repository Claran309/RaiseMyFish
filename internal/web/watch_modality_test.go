package web_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"RaiseMyFish/internal/app"
	"RaiseMyFish/internal/core/perception"
	webv2 "RaiseMyFish/internal/web"
)

type fakeWatchModalities struct {
	fakeRuntimeCtrl
	vision, audio bool
	setErr        error
	calls         int
}

func (f *fakeWatchModalities) SetWatchModality(_ context.Context, modality string, enabled bool) error {
	f.calls++
	if f.setErr != nil {
		return f.setErr
	}
	if modality == "vision" {
		f.vision = enabled
	} else {
		f.audio = enabled
	}
	return nil
}

func (f *fakeWatchModalities) status() any {
	return map[string]any{
		"running": f.running, "can_start": true, "vision_can_enable": true, "audio_can_enable": true,
		"vision_enabled": f.vision, "audio_enabled": f.audio,
	}
}

func newWatchPanel(t *testing.T, ctrl webv2.WatchController, status func() any) http.Handler {
	t.Helper()
	ctx := context.Background()
	a, err := app.NewDemo(ctx, app.DemoOptions{SelfID: "fish", SelfName: "鱼"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close(ctx) })
	srv, err := webv2.New(webv2.Deps{
		Token: "test", DryRun: true, Operator: a.Operator, Events: a.Stores.Events, Scenes: a.Stores.Scenes,
		Contexts: a.Stores.Contexts, Actions: a.Stores.Actions, Attention: a.Stores.Attention,
		Approvals: a.Stores.Operator, Audit: a.Stores.Audit, Metrics: a.Metrics,
		WatchStatus: status, WatchControl: ctrl,
	})
	if err != nil {
		t.Fatal(err)
	}
	return srv.Handler()
}

func TestDashboardWatchModality(t *testing.T) {
	ctrl := &fakeWatchModalities{}
	h := newWatchPanel(t, ctrl, ctrl.status)
	const path = "/api/operator/watch/modality"
	call := func(h http.Handler, method, path, body string, authed bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if authed {
			req.Header.Set("X-Operator-Token", "test")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	for _, page := range []string{"/", "/operator"} {
		rec := call(h, http.MethodGet, page, "", true)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `data-watch-modality="vision"`) ||
			!strings.Contains(rec.Body.String(), `data-watch-modality="asr"`) {
			t.Fatalf("%s 缺少独立的视觉或听觉开关", page)
		}
	}
	if rec := call(h, http.MethodPost, path, `{"modality":"vision","enabled":true}`, false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("未鉴权应拒绝，实际 %d", rec.Code)
	}
	for _, b := range []string{
		`{}`, `{"enabled":true}`, `{"modality":"vision"}`, `{"modality":"asr","enabled":"false"}`,
		`{"modality":"audio","enabled":false}`, `{"modality":"vision","enabled":null}`,
		`{"modality":"asr","enabled":true,"field":1}`, `{"modality":"asr","enabled":true} {}`,
	} {
		if rec := call(h, http.MethodPost, path, b, true); rec.Code != http.StatusBadRequest {
			t.Fatalf("无效请求 %s 返回 %d", b, rec.Code)
		}
	}
	if ctrl.calls != 0 {
		t.Fatalf("无效或未授权的请求进入控制器 %d 次", ctrl.calls)
	}
	for _, tc := range []struct {
		modality               string
		enabled, vision, audio bool
	}{
		{"vision", true, true, false}, {"asr", true, true, true},
		{"vision", false, false, true}, {"asr", false, false, false},
	} {
		body := fmt.Sprintf(`{"modality":%q,"enabled":%t}`, tc.modality, tc.enabled)
		rec := call(h, http.MethodPost, path, body, true)
		var reply struct {
			Watch struct {
				Vision  bool `json:"vision_enabled"`
				Audio   bool `json:"audio_enabled"`
				Running bool `json:"running"`
			} `json:"watch"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &reply) != nil ||
			reply.Watch.Running || reply.Watch.Vision != tc.vision || reply.Watch.Audio != tc.audio {
			t.Fatalf("停播时保存 %s，实际 %d %s", body, rec.Code, rec.Body.String())
		}
	}
	ctrl.setErr = fmt.Errorf("%w：未配置本机 ASR", perception.ErrWatchModalityUnavailable)
	rec := call(h, http.MethodPost, path, `{"modality":"asr","enabled":true}`, true)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "未配置本机 ASR") {
		t.Fatalf("配置限制未显示原因，实际 %d %s", rec.Code, rec.Body.String())
	}
	ctrl.setErr = errors.New("存储错误")
	if rec := call(h, http.MethodPost, path, `{"modality":"vision","enabled":true}`, true); rec.Code != http.StatusInternalServerError {
		t.Fatalf("保存失败返回 %d", rec.Code)
	}

	legacy := newWatchPanel(t, &fakeRuntimeCtrl{}, nil)
	for _, ep := range []string{"/api/overview", "/api/status"} {
		for _, item := range []struct {
			handler   http.Handler
			available bool
		}{{h, true}, {legacy, false}} {
			rec := call(item.handler, http.MethodGet, ep, "", true)
			var status struct {
				Available *bool `json:"watch_modality_control_available"`
			}
			if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &status) != nil ||
				status.Available == nil || *status.Available != item.available {
				t.Fatalf("%s 应展示分路控制能力 %t", ep, item.available)
			}
		}
	}
	if rec := call(legacy, http.MethodPost, path, `{"modality":"vision","enabled":true}`, true); rec.Code != http.StatusConflict {
		t.Fatalf("仅支持总开关的旧控制器应返回 409，实际 %d", rec.Code)
	}
}
