//go:build live_shadow && (windows || unix)

package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func shadowCallContext(t *testing.T) (context.Context, context.CancelFunc) {
	return context.WithTimeout(t.Context(), 12*time.Second)
}

func shadowEnvironment() []string {
	return slices.DeleteFunc(os.Environ(), func(entry string) bool {
		key, _, _ := strings.Cut(strings.ToUpper(entry), "=")
		return strings.HasPrefix(key, "FISH_") || strings.HasPrefix(key, "PG") ||
			strings.HasSuffix(key, "_PROXY")
	})
}

func shadowCommand(t *testing.T, timeout time.Duration, dir string, env []string, exe string, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Dir, cmd.Env = dir, env
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s %s：%v\n%s", filepath.Base(exe), args[0], err, output)
	}
}

type shadowProcess struct {
	pid  int
	done chan struct{}
	err  error
}

func startShadowProcess(t *testing.T, dir, logPath string, env []string, console bool, exe string, args ...string) *shadowProcess {
	t.Helper()
	log, err := os.Create(logPath)
	shadowOK(t, err)
	defer log.Close()
	cmd := exec.Command(exe, args...)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, env, log, log
	if console {
		shadowConsole(cmd)
	}
	shadowOK(t, cmd.Start())
	proc := &shadowProcess{pid: cmd.Process.Pid, done: make(chan struct{})}
	go func() {
		proc.err = cmd.Wait()
		close(proc.done)
	}()
	t.Cleanup(func() {
		if !proc.exited() {
			_ = cmd.Process.Kill()
			select {
			case <-proc.done:
			case <-time.After(3 * time.Second):
				t.Errorf("清理进程 %d 超时", proc.pid)
			}
		}
		if t.Failed() {
			if output, err := os.ReadFile(logPath); err == nil {
				t.Logf("%s 日志：\n%s", filepath.Base(exe), output)
			}
		}
	})
	return proc
}

func (p *shadowProcess) exited() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

func (p *shadowProcess) requireExit(t *testing.T) {
	t.Helper()
	select {
	case <-p.done:
		shadowOK(t, p.err)
	case <-time.After(8 * time.Second):
		t.Fatalf("进程 %d 未按时退出", p.pid)
	}
}

func shadowEventually(t *testing.T, checkpoint string, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for {
		if ready() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("等待 %s 超时", checkpoint)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func shadowOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func shadowFreeAddress(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	shadowOK(t, err)
	addr := l.Addr().String()
	shadowOK(t, l.Close())
	return addr
}

func shadowListening(addr string) bool {
	conn, err := net.DialTimeout("tcp4", addr, 200*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func shadowPGExecutable(t *testing.T, name string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	dir := os.Getenv("FISH_SHADOW_PG_BIN")
	if dir == "" {
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
		if runtime.GOOS == "windows" {
			dir = filepath.Join(os.Getenv("ProgramFiles"), "PostgreSQL", "17", "bin")
		}
	}
	path := filepath.Join(dir, name)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("找不到 %s，请将 PostgreSQL 17 的 bin 放入 PATH 或设置 FISH_SHADOW_PG_BIN", name)
	}
	absolute, err := filepath.Abs(path)
	shadowOK(t, err)
	return absolute
}

func startShadowPostgres(t *testing.T, dir string) (string, func()) {
	t.Helper()
	initdb := shadowPGExecutable(t, "initdb")
	postgres := shadowPGExecutable(t, "postgres")
	pgctl := shadowPGExecutable(t, "pg_ctl")
	env := shadowEnvironment()
	data := filepath.Join(dir, "pgdata")
	password := rand.Text()
	pwFile := filepath.Join(dir, "pg-password")
	shadowOK(t, os.WriteFile(pwFile, []byte(password+"\n"), 0600))
	shadowCommand(t, 60*time.Second, dir, env, initdb, "-D", data, "-U", "fish_shadow",
		"--auth=scram-sha-256", "--pwfile="+pwFile, "--encoding=UTF8", "--no-locale")
	shadowOK(t, os.Remove(pwFile))
	addr := shadowFreeAddress(t)
	_, port, err := net.SplitHostPort(addr)
	shadowOK(t, err)
	proc := startShadowProcess(t, dir, filepath.Join(dir, "postgres.log"), env, false,
		postgres, "-D", data, "-h", "127.0.0.1", "-p", port, "-c", "unix_socket_directories=")
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		if proc.exited() {
			t.Errorf("专用 PostgreSQL 在关停前已退出：%v", proc.err)
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, pgctl, "stop", "-D", data, "-m", "fast", "-t", "6", "-w")
		cmd.Env = env
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("停止专用 PostgreSQL：%v\n%s", err, output)
			return
		}
		proc.requireExit(t)
		shadowEventually(t, "PostgreSQL 端口关闭", func() bool { return !shadowListening(addr) })
	}
	t.Cleanup(stop)
	maintenance := &url.URL{Scheme: "postgres", User: url.UserPassword("fish_shadow", password),
		Host: addr, Path: "/postgres", RawQuery: "sslmode=disable&connect_timeout=2"}
	var conn *pgx.Conn
	shadowEventually(t, "隔离 PostgreSQL 就绪", func() bool {
		if proc.exited() {
			t.Fatalf("PostgreSQL 提前退出：%v", proc.err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		conn, err = pgx.Connect(ctx, maintenance.String())
		return err == nil
	})
	ctx, cancel := shadowCallContext(t)
	defer cancel()
	_, err = conn.Exec(ctx, "CREATE DATABASE fish_shadow_system_test")
	closeErr := conn.Close(ctx)
	shadowOK(t, errors.Join(err, closeErr))
	maintenance.Path = "/fish_shadow_system_test"
	return maintenance.String(), stop
}

type shadowModel struct {
	server   *httptest.Server
	entered  chan struct{}
	release  chan struct{}
	unblock  func()
	mu       sync.Mutex
	requests []string
}

func startShadowModel(t *testing.T, blocker string) *shadowModel {
	t.Helper()
	m := &shadowModel{entered: make(chan struct{}), release: make(chan struct{})}
	m.unblock = sync.OnceFunc(func() { close(m.release) })
	entered := sync.OnceFunc(func() { close(m.entered) })
	m.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Messages []struct{ Role, Content string }
		}
		if r.Method != http.MethodPost || r.URL.Path != "/chat/completions" ||
			json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&request) != nil {
			http.Error(w, "bad synthetic model request", http.StatusBadRequest)
			return
		}
		var user string
		for _, message := range request.Messages {
			if message.Role == "user" {
				user = message.Content
			}
		}
		m.mu.Lock()
		m.requests = append(m.requests, user)
		m.mu.Unlock()
		if strings.Contains(shadowTask(user), "需要回应的本轮消息："+blocker) {
			entered()
			select {
			case <-m.release:
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"本地模拟回复。"},"finish_reason":"stop"}]}`)
	}))
	t.Cleanup(m.close)
	return m
}

func shadowTask(prompt string) string {
	const separator = "\n## 本次任务\n"
	if i := strings.LastIndex(prompt, separator); i >= 0 {
		return prompt[i+len(separator):]
	}
	return ""
}

func (m *shadowModel) close() {
	m.unblock()
	m.server.Close()
}

func (m *shadowModel) inputs() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.requests)
}
