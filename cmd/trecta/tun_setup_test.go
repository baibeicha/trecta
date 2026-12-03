package main

import (
	"strings"
	"testing"
)

func TestBuildSelfElevateArgs(t *testing.T) {
	args := buildSelfElevateArgs("/home/u/go/bin/trecta", "install", linuxTUNInstallConfig{
		rootless: true,
	})
	got := strings.Join(args, " ")
	want := "/home/u/go/bin/trecta tun install"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	noRootless := buildSelfElevateArgs("/home/u/go/bin/trecta", "install", linuxTUNInstallConfig{
		rootless: false,
		force:    true,
	})
	if joined := strings.Join(noRootless, " "); !strings.Contains(joined, "--rootless=false") || !strings.Contains(joined, "--force") {
		t.Fatalf("expected --rootless=false and --force in %q", joined)
	}
}

func TestFormatPolkitResolvedRule(t *testing.T) {
	rule, err := formatPolkitResolvedRule("alice")
	if err != nil {
		t.Fatalf("formatPolkitResolvedRule: %v", err)
	}
	if !strings.Contains(rule, `subject.user == "alice"`) ||
		!strings.Contains(rule, `org.freedesktop.resolve1.set-dns-servers`) {
		t.Fatalf("unexpected polkit rule:\n%s", rule)
	}

	for _, bad := range []string{"", "root", `alice"; drop()`, "bob\nnewline", "bad user"} {
		if _, err := formatPolkitResolvedRule(bad); err == nil {
			t.Fatalf("expected validation error for username %q", bad)
		}
	}
}
