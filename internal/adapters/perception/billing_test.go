package perceptionadapter

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestS4Balance(t *testing.T) {
	for _, tc := range []struct {
		code                  int
		body, status, balance string
	}{
		{200, `{"is_available":true,"balance_infos":[{"currency":"CNY","total_balance":"12.34"}]}`, "available", "12.34"},
		{200, `{"is_available":false,"balance_infos":[{"currency":"USD","total_balance":0}]}`, "insufficient", "0"},
		{200, "<html>fixture</html>", "unsupported", ""},
		{404, "", "unsupported", ""}, {405, "", "unsupported", ""}, {402, "", "insufficient", ""},
		{200, `{"balance_infos":[{"currency":"fixture","total_balance":"1"}]}`, "unsupported", ""},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || r.URL.Path != "/user/balance" || r.Header.Get("Authorization") != "Bearer fixture" {
				t.Error("请求不符")
			}
			w.WriteHeader(tc.code)
			_, _ = io.WriteString(w, tc.body)
		}))
		v := NewBalanceProbe(srv.URL+"/v1/", func() string { return "fixture" }).Probe(t.Context())
		srv.Close()
		if v.Status != tc.status || v.Balance != tc.balance {
			t.Error(v)
		}
	}
}
