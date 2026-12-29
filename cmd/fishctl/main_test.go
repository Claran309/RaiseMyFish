package main

import (
	"RaiseMyFish/internal/app"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestChannelMode(t *testing.T) {
	requests := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer synthetic" {
			t.Error("缺少鉴权")
		}
		var b struct{ Mode string }
		if r.Method == "POST" {
			if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
				t.Error(err)
			}
		}
		requests <- r.Method + " " + r.URL.Path + " " + b.Mode
		_, _ = w.Write([]byte(`{"accounts":[{"id":"qq","run_mode":"off"}],"account":{"id":"qq","run_mode":"off"}}`))
	}))
	defer srv.Close()
	run := func(args ...string) int {
		return app.CtlMain(append([]string{"--config", "", "--url", srv.URL, "--token", "synthetic", "channel-mode"}, args...), "test")
	}
	for _, args := range [][]string{nil, {"bad"}, {"qq", "invalid"}, {"qq", "off", "extra"}} {
		if run(args...) != 2 {
			t.Fatal(args)
		}
	}
	if run("qq") != 0 || <-requests != "GET /api/accounts " || run("qq", "off") != 0 || <-requests != "POST /api/accounts/qq/mode off" {
		t.Fatal("QQ 查询或切换失败")
	}
}
