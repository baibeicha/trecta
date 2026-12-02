package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// EnvPair represents a single parsed key=value entry from a .env file.
type EnvPair struct {
	Key   string
	Value string
}

// ResolveDotEnv locates the .env file to load.
// When explicit is non-empty, it returns explicit verbatim.
// Otherwise it checks ".env" in the current working directory first, and falls
// back to a ".env" sibling of configPath when configPath lives elsewhere.
func ResolveDotEnv(explicit, configPath string) (string, bool) {
	if trimmed := strings.TrimSpace(explicit); trimmed != "" {
		return trimmed, true
	}
	if isRegularFile(".env") {
		return ".env", true
	}
	if strings.TrimSpace(configPath) != "" {
		sibling := filepath.Join(filepath.Dir(configPath), ".env")
		if isRegularFile(sibling) {
			return sibling, true
		}
	}
	return "", false
}

func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// LoadDotEnv resolves, parses, and exports variables from a .env file into the
// current process environment.
// When explicit is non-empty, missing/unreadable files fail loudly and entries
// overwrite existing environment variables; auto-discovered .env files preserve
// variables already exported in the parent shell.
func LoadDotEnv(explicit, configPath string) (string, int, error) {
	path, ok := ResolveDotEnv(explicit, configPath)
	if !ok {
		return "", 0, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return path, 0, fmt.Errorf("env: read %q: %w", path, err)
	}
	pairs, err := ParseDotEnv(raw)
	if err != nil {
		return path, 0, fmt.Errorf("env: parse %q: %w", path, err)
	}

	overwrite := strings.TrimSpace(explicit) != ""
	applied := 0
	for _, p := range pairs {
		if !overwrite {
			if _, exists := os.LookupEnv(p.Key); exists {
				continue
			}
		}
		if err := os.Setenv(p.Key, p.Value); err != nil {
			return path, applied, fmt.Errorf("env: set %q: %w", p.Key, err)
		}
		applied++
	}
	return path, applied, nil
}

// ParseDotEnv parses dotenv-formatted bytes into ordered key/value pairs.
func ParseDotEnv(data []byte) ([]EnvPair, error) {
	content := strings.TrimPrefix(string(data), "\xef\xbb\xbf") // Strip UTF-8 BOM if present.
	content = strings.ReplaceAll(content, "\r\n", "\n")

	lines := strings.Split(content, "\n")
	pairs := make([]EnvPair, 0, len(lines))
	for i, rawLine := range lines {
		lineNum := i + 1
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "export ") || strings.HasPrefix(line, "export\t") {
			line = strings.TrimSpace(line[len("export"):])
		}
		eq := strings.IndexByte(line, '=')
		if eq < 0 {
			return nil, fmt.Errorf("line %d: expected KEY=VALUE", lineNum)
		}
		key := strings.TrimSpace(line[:eq])
		if key == "" || strings.ContainsAny(key, " \t") {
			return nil, fmt.Errorf("line %d: invalid variable name %q", lineNum, key)
		}
		val, err := parseDotEnvValue(strings.TrimSpace(line[eq+1:]), lineNum)
		if err != nil {
			return nil, err
		}
		pairs = append(pairs, EnvPair{Key: key, Value: val})
	}
	return pairs, nil
}

func parseDotEnvValue(raw string, lineNum int) (string, error) {
	if raw == "" {
		return "", nil
	}
	switch raw[0] {
	case '"':
		return parseDoubleQuotedEnvValue(raw[1:], lineNum)
	case '\'':
		end := strings.IndexByte(raw[1:], '\'')
		if end < 0 {
			return "", fmt.Errorf("line %d: unterminated single-quoted value", lineNum)
		}
		rest := strings.TrimSpace(raw[1+end+1:])
		if rest != "" && !strings.HasPrefix(rest, "#") {
			return "", fmt.Errorf("line %d: unexpected trailing characters after quote", lineNum)
		}
		return raw[1 : 1+end], nil
	default:
		// Strip inline comments only when separated by whitespace so values like "pass#1" remain intact.
		for i := 0; i < len(raw); i++ {
			if raw[i] == '#' && i > 0 && (raw[i-1] == ' ' || raw[i-1] == '\t') {
				raw = raw[:i]
				break
			}
		}
		return strings.TrimSpace(raw), nil
	}
}

func parseDoubleQuotedEnvValue(s string, lineNum int) (string, error) {
	var b strings.Builder
	escaped := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if escaped {
			switch ch {
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			case '\\', '"':
				b.WriteByte(ch)
			default:
				b.WriteByte('\\')
				b.WriteByte(ch)
			}
			escaped = false
			continue
		}
		if ch == '\\' {
			escaped = true
			continue
		}
		if ch == '"' {
			rest := strings.TrimSpace(s[i+1:])
			if rest != "" && !strings.HasPrefix(rest, "#") {
				return "", fmt.Errorf("line %d: unexpected trailing characters after quote", lineNum)
			}
			return b.String(), nil
		}
		b.WriteByte(ch)
	}
	return "", fmt.Errorf("line %d: unterminated double-quoted value", lineNum)
}
