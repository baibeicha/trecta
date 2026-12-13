package config

import (
	"mime"
	"net/http"
	"net/url"
	"strings"

	"github.com/baibeicha/flecta/web"
)

// CSRFMiddleware protects mutating Control API endpoints (POST, PUT, DELETE, PATCH)
// against browser no-cors CSRF attacks even when adminToken is empty on loopback.
func CSRFMiddleware(allowOrigin func(string) bool) web.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if isMutatingMethod(r.Method) && (strings.HasPrefix(r.URL.Path, "/api/v1/") || r.URL.Path == "/api/v1") {
				if err := ValidateMutatingRequest(r, allowOrigin); err != nil {
					web.WriteError(w, r, err)
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// ValidateMutatingRequest enforces origin/Sec-Fetch-Site and token/safe-Content-Type
// rules on mutating HTTP requests.
func ValidateMutatingRequest(r *http.Request, allowOrigin func(string) bool) *web.Error {
	if r == nil {
		return nil
	}
	if IsCrossSiteOrForeignOrigin(r, allowOrigin) {
		return web.Forbidden("cross-origin request rejected")
	}

	hasToken := strings.TrimSpace(r.Header.Get("X-Trecta-Token")) != "" ||
		strings.TrimSpace(r.Header.Get("Authorization")) != ""
	if hasToken {
		return nil
	}

	ct := strings.TrimSpace(r.Header.Get("Content-Type"))
	if ct != "" {
		mediaType, _, err := mime.ParseMediaType(ct)
		if err != nil || !isSafeControlContentType(mediaType) {
			return web.Forbidden("mutating request requires X-Trecta-Token/Authorization or application/json or application/yaml Content-Type")
		}
		return nil
	}

	// Empty Content-Type is only permitted for empty-body CLI/same-origin requests
	// (e.g., `trecta stop` or `POST /api/v1/reload` with nil body), never when a body is sent.
	if r.ContentLength != 0 {
		return web.Forbidden("mutating request with body requires X-Trecta-Token/Authorization or application/json or application/yaml Content-Type")
	}
	return nil
}

// IsCrossSiteOrForeignOrigin reports whether r carries a cross-site Sec-Fetch-Site
// header or a non-same-origin Origin header that is not explicitly allowlisted.
func IsCrossSiteOrForeignOrigin(r *http.Request, allowOrigin func(string) bool) bool {
	if r == nil {
		return false
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	secFetchSite := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))

	originAllowedExt := origin != "" && allowOrigin != nil && allowOrigin(origin)
	if strings.EqualFold(secFetchSite, "cross-site") && !originAllowedExt {
		return true
	}
	if origin != "" && !originAllowedExt && !IsSameOrigin(origin, r.Host) {
		return true
	}
	return false
}

// IsSameOrigin reports whether rawOrigin is an http(s) origin whose host matches reqHost.
func IsSameOrigin(rawOrigin, reqHost string) bool {
	if rawOrigin == "" || reqHost == "" {
		return false
	}
	u, err := url.Parse(rawOrigin)
	if err != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return false
	}
	if u.User != nil || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	if p := u.EscapedPath(); p != "" && p != "/" {
		return false
	}
	return strings.EqualFold(u.Host, strings.TrimSpace(reqHost))
}

func isMutatingMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch:
		return true
	default:
		return false
	}
}

func isSafeControlContentType(mediaType string) bool {
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	switch mt {
	case "application/json", "application/yaml", "application/x-yaml", "text/yaml":
		return true
	}
	return strings.HasSuffix(mt, "+json") || strings.HasSuffix(mt, "+yaml")
}
