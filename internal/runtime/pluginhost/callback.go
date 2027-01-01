package pluginhost

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"sync/atomic"
	"time"
)

type callbackInfo struct {
	URL   string `json:"url"`
	Token string `json:"token"`
}
type operation struct {
	Op        string          `json:"op"`
	Key       string          `json:"key"`
	Value     json.RawMessage `json:"value"`
	ExpiresAt *time.Time      `json:"expires_at"`
	Prompt    string          `json:"prompt"`
}

func (s *SubprocessRuntime) callback(parent context.Context) (*callbackInfo, func(), error) {
	caps := s.m.Permission.Capabilities
	if !childKV(s.m.ID) && !slices.Contains(caps, "llm_proxy") || !slices.Contains(caps, "kv") && !slices.Contains(caps, "llm_proxy") {
		return nil, func() {}, nil
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, nil, err
	}
	secret := make([]byte, 32)
	rand.Read(secret)
	info := &callbackInfo{"http://" + ln.Addr().String() + "/", hex.EncodeToString(secret)}
	var used atomic.Bool
	ctx, cancel := context.WithCancel(parent)
	srv := &http.Server{ReadHeaderTimeout: 2 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: timeout(s.m), IdleTimeout: time.Second, MaxHeaderBytes: 4096, BaseContext: func(net.Listener) context.Context { return ctx }}
	srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+info.Token)) != 1 || !used.CompareAndSwap(false, true) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10))
		dec.DisallowUnknownFields()
		var op operation
		if dec.Decode(&op) != nil || dec.Decode(new(any)) != io.EOF {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		v, err := s.perform(r.Context(), op)
		if err != nil {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(v); err != nil {
			return
		}
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			cancel()
		}
	}()
	return info, func() { cancel(); _ = srv.Close(); <-done }, nil
}
func (s *SubprocessRuntime) perform(ctx context.Context, o operation) (any, error) {
	caps, id := s.m.Permission.Capabilities, s.m.ID
	if o.Op == "llm" && s.llm != nil && slices.Contains(caps, "llm_proxy") {
		text, err := s.llm.Complete(ctx, id, o.Prompt)
		return map[string]string{"text": text}, err
	}
	if childKV(id) && s.kv != nil && slices.Contains(caps, "kv") {
		switch o.Op {
		case "get":
			v, ok, err := s.kv.Get(ctx, id, o.Key)
			return map[string]any{"value": v, "found": ok}, err
		case "put":
			return struct{}{}, s.kv.Put(ctx, id, o.Key, o.Value, o.ExpiresAt)
		case "delete":
			return struct{}{}, s.kv.Delete(ctx, id, o.Key)
		}
	}
	return nil, errors.New("操作未授权")
}

// 会话索引、水位和冷却键专属于宿主。
func childKV(id string) bool { return id != "link_parser" && id != "weather" && id != "bili_sub" }
