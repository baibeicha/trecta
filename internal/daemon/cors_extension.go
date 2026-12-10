package daemon

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/baibeicha/flecta/web"
)

// MiddlewarePriority ensures browser extension CORS headers and preflight
// handling run before route dispatch.
func (d *Daemon) MiddlewarePriority() int { return 10 }

// Middleware implements web.MiddlewareProvider to allow Chrome/Edge and Firefox
// browser extension origins (chrome-extension:// and moz-extension://) to call
// the local Control API, including OPTIONS preflight with X-Trecta-Token.
func (d *Daemon) Middleware() web.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origin := strings.TrimSpace(r.Header.Get("Origin"))
			if origin != "" && isAllowedExtensionOrigin(origin) {
				addVaryOrigin(w.Header())
				h := w.Header()
				h.Set("Access-Control-Allow-Origin", origin)
				h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
				h.Set("Access-Control-Allow-Headers", "Content-Type, X-Trecta-Token")
				h.Set("Access-Control-Max-Age", "300")
				if r.Method == http.MethodOptions {
					w.WriteHeader(http.StatusNoContent)
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

func isAllowedExtensionOrigin(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "chrome-extension" && scheme != "moz-extension" {
		return false
	}
	if u.User != nil || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return false
	}
	if strings.ContainsAny(u.Host, " \t\r\n") {
		return false
	}
	if p := u.EscapedPath(); p != "" && p != "/" {
		return false
	}
	return true
}

func addVaryOrigin(h http.Header) {
	for _, line := range h.Values("Vary") {
		for _, part := range strings.Split(line, ",") {
			if strings.EqualFold(strings.TrimSpace(part), "Origin") {
				return
			}
		}
	}
	h.Add("Vary", "Origin")
}
