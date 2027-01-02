package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	configv2 "RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/plugin"
	"RaiseMyFish/internal/runtime/shadowcog"
)

// CtlMain 是 fishctl 的最小 HTTP 客户端入口。
func CtlMain(args []string, version string) int {
	configPath := "config/fishd.toml"
	baseURL := ""
	token := ""
	clean := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-config", "--config":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "fishctl: --config 需要路径")
				return 2
			}
			i++
			configPath = args[i] //nolint:gosec // 已检查 i+1 边界
		case "--url":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "fishctl: --url 需要地址")
				return 2
			}
			i++
			baseURL = args[i] //nolint:gosec // 已检查 i+1 边界
		case "--token":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "fishctl: --token 需要值")
				return 2
			}
			i++
			token = args[i] //nolint:gosec // 已检查 i+1 边界
		default:
			clean = append(clean, args[i])
		}
	}
	if len(clean) == 0 || clean[0] == "help" || clean[0] == "--help" {
		fmt.Println("用法: fishctl [--url url] [--token token] status|plugin list|plugin enable|disable|reload <id>|shadow status|shadow consolidation|ask|pause|resume|approve|reject|explain|accounts|channel-mode <live|dm|comment|qq> [off|collect_only|auto_reply]|growth|growth-approve|growth-reject")
		return 0
	}
	if clean[0] == "version" || clean[0] == "--version" {
		fmt.Println(version)
		return 0
	}
	cfg, err := configv2.Load(configPath)
	if err != nil {
		if clean[0] == "shadow" {
			fmt.Fprintln(os.Stderr, "fishctl: 配置不可用")
			return 2
		}
		fmt.Fprintln(os.Stderr, "fishctl:", err)
		return 2
	}
	if baseURL == "" {
		baseURL = "http://" + cfg.Web.Addr
	}
	if token == "" {
		token = cfg.OperatorToken()
	}
	client := &http.Client{Timeout: 10 * time.Second}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var method, path string
	var body any
	switch clean[0] {
	case "plugin":
		if strings.TrimSpace(token) == "" {
			fmt.Fprintln(os.Stderr, "fishctl: 插件控制需要主人鉴权")
			return 2
		}
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		method, path = http.MethodGet, "/api/plugins"
		if len(clean) == 3 && plugin.ValidID(clean[2]) && (clean[1] == "enable" || clean[1] == "disable" || clean[1] == "reload") {
			method, path = http.MethodPost, path+"/"+clean[2]+"/"+clean[1]
		} else if len(clean) != 2 || clean[1] != "list" {
			return 2
		}
	case "shadow":
		if len(clean) != 2 || (clean[1] != "status" && clean[1] != "consolidation") || strings.TrimSpace(token) == "" {
			fmt.Fprintln(os.Stderr, "fishctl: shadow 需要主人鉴权")
			return 2
		}
		method, path = http.MethodGet, "/api/shadow/status"
		if clean[1] == "consolidation" {
			path = "/api/shadow/consolidation"
		}
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	case "status":
		method, path = http.MethodGet, "/api/overview"
	case "channel-mode":
		if len(clean) < 2 || len(clean) > 3 || strings.TrimSpace(token) == "" {
			fmt.Fprintln(os.Stderr, "fishctl: channel-mode 需要主人鉴权和通道名，可指定运行模式")
			return 2
		}
		ch := event.Channel(strings.ToLower(strings.TrimSpace(clean[1])))
		if !channel.IsManagedChannel(ch) {
			fmt.Fprintln(os.Stderr, channel.ErrInvalidChannel)
			return 2
		}
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		method, path = http.MethodGet, "/api/accounts"
		if len(clean) == 3 {
			mode, err := channel.ParseRunMode(clean[2])
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 2
			}
			method, path, body = http.MethodPost, "/api/accounts/"+string(ch)+"/mode", map[string]channel.RunMode{"mode": mode}
		}
	case "accounts":
		method, path = http.MethodGet, "/api/accounts"
	case "growth":
		method, path = http.MethodGet, "/api/growth/pending"
	case "growth-approve", "growth-reject":
		if len(clean) < 2 {
			fmt.Fprintln(os.Stderr, "fishctl: 需要成长候选 ID")
			return 2
		}
		action := "approve"
		if clean[0] == "growth-reject" {
			action = "reject"
		}
		method, path = http.MethodPost, "/api/growth/"+clean[1]+"/"+action
		body = map[string]string{"reason": strings.Join(clean[2:], " ")}
	case "ask":
		if len(clean) < 2 {
			fmt.Fprintln(os.Stderr, "fishctl: ask 需要问题")
			return 2
		}
		method, path = http.MethodPost, "/api/operator/ask"
		body = map[string]string{"question": strings.Join(clean[1:], " ")}
	case "pause":
		method, path = http.MethodPost, "/api/operator/pause"
		body = map[string]string{"reason": strings.Join(clean[1:], " ")}
	case "resume":
		method, path = http.MethodPost, "/api/operator/resume"
		body = map[string]string{"reason": strings.Join(clean[1:], " ")}
	case "approve", "reject":
		if len(clean) < 2 {
			fmt.Fprintln(os.Stderr, "fishctl: 需要动作 ID")
			return 2
		}
		method, path = http.MethodPost, "/api/approvals/"+clean[1]+"/"+clean[0]
		body = map[string]string{"reason": strings.Join(clean[2:], " ")}
	case "explain":
		if len(clean) < 2 {
			fmt.Fprintln(os.Stderr, "fishctl: explain 需要 snapshot ID")
			return 2
		}
		method, path = http.MethodGet, "/api/explain?snapshot_id="+clean[1]
	default:
		fmt.Fprintln(os.Stderr, "fishctl: 未知命令", clean[0])
		return 2
	}
	status, data, err := doJSON(ctx, client, method, strings.TrimRight(baseURL, "/")+path, token, body)
	if err != nil {
		if clean[0] == "shadow" {
			fmt.Fprintln(os.Stderr, "fishctl: 请求失败")
			return 1
		}
		fmt.Fprintln(os.Stderr, "fishctl:", err)
		return 1
	}
	if status < 200 || status >= 300 {
		fmt.Fprintf(os.Stderr, "fishctl: HTTP %d\n", status)
		return 1
	}
	if clean[0] == "shadow" {
		var snapshot any = &shadowcog.Status{}
		if clean[1] == "consolidation" {
			snapshot = &cognition.ConsolidationStats{}
		}
		if json.Unmarshal(data, snapshot) != nil {
			return 1
		}
		if json.NewEncoder(os.Stdout).Encode(snapshot) != nil {
			return 1
		}
		return 0
	}
	if clean[0] == "channel-mode" && method == http.MethodGet {
		var list struct {
			Accounts []struct {
				ID      string `json:"id"`
				RunMode string `json:"run_mode"`
			}
		}
		if json.Unmarshal(data, &list) != nil {
			return 1
		}
		for _, account := range list.Accounts {
			if account.ID == strings.ToLower(strings.TrimSpace(clean[1])) && channel.ValidRunMode(channel.RunMode(account.RunMode)) {
				fmt.Println(account.RunMode)
				return 0
			}
		}
		fmt.Fprintln(os.Stderr, "fishctl: 未找到通道状态")
		return 1
	}
	var pretty bytes.Buffer
	if json.Indent(&pretty, data, "", "  ") != nil {
		pretty.Write(data)
	}
	fmt.Println(pretty.String())
	return 0
}

