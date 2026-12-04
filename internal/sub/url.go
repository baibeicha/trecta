package sub

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

var (
	driveConfirmFormActionRe = regexp.MustCompile(`(?is)<form[^>]*\bid=["']?download-form["']?[^>]*\baction=["']([^"']+)["']`)
	driveHiddenInputRe       = regexp.MustCompile(`(?is)<input[^>]*\btype=["']?hidden["']?[^>]*>`)
	htmlNameAttrRe           = regexp.MustCompile(`(?is)\bname=["']([^"']+)["']`)
	htmlValueAttrRe          = regexp.MustCompile(`(?is)\bvalue=["']([^"']*)["']`)
	driveConfirmHrefRe       = regexp.MustCompile(`(?is)href=["']([^"']*uc\?[^"']*confirm=[^"']+)["']`)
)

// IsHTTPURL reports whether raw starts with http:// or https://.
func IsHTTPURL(raw string) bool {
	lower := strings.ToLower(strings.TrimSpace(raw))
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
}

// NormalizeShareURL converts common web viewer URLs (Google Drive file/open links,
// Google Docs, GitHub/GitLab blob links, Pastebin pages) into direct raw-download URLs.
// Normal raw HTTP(S) URLs are returned unchanged.
func NormalizeShareURL(rawURL string) (string, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return "", fmt.Errorf("empty url")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("invalid url %q: %w", rawURL, err)
	}
	host := strings.ToLower(u.Hostname())

	switch host {
	case "drive.google.com", "drive.usercontent.google.com":
		return normalizeGoogleDriveURL(u)
	case "docs.google.com":
		segs := splitCleanPath(u.Path)
		if len(segs) >= 3 && segs[0] == "document" && segs[1] == "d" && segs[2] != "" {
			return "https://docs.google.com/document/d/" + url.PathEscape(segs[2]) + "/export?format=txt", nil
		}
	case "github.com":
		// https://github.com/<owner>/<repo>/blob/<branch>/<path...>
		segs := splitCleanPath(u.Path)
		if len(segs) >= 5 && segs[2] == "blob" {
			rawPath := "/" + segs[0] + "/" + segs[1] + "/" + strings.Join(segs[3:], "/")
			return "https://raw.githubusercontent.com" + rawPath, nil
		}
	case "gitlab.com":
		if strings.Contains(u.Path, "/-/blob/") {
			copied := *u
			copied.Path = strings.Replace(copied.Path, "/-/blob/", "/-/raw/", 1)
			return copied.String(), nil
		}
	case "pastebin.com":
		segs := splitCleanPath(u.Path)
		if len(segs) == 1 && segs[0] != "" {
			return "https://pastebin.com/raw/" + url.PathEscape(segs[0]), nil
		}
	}

	return trimmed, nil
}

func normalizeGoogleDriveURL(u *url.URL) (string, error) {
	segs := splitCleanPath(u.Path)
	lowerPath := strings.ToLower(u.Path)
	if strings.Contains(lowerPath, "/folders/") {
		return "", fmt.Errorf("google drive folder link cannot be loaded as a single file (share the specific file link)")
	}

	fileID := ""
	// /file/d/<ID>/view...
	for i := 0; i+2 < len(segs); i++ {
		if segs[i] == "file" && segs[i+1] == "d" && segs[i+2] != "" {
			fileID = segs[i+2]
			break
		}
	}
	if fileID == "" {
		fileID = strings.TrimSpace(u.Query().Get("id"))
	}
	if fileID != "" {
		if strings.EqualFold(u.Hostname(), "drive.usercontent.google.com") && u.Query().Get("export") == "download" {
			return u.String(), nil
		}
		q := url.Values{}
		q.Set("export", "download")
		q.Set("id", fileID)
		if resourceKey := strings.TrimSpace(u.Query().Get("resourcekey")); resourceKey != "" {
			q.Set("resourcekey", resourceKey)
		}
		return "https://drive.google.com/uc?" + q.Encode(), nil
	}
	return u.String(), nil
}

func splitCleanPath(p string) []string {
	parts := strings.Split(strings.Trim(p, "/"), "/")
	out := make([]string, 0, len(parts))
	for _, s := range parts {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func isGoogleDriveHost(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "drive.google.com" || h == "drive.usercontent.google.com" || strings.HasSuffix(h, ".googleusercontent.com")
}

func isGoogleLoginPage(finalURL string, body []byte) bool {
	if u, err := url.Parse(finalURL); err == nil && strings.EqualFold(u.Hostname(), "accounts.google.com") {
		return true
	}
	lower := strings.ToLower(string(body[:min(len(body), 4096)]))
	return strings.Contains(lower, "accounts.google.com/servicelogin") || strings.Contains(lower, "servicelogin")
}

func looksLikeHTML(contentType string, body []byte) bool {
	ct := strings.ToLower(contentType)
	trimmed := strings.ToLower(strings.TrimSpace(string(body[:min(len(body), 512)])))
	if strings.HasPrefix(trimmed, "<!doctype html") || strings.HasPrefix(trimmed, "<html") {
		return true
	}
	return strings.Contains(ct, "text/html") && strings.Contains(trimmed, "<")
}

// extractGoogleDriveConfirmURL parses Google Drive's large-file virus-scan
// confirmation HTML page and returns the next direct download URL if present.
func extractGoogleDriveConfirmURL(baseURL string, body []byte) (string, bool) {
	html := string(body)
	if m := driveConfirmFormActionRe.FindStringSubmatch(html); len(m) == 2 {
		action := strings.ReplaceAll(strings.TrimSpace(m[1]), "&amp;", "&")
		target, err := url.Parse(action)
		if err == nil {
			if !target.IsAbs() {
				if base, berr := url.Parse(baseURL); berr == nil {
					target = base.ResolveReference(target)
				}
			}
			q := target.Query()
			for _, inp := range driveHiddenInputRe.FindAllString(html, -1) {
				nm := htmlNameAttrRe.FindStringSubmatch(inp)
				if len(nm) != 2 {
					continue
				}
				val := ""
				if vm := htmlValueAttrRe.FindStringSubmatch(inp); len(vm) == 2 {
					val = vm[1]
				}
				q.Set(nm[1], val)
			}
			target.RawQuery = q.Encode()
			return target.String(), true
		}
	}
	if m := driveConfirmHrefRe.FindStringSubmatch(html); len(m) == 2 {
		href := strings.ReplaceAll(strings.TrimSpace(m[1]), "&amp;", "&")
		if target, err := url.Parse(href); err == nil {
			if base, berr := url.Parse(baseURL); berr == nil {
				target = base.ResolveReference(target)
			}
			return target.String(), true
		}
	}
	return "", false
}
