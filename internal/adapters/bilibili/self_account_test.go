package bilibili

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/core/account"
)

type accountTransport func(*http.Request) *http.Response

func (f accountTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r), nil }

func TestSelfSourceOffline(t *testing.T) {
	const env = "RMF_SYNTHETIC_SELF"
	t.Setenv(env, "fixture")
	s := NewSelfSource("8", "99", env, "")
	for _, tc := range []struct {
		part         account.Part
		path, body   string
		status, code int
	}{
		{account.Nav, "/x/web-interface/nav", `{"code":0,"data":{"isLogin":true,"mid":8,"uname":"a","face":"Token internal/path"}}`, 200, 0},
		{account.Member, "/x/member/web/account", `{"code":0,"data":{"uname":"a","sign":""}}`, 200, 0},
		{account.Statistics, "/x/web-interface/nav/stat", `{"code":0,"data":{"follower":13,"following":2,"dynamic_count":9}}`, 200, 0},
		{account.Relation, "/x/relation/stat?vmid=8", `{"code":0,"data":{"follower":13,"following":2}}`, 200, 0},
		{account.LiveRoom, "/room/v1/Room/get_info?room_id=99", `{"code":0,"data":{"live_status":1,"title":"Cookie: Header Token /internal/path","live_time":"2026-12-22 08:00:00"}}`, 200, 0},
		{account.Nav, "/x/web-interface/nav", `{"code":0,"data":{"isLogin":false}}`, 200, -101},
		{account.Nav, "/x/web-interface/nav", `{"code":0,"data":{"isLogin":true,"mid":9,"uname":"x"}}`, 200, -101},
		{account.Nav, "/x/web-interface/nav", "", 412, 412},
		{account.Statistics, "/x/web-interface/nav/stat", `{"code":-352,"data":"opaque"}`, 403, -352},
	} {
		s.client.Transport = accountTransport(func(r *http.Request) *http.Response {
			host := "api.bilibili.com"
			if tc.part == account.LiveRoom {
				host = "api.live.bilibili.com"
			}
			if r.URL.String() != "https://"+host+tc.path || r.Method != "GET" || r.Header.Get("Cookie") != "fixture" {
				t.Fatal("非预期账号请求")
			}
			return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}
		})
		v, err := s.Read(t.Context(), tc.part)
		if err != nil || v.Code != tc.code {
			t.Fatalf("%s: %v %d", tc.path, err, v.Code)
		}
		if v.Code != 0 {
			continue
		}
		switch tc.part {
		case account.Nav:
			if v.Uname != fieldDigest("a") || v.Face != fieldDigest("Token internal/path") {
				t.Fatal(v)
			}
		case account.Member:
			if v.Sign != fieldDigest("") {
				t.Fatal(v)
			}
		case account.LiveRoom:
			if v.Title != "直播间" || v.LiveStatus != 1 || !v.LiveTime.Equal(time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)) {
				t.Fatal(v)
			}
		default:
			if v.Follower != 13 || v.Following != 2 || (tc.part == account.Statistics && (v.DynamicCount == nil || *v.DynamicCount != 9)) {
				t.Fatal(v)
			}
		}
	}
	if s.ReloadChanged() {
		t.Fatal("相同凭据不应解锁")
	}
	t.Setenv(env, "updated")
	if !s.ReloadChanged() {
		t.Fatal("未识别重载")
	}
}
