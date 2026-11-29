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
		fmt.Println("用法: fishctl [--url url] [--token token] status|ask|pause|resume|approve|reject|explain|accounts|growth|growth-approve|growth-reject")
		return 0
	}
	if clean[0] == "version" || clean[0] == "--version" {
		fmt.Println(version)
		return 0
	}
	cfg, err := configv2.Load(configPath)
	if err != nil {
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
	case "status":
		method, path = http.MethodGet, "/api/overview"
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
		fmt.Fprintln(os.Stderr, "fishctl:", err)
		return 1
	}
	if status < 200 || status >= 300 {
		fmt.Fprintf(os.Stderr, "fishctl: HTTP %d\n", status)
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
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, data, nil
}
