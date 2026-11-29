package web

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"strings"
)

const sessionCookieName = "fish_op_session"

func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" || r.URL.Path == "/readyz" {
			next.ServeHTTP(w, r)
			return
		}
		token := strings.TrimSpace(s.deps.Token)
		if token == "" {
			if !isLoopback(r) || !isLocalPanelRequest(r) {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		// Token 模式下，仅开放无数据泄漏的登录页与登录/退出/状态接口；数据、诊断与写 API 仍严格鉴权。
		switch r.URL.Path {
		case "/login", "/api/auth/login", "/api/auth/logout", "/api/auth/status":
			next.ServeHTTP(w, r)
			return
		}
		if s.isTokenAuthorized(r, token) {
			next.ServeHTTP(w, r)
			return
		}
		// 全新浏览器导航直接访问任意面板页面时，重定向至登录页并保留原目标路径。
		if isPanelPagePath(r.URL.Path) && wantsHTMLNavigation(r) {
			target := sanitizeNextPath(r.URL.RequestURI())
			loc := "/login"
			if target != "" && target != "/" {
				loc += "?next=" + url.QueryEscape(target)
			}
			http.Redirect(w, r, loc, http.StatusSeeOther)
			return
		}
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	})
}

func (s *Server) isTokenAuthorized(r *http.Request, token string) bool {
	provided := strings.TrimSpace(r.Header.Get("X-Operator-Token"))
	if provided == "" {
		authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
		if strings.HasPrefix(strings.ToLower(authHeader), "bearer ") {
			provided = strings.TrimSpace(authHeader[7:])
		}
	}
	if provided != "" {
		return constantTimeEqual(provided, token)
	}
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil || strings.TrimSpace(cookie.Value) == "" {
		return false
	}
	if !constantTimeEqual(strings.TrimSpace(cookie.Value), s.expectedSessionCookie(token)) {
		return false
	}
	// 通过 Cookie 鉴权的写请求必须满足同源校验，防止跨站 CSRF。
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return isSameOriginRequest(r)
	}
	return true
}

func (s *Server) expectedSessionCookie(token string) string {
	mac := hmac.New(sha256.New, s.sessionSecret)
	_, _ = mac.Write([]byte("fish-panel-session-v1:"))
	_, _ = mac.Write([]byte(token))
	return hex.EncodeToString(mac.Sum(nil))
}

func constantTimeEqual(a, b string) bool {
	if len(a) != len(b) || len(a) == 0 {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func isPanelPagePath(path string) bool {
	switch path {
	case "/", "/scenes", "/messages", "/self", "/actions", "/approvals",
		"/growth", "/memory", "/knowledge", "/logs", "/accounts", "/why", "/operator":
		return true
	default:
		return false
	}
}

func wantsHTMLNavigation(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Dest")), "document") ||
		strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Mode")), "navigate") {
		return true
	}
	accept := strings.ToLower(r.Header.Get("Accept"))
	return strings.Contains(accept, "text/html")
}

func sanitizeNextPath(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") || strings.ContainsAny(raw, "\r\n\\") {
		return "/"
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "" || u.Host != "" || !isPanelPagePath(u.Path) {
		return "/"
	}
	return u.RequestURI()
}

func (s *Server) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(s.deps.Token)
	nextPath := sanitizeNextPath(r.URL.Query().Get("next"))
	if token == "" || s.isTokenAuthorized(r, token) {
		http.Redirect(w, r, nextPath, http.StatusSeeOther)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(renderLoginPage(nextPath)))
}

func (s *Server) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(s.deps.Token)
	if token == "" {
		writeJSON(w, http.StatusOK, map[string]any{"token_required": false, "authenticated": true})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"token_required": true,
		"authenticated":  s.isTokenAuthorized(r, token),
	})
}

func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(s.deps.Token)
	if token == "" {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "token_required": false, "authenticated": true})
		return
	}
	if !isSameOriginRequest(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "cross_origin_forbidden", "message": "拒绝跨来源登录请求。"})
		return
	}
	var body struct {
		Token string `json:"token"`
		Next  string `json:"next"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_body", "message": "登录请求格式无效。"})
		return
	}
	if !constantTimeEqual(strings.TrimSpace(body.Token), token) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_token", "message": "访问 Token 不正确，请检查后重试。"})
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    s.expectedSessionCookie(token),
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   r.TLS != nil,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"status":        "ok",
		"authenticated": true,
		"next":          sanitizeNextPath(body.Next),
	})
}

func (s *Server) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(s.deps.Token) != "" && !isSameOriginRequest(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "cross_origin_forbidden", "message": "拒绝跨来源退出请求。"})
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   r.TLS != nil,
	})
	writeJSON(w, http.StatusOK, map[string]any{"status": "logged_out", "authenticated": false})
}

func isLoopback(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func isSameOriginRequest(r *http.Request) bool {
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.User == nil && strings.EqualFold(u.Host, r.Host)
	}
	switch r.Header.Get("Sec-Fetch-Site") {
	case "cross-site", "same-site":
		return false
	default:
		return true
	}
}

// 无 token 的本机面板限定回环 Host，并拒绝来自其他来源的写请求。
func isLocalPanelRequest(r *http.Request) bool {
	host := r.Host
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if !strings.EqualFold(host, "localhost") && (ip == nil || !ip.IsLoopback()) {
		return false
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return true
	}
	return isSameOriginRequest(r)
}
