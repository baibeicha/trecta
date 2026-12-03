package sub

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/baibeicha/trectacore"
)

// LoadedCandidate represents a single proxy outbound parsed from a subscription
// source, retaining its provenance and extracted fragment tag.
type LoadedCandidate struct {
	Outbound   trectacore.OutboundConfig
	SourceName string
	SourceKind string // "url" | "uri" | "file"
	SourcePath string
	Tag        string
}

// SourceReport summarizes the outcome of loading one input source.
type SourceReport struct {
	Input      string
	SourceName string
	Kind       string // "url" | "uri" | "file" | "dir"
	Parsed     int
	Error      string
}

// LoadOptions controls how LoadSources fetches, walks, and parses inputs.
type LoadOptions struct {
	Recursive   bool
	IncludeYAML bool
	Insecure    bool
	Timeout     time.Duration
	HTTPClient  *http.Client
}

var directProxySchemes = map[string]bool{
	"vless":       true,
	"ss":          true,
	"shadowsocks": true,
	"trojan":      true,
	"socks5":      true,
	"socks":       true,
	"socks5h":     true,
	"ssh":         true,
	"wg":          true,
	"wireguard":   true,
	"masque":      true,
	"trecta":      true,
}

var allowedListExtensions = map[string]bool{
	"":      true,
	".txt":  true,
	".list": true,
	".sub":  true,
	".conf": true,
}

// LoadSources loads proxy candidates from a mix of HTTP(S) subscription URLs,
// direct proxy URIs, local files, and local directories.
func LoadSources(ctx context.Context, inputs []string, opts LoadOptions) ([]LoadedCandidate, []SourceReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(inputs) == 0 {
		return nil, nil, errors.New("sub: no inputs provided")
	}

	var candidates []LoadedCandidate
	reports := make([]SourceReport, 0, len(inputs))

	for _, rawInput := range inputs {
		input := strings.TrimSpace(rawInput)
		if input == "" {
			continue
		}

		lower := strings.ToLower(input)
		if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
			u, parseErr := url.Parse(input)
			if parseErr == nil && u.User != nil {
				// Treat http(s)://user:pass@host:port as a direct HTTP proxy URI.
				cands, rep := loadDirectURI(input)
				candidates = append(candidates, cands...)
				reports = append(reports, rep)
				continue
			}
			cands, rep := loadURLSource(ctx, input, opts)
			candidates = append(candidates, cands...)
			reports = append(reports, rep)
			continue
		}

		if scheme, _, ok := strings.Cut(lower, "://"); ok && directProxySchemes[scheme] {
			cands, rep := loadDirectURI(input)
			candidates = append(candidates, cands...)
			reports = append(reports, rep)
			continue
		}

		info, err := os.Stat(input)
		if err != nil {
			reports = append(reports, SourceReport{
				Input:      input,
				SourceName: sanitizeSourceName(filepath.Base(input)),
				Kind:       "file",
				Error:      err.Error(),
			})
			continue
		}

		if info.IsDir() {
			cands, rep := loadDirSource(ctx, input, opts)
			candidates = append(candidates, cands...)
			reports = append(reports, rep)
			continue
		}

		cands, rep := loadFileSource(ctx, input, "", opts)
		candidates = append(candidates, cands...)
		reports = append(reports, rep)
	}

	if len(candidates) == 0 {
		for _, r := range reports {
			if r.Error != "" {
				return nil, reports, fmt.Errorf("sub: failed to load any candidates (%s: %s)", r.Input, r.Error)
			}
		}
		return nil, reports, errors.New("sub: no valid proxy candidates found in inputs")
	}

	return candidates, reports, nil
}

