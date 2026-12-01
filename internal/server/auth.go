package server

import (
	"crypto/subtle"
	"net/http"
	"strings"
)

var securityHeaders = map[string]string{
	"X-Content-Type-Options": "nosniff",
	"Referrer-Policy":        "same-origin",
	"Content-Security-Policy": "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; " +
		"object-src 'none'; base-uri 'self'; form-action 'self'",
}

func (s *Server) hasBearerToken(r *http.Request) bool {
	if s.cfg.ConsoleAPIToken == "" {
		return false
	}
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "Bearer ") {
		return false
	}
	tok := strings.TrimSpace(auth[len("Bearer "):])
	if tok == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(tok), []byte(s.cfg.ConsoleAPIToken)) == 1
}

func (s *Server) hasEdgeSecret(r *http.Request) bool {
	if s.cfg.ConsoleAPIToken == "" {
		return false
	}
	sec := strings.TrimSpace(r.Header.Get("X-Edge-Console-Secret"))
	if sec == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(sec), []byte(s.cfg.ConsoleAPIToken)) == 1
}

// Actor identifies the authenticated actor name or nil when unauthenticated.
func (s *Server) Actor(r *http.Request) *string {
	if s.hasEdgeSecret(r) {
		for _, k := range []string{"X-Forwarded-Preferred-Username", "X-Forwarded-User", "X-Forwarded-Email"} {
			if v := r.Header.Get(k); v != "" {
				return &v
			}
		}
	}
	if s.hasBearerToken(r) {
		v := "api-token"
		return &v
	}
	return nil
}

// IsAdmin checks whether the caller has admin privileges via valid Bearer token or edge secret + ADMIN_USERS.
func (s *Server) IsAdmin(r *http.Request) bool {
	if s.hasBearerToken(r) {
		return true
	}
	if s.hasEdgeSecret(r) {
		if s.cfg.AdminUsers["*"] {
			return true
		}
		for _, k := range []string{"X-Forwarded-Preferred-Username", "X-Forwarded-User", "X-Forwarded-Email"} {
			if v := r.Header.Get(k); v != "" && s.cfg.AdminUsers[v] {
				return true
			}
		}
	}
	return false
}

// RequireAdmin returns actor name or 403 APIError if caller lacks admin permissions.
func (s *Server) RequireAdmin(r *http.Request) (string, *APIError) {
	if !s.IsAdmin(r) {
		return "", newAPIError(http.StatusForbidden, "관리자 권한 필요(패스키 로그인 사용자만 변경 가능)")
	}
	if a := s.Actor(r); a != nil {
		return *a, nil
	}
	return "unknown", nil
}

func (s *Server) guardMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if (strings.HasPrefix(path, "/api/") && path != "/api/health") ||
			path == "/openapi.json" || path == "/docs" || path == "/redoc" {
			if !s.hasBearerToken(r) && !s.hasEdgeSecret(r) {
				w.Header().Set("WWW-Authenticate", `Bearer realm="agent-console"`)
				w.Header().Set("X-Content-Type-Options", "nosniff")
				w.Header().Set("Cache-Control", "no-store")
				writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "인증 필요 (Bearer 토큰)"})
				return
			}
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
			if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
				w.Header().Set("X-Content-Type-Options", "nosniff")
				w.Header().Set("Cache-Control", "no-store")
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "다른 사이트에서 보낸 변경 요청 거부"})
				return
			}
		}

		hdr := w.Header()
		if strings.HasPrefix(path, "/api/") {
			hdr.Set("X-Content-Type-Options", "nosniff")
			hdr.Set("Cache-Control", "no-store")
		} else {
			for k, v := range securityHeaders {
				hdr.Set(k, v)
			}
			hdr.Set("Cache-Control", "no-cache")
		}
		next.ServeHTTP(w, r)
	})
}
