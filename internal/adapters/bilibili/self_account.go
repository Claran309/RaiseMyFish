package bilibili

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"RaiseMyFish/internal/core/account"
)

type SelfSource struct {
	mid, room, env, fileEnv, credential string
	client                              http.Client
}

func NewSelfSource(mid, room, env, fileEnv string) *SelfSource {
	return &SelfSource{mid: mid, room: room, env: env, fileEnv: fileEnv, client: http.Client{
		Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (s *SelfSource) ReloadChanged() bool {
	v, err := loadCookie(s.env, s.fileEnv)
	if err != nil || v == s.credential {
		return false
	}
	s.credential = v
	return true
}

type accountData struct {
	Login               *bool `json:"isLogin"`
	Mid                 int64 `json:"mid"`
	Uname, Face, Sign   *string
	Follower, Following *int64
	Dynamic             *int64 `json:"dynamic_count"`
	Status              *int   `json:"live_status"`
	Title               string
	Started             string `json:"live_time"`
}

func fieldDigest(v string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(v))) }

func (s *SelfSource) Read(ctx context.Context, part account.Part) (account.Observation, error) {
	var empty account.Observation
	if !digits(s.mid) || (part == account.LiveRoom && !digits(s.room)) {
		return empty, errors.New("账号或房间编号无效")
	}
	if s.credential == "" && !s.ReloadChanged() {
		return empty, errors.New("账号凭据不可用")
	}
	const api = "https://api.bilibili.com/x/"
	var target string
	switch part {
	case account.Nav:
		target = api + "web-interface/nav"
	case account.Member:
		target = api + "member/web/account"
	case account.Statistics:
		target = api + "web-interface/nav/stat"
	case account.Relation:
		target = api + "relation/stat?vmid=" + s.mid
	case account.LiveRoom:
		target = "https://api.live.bilibili.com/room/v1/Room/get_info?room_id=" + s.room
	default:
		return empty, errors.New("未知账号观测项")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return empty, errors.New("账号请求构造失败")
	}
	req.Header.Set("Cookie", s.credential)
	req.Header.Set("Referer", "https://www.bilibili.com/")
	req.Header.Set("User-Agent", "Mozilla/5.0")
	resp, err := s.client.Do(req)
	if err != nil {
		return empty, errors.New("账号请求失败")
	}
	defer resp.Body.Close()
	if resp.StatusCode == 412 {
		return account.Observation{Code: 412}, nil
	}
	var body struct {
		Code *int
		Data json.RawMessage
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body) != nil || body.Code == nil {
		return empty, errors.New("账号响应无效")
	}
	if *body.Code != 0 {
		return account.Observation{Code: *body.Code}, nil
	}
	var d accountData
	if resp.StatusCode != 200 || json.Unmarshal(body.Data, &d) != nil {
		return empty, errors.New("账号数据无效")
	}
	return s.decode(part, d)
}

func (s *SelfSource) decode(part account.Part, d accountData) (account.Observation, error) {
	var v account.Observation
	invalid := errors.New("账号字段缺失或异常")
	if d.Login != nil && !*d.Login {
		return account.Observation{Code: -101}, nil
	}
	switch part {
	case account.Nav, account.Member:
		if (part == account.Nav && d.Login == nil) || d.Uname == nil || *d.Uname == "" {
			return v, invalid
		}
		if (part == account.Nav || d.Mid != 0) && strconv.FormatInt(d.Mid, 10) != s.mid {
			return account.Observation{Code: -101}, nil
		}
		v.Uname = fieldDigest(*d.Uname)
		if part == account.Nav {
			if d.Face == nil {
				return v, invalid
			}
			v.Face = fieldDigest(*d.Face)
		} else {
			if d.Sign == nil {
				return v, invalid
			}
			v.Sign = fieldDigest(*d.Sign)
		}
	case account.Statistics, account.Relation:
		if d.Follower == nil || d.Following == nil || *d.Follower < 0 || *d.Following < 0 || (d.Dynamic != nil && *d.Dynamic < 0) {
			return v, invalid
		}
		v.Follower, v.Following, v.DynamicCount = *d.Follower, *d.Following, d.Dynamic
	case account.LiveRoom:
		if d.Status == nil || *d.Status < 0 || *d.Status > 2 {
			return v, invalid
		}
		v.LiveStatus = *d.Status
		if d.Title != "" {
			v.Title = "直播间"
		}
		if ts, err := time.ParseInLocation("2006-01-02 15:04:05", d.Started, time.FixedZone("UTC+8", 8*3600)); err == nil {
			v.LiveTime = ts.UTC()
		}
	}
	return v, nil
}