func loadURLSource(ctx context.Context, rawURL string, opts LoadOptions) ([]LoadedCandidate, SourceReport) {
	srcName := sourceNameFromURL(rawURL)
	rep := SourceReport{
		Input:      rawURL,
		SourceName: srcName,
		Kind:       "url",
	}

	fetchCtx := ctx
	var cancel context.CancelFunc
	if opts.Timeout > 0 {
		fetchCtx, cancel = context.WithTimeout(ctx, opts.Timeout)
		defer cancel()
	}

	raw, err := FetchURL(fetchCtx, opts.HTTPClient, rawURL, opts.Insecure)
	if err != nil {
		rep.Error = err.Error()
		return nil, rep
	}

	parsed, err := Parse(raw, "")
	if err != nil {
		rep.Error = err.Error()
		return nil, rep
	}

	cands := outboundsToCandidates(parsed.Outbounds, srcName, "url", rawURL)
	rep.Parsed = len(cands)
	return cands, rep
}

func loadDirectURI(rawURI string) ([]LoadedCandidate, SourceReport) {
	srcName := "uri"
	rep := SourceReport{
		Input:      rawURI,
		SourceName: srcName,
		Kind:       "uri",
	}

	parsed, err := Parse([]byte(rawURI), "")
	if err != nil {
		rep.Error = err.Error()
		return nil, rep
	}

	cands := outboundsToCandidates(parsed.Outbounds, srcName, "uri", rawURI)
	rep.Parsed = len(cands)
	return cands, rep
}

func loadFileSource(ctx context.Context, path string, overrideSourceName string, opts LoadOptions) ([]LoadedCandidate, SourceReport) {
	srcName := overrideSourceName
	if srcName == "" {
		base := filepath.Base(path)
		ext := filepath.Ext(base)
		srcName = sanitizeSourceName(strings.TrimSuffix(base, ext))
		if srcName == "" {
			srcName = "file"
		}
	}

	rep := SourceReport{
		Input:      path,
		SourceName: srcName,
		Kind:       "file",
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		rep.Error = err.Error()
		return nil, rep
	}

	subURLs, remaining := splitSubscriptionURLs(raw)
	var all []LoadedCandidate
	var errs []string

	if len(subURLs) > 0 {
		seenURL := make(map[string]struct{}, len(subURLs))
		for _, subURL := range subURLs {
			if _, dup := seenURL[subURL]; dup {
				continue
			}
			seenURL[subURL] = struct{}{}
			cands, urlRep := loadURLSource(ctx, subURL, opts)
			if urlRep.Error != "" {
				errs = append(errs, fmt.Sprintf("%s: %s", subURL, urlRep.Error))
				continue
			}
			all = append(all, cands...)
		}
	}

	if len(remaining) > 0 {
		parsed, parseErr := Parse(remaining, "")
		if parseErr != nil {
			if len(all) == 0 {
				errs = append(errs, parseErr.Error())
			}
		} else {
			all = append(all, outboundsToCandidates(parsed.Outbounds, srcName, "file", path)...)
		}
	}

	if len(all) == 0 && len(errs) > 0 {
		rep.Error = strings.Join(errs, "; ")
		return nil, rep
	}

	rep.Parsed = len(all)
	return all, rep
}

// splitSubscriptionURLs extracts http(s) subscription URLs from line-oriented text
// while leaving direct http(s)://user:pass@host proxy URIs and other content intact.
func splitSubscriptionURLs(raw []byte) (urls []string, remaining []byte) {
	text := strings.TrimPrefix(string(raw), "\xef\xbb\xbf")
	lines := strings.Split(text, "\n")
	var rest []string
	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "//") {
			rest = append(rest, rawLine)
			continue
		}
		lower := strings.ToLower(line)
		if (strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")) && !strings.ContainsAny(line, " \t") {
			if u, err := url.Parse(line); err == nil && u.User == nil && u.Host != "" {
				urls = append(urls, line)
				continue
			}
		}
		rest = append(rest, rawLine)
	}
	if len(urls) == 0 {
		return nil, raw
	}
	hasContent := false
	for _, r := range rest {
		t := strings.TrimSpace(r)
		if t != "" && !strings.HasPrefix(t, "#") && !strings.HasPrefix(t, "//") {
			hasContent = true
			break
		}
	}
	if !hasContent {
		return urls, nil
	}
	return urls, []byte(strings.Join(rest, "\n"))
}

