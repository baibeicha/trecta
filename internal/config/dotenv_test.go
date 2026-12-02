package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseDotEnv(t *testing.T) {
	input := "\xef\xbb\xbf# comment line\r\n" +
		"\r\n" +
		"MY_HTTP_ADDR=127.0.0.1:8888 # inline comment\r\n" +
		"export MY_HTTP_USER=\"alice\"\r\n" +
		"MY_HTTP_PASS='pass#with$literal\\chars'\r\n" +
		"QUOTED_ESC=\"line1\\nline2\\\"ok\\\"\" # end comment\r\n" +
		"UNQUOTED_HASH=sec#ret123\r\n" +
		"EMPTY=\r\n"

	pairs, err := ParseDotEnv([]byte(input))
	if err != nil {
		t.Fatalf("ParseDotEnv: %v", err)
	}
	want := map[string]string{
		"MY_HTTP_ADDR":  "127.0.0.1:8888",
		"MY_HTTP_USER":  "alice",
		"MY_HTTP_PASS":  `pass#with$literal\chars`,
		"QUOTED_ESC":    "line1\nline2\"ok\"",
		"UNQUOTED_HASH": "sec#ret123",
		"EMPTY":         "",
	}
	if len(pairs) != len(want) {
		t.Fatalf("got %d pairs (%+v), want %d", len(pairs), pairs, len(want))
	}
	for _, p := range pairs {
		if wantVal, ok := want[p.Key]; !ok || p.Value != wantVal {
			t.Fatalf("pair %s=%q, want %q", p.Key, p.Value, wantVal)
		}
	}
}

func TestLoadDotEnvAutoAndExplicit(t *testing.T) {
	cwd := t.TempDir()
	cfgDir := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })
	if err := os.Chdir(cwd); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PRE_SET_VAR", "from-shell")
	t.Setenv("AUTO_CWD_VAR", "")
	_ = os.Unsetenv("AUTO_CWD_VAR")
	t.Setenv("CONFIG_DIR_VAR", "")
	_ = os.Unsetenv("CONFIG_DIR_VAR")
	t.Setenv("EXPLICIT_VAR", "old-val")

	// Sibling .env next to config path should load when CWD has no .env.
	cfgPath := filepath.Join(cfgDir, "trecta.yaml")
	if err := os.WriteFile(filepath.Join(cfgDir, ".env"), []byte("CONFIG_DIR_VAR=from-cfg-dir\nPRE_SET_VAR=ignored\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, n, err := LoadDotEnv("", cfgPath)
	if err != nil {
		t.Fatalf("LoadDotEnv sibling: %v", err)
	}
	if p != filepath.Join(cfgDir, ".env") || n != 1 {
		t.Fatalf("got path=%q n=%d", p, n)
	}
	if got := os.Getenv("CONFIG_DIR_VAR"); got != "from-cfg-dir" {
		t.Fatalf("CONFIG_DIR_VAR=%q", got)
	}
	if got := os.Getenv("PRE_SET_VAR"); got != "from-shell" {
		t.Fatalf("expected existing shell env preserved, got %q", got)
	}

	// .env in launch CWD takes precedence over sibling config-dir .env.
	if err := os.WriteFile(filepath.Join(cwd, ".env"), []byte("AUTO_CWD_VAR=from-cwd\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p2, n2, err := LoadDotEnv("", cfgPath)
	if err != nil {
		t.Fatalf("LoadDotEnv cwd: %v", err)
	}
	if p2 != ".env" || n2 != 1 || os.Getenv("AUTO_CWD_VAR") != "from-cwd" {
		t.Fatalf("unexpected cwd load: path=%q n=%d val=%q", p2, n2, os.Getenv("AUTO_CWD_VAR"))
	}

	// Explicit --env overrides existing process vars and fails when missing.
	customEnv := filepath.Join(t.TempDir(), "prod.env")
	if err := os.WriteFile(customEnv, []byte("EXPLICIT_VAR=overridden-from-flag\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p3, n3, err := LoadDotEnv(customEnv, cfgPath)
	if err != nil {
		t.Fatalf("LoadDotEnv explicit: %v", err)
	}
	if p3 != customEnv || n3 != 1 || os.Getenv("EXPLICIT_VAR") != "overridden-from-flag" {
		t.Fatalf("unexpected explicit load: path=%q n=%d val=%q", p3, n3, os.Getenv("EXPLICIT_VAR"))
	}

	if _, _, err := LoadDotEnv(filepath.Join(cwd, "missing.env"), cfgPath); err == nil {
		t.Fatal("expected error for missing explicit --env file")
	}
}