func doJSON(ctx context.Context, client *http.Client, method, url, token string, body any) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, errors.New("请求 fishd 失败")
	}
	defer resp.Body.Close()
	const maxResponseBytes = 4 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	if len(data) > maxResponseBytes {
		return resp.StatusCode, nil, errors.New("fishd 响应超过 4 MiB")
	}
	return resp.StatusCode, data, nil
}

// RequestShutdown 触发 fishd 优雅停机：先写审计并暂停新回复，稍作延迟以便 HTTP 响应落袋后再取消 Run 上下文。
func (a *App) RequestShutdown(ctx context.Context, actor, reason string) error {
	if a == nil {
		return errors.New("应用实例未初始化")
	}
	if a.shutdownRequested.Swap(true) {
		return nil
	}
	if a.Operator != nil {
		_ = a.Operator.Pause(ctx, actor, "shutdown:"+reason)
	}
	a.appendControlAudit(ctx, actor, "fishd_shutdown", "fishd", "requested", reason)
	a.shutdownMu.Lock()
	cancel := a.shutdownCancel
	a.shutdownMu.Unlock()
	if cancel != nil {
		time.AfterFunc(250*time.Millisecond, cancel)
	}
	return nil
}

// ShutdownRequested 返回是否已触发一键关闭。
func (a *App) ShutdownRequested() bool {
	return a != nil && a.shutdownRequested.Load()
}

// LiveRoomProactive 返回直播主动接话独立开关当前状态（默认关闭）。
func (a *App) LiveRoomProactive() bool {
	if a == nil || a.Room == nil {
		return false
	}
	return a.Room.LiveRoomProactive()
}

// SetLiveRoomProactive 即时切换直播主动接话独立开关并写入审计；不影响点名回复与房间专用私信禁用。
func (a *App) SetLiveRoomProactive(ctx context.Context, enabled bool, actor, reason string) (bool, error) {
	if a == nil || a.Room == nil {
		return false, errors.New("房间管理器未初始化")
	}
	a.Room.SetLiveRoomProactive(enabled)
	decision := "disabled"
	if enabled {
		decision = "enabled"
	}
	a.appendControlAudit(ctx, actor, "live_room_proactive_toggle", "live", decision, reason)
	return a.Room.LiveRoomProactive(), nil
}