func loadDirSource(ctx context.Context, dirPath string, opts LoadOptions) ([]LoadedCandidate, SourceReport) {
	dirBase := sanitizeSourceName(filepath.Base(filepath.Clean(dirPath)))
	if dirBase == "" {
		dirBase = "dir"
	}
	rep := SourceReport{
		Input:      dirPath,
		SourceName: dirBase,
		Kind:       "dir",
	}

	var all []LoadedCandidate
	var errs []string

	err := filepath.WalkDir(dirPath, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			errs = append(errs, walkErr.Error())
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if path == dirPath {
				return nil
			}
			if strings.HasPrefix(name, ".") || !opts.Recursive {
				return filepath.SkipDir
			}
			return nil
		}

		if strings.HasPrefix(name, ".") {
			return nil
		}
		if shouldSkipDirFile(name, opts.IncludeYAML) {
			return nil
		}

		ext := strings.ToLower(filepath.Ext(name))
		if !allowedListExtensions[ext] && !(opts.IncludeYAML && (ext == ".yaml" || ext == ".yml" || ext == ".json")) {
			return nil
		}

		fileSrcName := sanitizeSourceName(strings.TrimSuffix(name, filepath.Ext(name)))
		if fileSrcName == "" {
			fileSrcName = dirBase
		}
		cands, fileRep := loadFileSource(ctx, path, fileSrcName, opts)
		if fileRep.Error != "" {
			errs = append(errs, fmt.Sprintf("%s: %s", name, fileRep.Error))
			return nil
		}
		all = append(all, cands...)
		return nil
	})
	if err != nil {
		rep.Error = err.Error()
		return all, rep
	}
	rep.Parsed = len(all)
	if len(all) == 0 && len(errs) > 0 {
		rep.Error = strings.Join(errs, "; ")
	}
	return all, rep
}

func shouldSkipDirFile(name string, includeYAML bool) bool {
	lower := strings.ToLower(name)
	if strings.HasSuffix(lower, ".bak") || strings.HasSuffix(lower, ".routes.json") {
		return true
	}
	if !includeYAML && strings.HasPrefix(lower, "trecta") && (strings.HasSuffix(lower, ".yaml") || strings.HasSuffix(lower, ".yml")) {
		return true
	}
	return false
}

func outboundsToCandidates(obs []trectacore.OutboundConfig, srcName, srcKind, srcPath string) []LoadedCandidate {
	out := make([]LoadedCandidate, 0, len(obs))
	for _, ob := range obs {
		out = append(out, LoadedCandidate{
			Outbound:   ob,
			SourceName: srcName,
			SourceKind: srcKind,
			SourcePath: srcPath,
			Tag:        ob.Name,
		})
	}
	return out
}

func sourceNameFromURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "url"
	}
	host := strings.ToLower(u.Hostname())
	base := ""
	if p := strings.Trim(u.Path, "/"); p != "" {
		seg := filepath.Base(p)
		seg = strings.TrimSuffix(seg, filepath.Ext(seg))
		if seg != "" && seg != "." && seg != "/" {
			base = seg
		}
	}
	if base != "" && (host == "raw.githubusercontent.com" || host == "gist.githubusercontent.com" || host == "cdn.jsdelivr.net") {
		return sanitizeSourceName(base)
	}
	if base != "" && host != "" {
		return sanitizeSourceName(host + "-" + base)
	}
	if host != "" {
		return sanitizeSourceName(host)
	}
	if base != "" {
		return sanitizeSourceName(base)
	}
	return "url"
}

func sanitizeSourceName(raw string) string {
	s := sanitizeNodeName(raw)
	s = strings.Trim(s, "-_")
	if len(s) > 40 {
		s = strings.Trim(s[:40], "-_")
	}
	return s
}
