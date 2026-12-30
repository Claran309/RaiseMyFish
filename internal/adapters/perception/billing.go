package perceptionadapter

import (
	"RaiseMyFish/internal/core/self"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type balanceProbe struct {
	endpoint string
	key      func() string
	client   *http.Client
}

func NewBalanceProbe(base string, key func() string) self.BalanceProbe {
	base = strings.TrimSuffix(strings.TrimRight(strings.TrimSpace(base), "/"), "/v1")
	return &balanceProbe{base + "/user/balance", key, &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (p *balanceProbe) Probe(ctx context.Context) self.Billing {
	unknown := self.Billing{Status: "unknown"}
	unsupported := self.Billing{Status: "unsupported"}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.endpoint, nil)
	if err != nil {
		return unknown
	}
	key := p.key()
	if key == "" {
		return unknown
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := p.client.Do(req)
	if err != nil {
		return unknown
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case 404, 405:
		return unsupported
	case 402:
		return self.Billing{Status: "insufficient", HTTP402: true}
	case 200:
	default:
		return unknown
	}
	var body struct {
		Available *bool `json:"is_available"`
		Infos     []struct {
			Currency string      `json:"currency"`
			Total    json.Number `json:"total_balance"`
		} `json:"balance_infos"`
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 32768))
	if err != nil {
		return unknown
	}
	if json.Unmarshal(data, &body) != nil {
		return unsupported
	}
	v := unknown
	for _, info := range body.Infos {
		amount, err := info.Total.Float64()
		if err != nil || len(info.Currency) != 3 || strings.Trim(info.Currency, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") != "" {
			continue
		}
		v.Balance = strconv.FormatFloat(amount, 'g', -1, 64)
		v.Currency = info.Currency
		v.Status = "insufficient"
		if amount > 0 {
			v.Status = "available"
			break
		}
	}
	if body.Available != nil {
		if *body.Available {
			v.Status = "available"
		} else {
			v.Status = "insufficient"
		}
	}
	if v.Status == "unknown" {
		return unsupported
	}
	return v
}
