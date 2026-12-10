package app

import (
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5/middleware"
)

// Give the logger a separate sanitized request, then restore the real query
// only for the authenticated handler. Codes/state never enter app access logs.
// A reverse proxy's logging policy must be configured separately by operators.
func backupOAuthSafeLogger(next http.Handler) http.Handler {
	ordinary := middleware.Logger(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 所有 OAuth 回调都把 code/state 放在 query 里（Google Drive、Linux.do、
		// 外部邮箱 Gmail/Outlook）。只认 drive 一条路径时，其余几条的授权码
		// 会原样写进访问日志。
		if !isOAuthCallbackPath(r.URL.Path) {
			ordinary.ServeHTTP(w, r)
			return
		}
		safe := r.Clone(r.Context())
		u := *r.URL
		u.RawQuery = ""
		u.ForceQuery = false
		u.Fragment = ""
		safe.URL = &u
		safe.RequestURI = u.RequestURI()
		middleware.Logger(http.HandlerFunc(func(w http.ResponseWriter, logged *http.Request) {
			next.ServeHTTP(w, r.WithContext(logged.Context()))
		})).ServeHTTP(w, safe)
	})
}

func isOAuthCallbackPath(path string) bool {
	if strings.HasSuffix(path, "/callback") &&
		(strings.HasPrefix(path, "/api/admin/backups/drive/oauth/") ||
			strings.HasPrefix(path, "/api/external-imap-oauth/")) {
		return true
	}
	return path == "/api/auth/linuxdo/callback"
}
