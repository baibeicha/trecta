package daemon

import (
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/baibeicha/flecta/web"
)

const allowedExtensionIDsEnv = "TRECTA_ALLOWED_EXTENSION_IDS"

// MiddlewarePriority ensures browser extension CORS headers and preflight
// handling run before route dispatch.
func (d *Daemon) MiddlewarePriority() int { return 10 }

// Middleware implements web.MiddlewareProvider to allow explicitly allowlisted
// Chrome/Edge and Firefox browser extension origins (chrome-extension:// and
// moz-extension://) to call the local Control API, including OPTIONS preflight
// with X-Trecta-Token.
func (d *Daemon) Middleware() web.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origin := strings.TrimSpace(r.Header.Get("Origin"))
			if origin != "" && d.isAllowedExtensionOrigin(origin) {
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

func (d *Daemon) isAllowedExtensionOrigin(raw string) bool {
	return isAllowedExtensionOriginWithList(raw, d.effectiveExtensionAllowlist())
}

func (d *Daemon) effectiveExtensionAllowlist() []string {
	var out []string
	for _, id := range d.allowedExtensionIDs {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	if rawEnv := strings.TrimSpace(os.Getenv(allowedExtensionIDsEnv)); rawEnv != "" {
		for _, part := range strings.Split(rawEnv, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				out = append(out, trimmed)
			}
		}
	}
	return out
}

func isAllowedExtensionOriginWithList(raw string, allowlist []string) bool {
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
	if len(allowlist) == 0 {
		return false
	}
	fullOrigin := scheme + "://" + u.Host
	for _, entry := range allowlist {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if entry == "*" {
			return true
		}
		if strings.EqualFold(entry, u.Host) || strings.EqualFold(entry, fullOrigin) {
			return true
		}
	}
	return false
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
