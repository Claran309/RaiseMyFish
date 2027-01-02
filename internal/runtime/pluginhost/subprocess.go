package pluginhost

import (
	p "RaiseMyFish/internal/core/plugin"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

type SubprocessRuntime struct {
	m            p.Manifest
	root, script string
	kv           p.KVStore
	llm          p.LLMProxy
}

func (s *SubprocessRuntime) Manifest() p.Manifest { return cloneManifest(s.m) }
func confined(root, name string) (string, error) {
	bad := errors.New("插件路径越界")
	if !filepath.IsLocal(name) || strings.ContainsAny(name, ":\\") || strings.Contains("/"+name+"/", "/../") {
		return "", bad
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	base, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	target, err := filepath.EvalSymlinks(filepath.Join(base, name))
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(base, target)
	if err != nil || !filepath.IsLocal(rel) || rel == "." || rel != filepath.Clean(name) {
		return "", bad
	}
	return target, nil
}

type capped struct {
	bytes.Buffer
	cancel context.CancelFunc
}

func (b *capped) Write(v []byte) (int, error) {
	if b.Len()+len(v) > 256<<10 {
		b.cancel()
		return 0, errors.New("输出超限")
	}
	return b.Buffer.Write(v)
}

// 不嵌入 bytes.Buffer 的 ReadFrom 快捷路径，确保每次写入均计数。
type outputWriter struct{ b *capped }

func (w outputWriter) Write(v []byte) (int, error) { return w.b.Write(v) }
func (s *SubprocessRuntime) Invoke(parent context.Context, q p.Request) (p.Result, error) {
	ctx, cancel := context.WithTimeout(parent, timeout(s.m))
	defer cancel()
	if err := os.Mkdir(filepath.Join(s.root, "data"), 0700); err != nil && !os.IsExist(err) {
		return p.Result{}, err
	}
	data, err := confined(s.root, "data")
	if err != nil {
		return p.Result{}, err
	}
	cb, stop, err := s.callback(ctx)
	if err != nil {
		if s.m.ID == "link_parser" {
			return p.Result{}, LinkFailure("callback")
		}
		return p.Result{}, err
	}
	defer stop()
	line, err := json.Marshal(struct {
		p.Request
		Callback *callbackInfo `json:"callback,omitempty"`
	}{q, cb})
	if err != nil {
		return p.Result{}, err
	}
	script, err := confined(s.root, s.m.Entry)
	if err != nil || script != s.script {
		return p.Result{}, errors.New("入口路径已变化")
	}
	program := script
	var args []string
	switch filepath.Ext(script) {
	case ".js", ".cjs", ".mjs":
		program, args = "node", []string{script}
	case ".py":
		program, args = "python", []string{"-I", script}
	case "", ".exe":
	default:
		return p.Result{}, errors.New("不支持的入口")
	}
	cmd := exec.CommandContext(ctx, program, args...) // #nosec G204 -- 仅可信安装目录内复验的入口，不经 shell，用户输入只走 stdin。
	cmd.Env = []string{"LANG=C.UTF-8"}
	cmd.Dir = data
	cmd.WaitDelay = time.Second
	cmd.Stdin = bytes.NewReader(append(line, '\n'))
	buf := &capped{cancel: cancel}
	cmd.Stdout = outputWriter{buf}
	if err = cmd.Run(); err != nil {
		return p.Result{}, errors.Join(ctx.Err(), errors.New("子进程执行失败"))
	}
	raw := bytes.TrimSuffix(bytes.TrimSuffix(buf.Bytes(), []byte("\n")), []byte("\r"))
	var v struct {
		p.Result
		Stage string `json:"stage"`
	}
	if !utf8.Valid(raw) || bytes.ContainsAny(raw, "\r\n") || json.Unmarshal(raw, &v) != nil {
		return p.Result{}, errors.New("插件响应无效")
	}
	if s.m.ID == "link_parser" && v.Stage != "" {
		switch v.Stage {
		case "callback":
			if strings.TrimSpace(v.Text) != "" {
				if notify, ok := ctx.Value(linkWarningKey{}).(func()); ok {
					notify()
				}
				return v.Result, nil
			}
		case "args", "policy", "dns", "connect", "timeout", "http_2xx", "http_3xx", "http_4xx", "http_5xx", "media", "size", "parse":
		default:
			return p.Result{}, LinkFailure("protocol")
		}
		return p.Result{}, LinkFailure(v.Stage)
	}
	if strings.TrimSpace(v.Text) == "" {
		return p.Result{}, errors.New("插件响应无效")
	}
	return v.Result, nil
}

// LinkFailure 只承载白名单阶段，不携带地址、响应或子进程输出。
type LinkFailure string

func (e LinkFailure) Error() string { return string(e) }

type linkWarningKey struct{}

func WithLinkFallback(ctx context.Context, notify func()) context.Context {
	return context.WithValue(ctx, linkWarningKey{}, notify)
}
