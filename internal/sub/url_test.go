package sub

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNormalizeShareURL(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{
			in:   "https://drive.google.com/file/d/1SHtkWs1_0qqB6Xzzt-Fbx5QdYYMCMKwJ/view?usp=drive_link",
			want: "https://drive.google.com/uc?export=download&id=1SHtkWs1_0qqB6Xzzt-Fbx5QdYYMCMKwJ",
		},
		{
			in:   "https://drive.google.com/open?id=abc123",
			want: "https://drive.google.com/uc?export=download&id=abc123",
		},
		{
			in:   "https://drive.google.com/uc?id=xyz999",
			want: "https://drive.google.com/uc?export=download&id=xyz999",
		},
		{
			in:      "https://drive.google.com/drive/folders/1AbCdEf",
			wantErr: true,
		},
		{
			in:   "https://docs.google.com/document/d/doc123/edit?usp=sharing",
			want: "https://docs.google.com/document/d/doc123/export?format=txt",
		},
		{
			in:   "https://github.com/baibeicha/trecta/blob/main/trecta.yaml",
			want: "https://raw.githubusercontent.com/baibeicha/trecta/main/trecta.yaml",
		},
		{
			in:   "https://gitlab.com/org/repo/-/blob/main/config.yaml",
			want: "https://gitlab.com/org/repo/-/raw/main/config.yaml",
		},
		{
			in:   "https://pastebin.com/AbCd1234",
			want: "https://pastebin.com/raw/AbCd1234",
		},
		{
			in:   "https://raw.githubusercontent.com/baibeicha/trecta/main/trecta.yaml",
			want: "https://raw.githubusercontent.com/baibeicha/trecta/main/trecta.yaml",
		},
	}

	for _, tc := range cases {
		got, err := NormalizeShareURL(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Fatalf("NormalizeShareURL(%q): expected error, got %q", tc.in, got)
			}
			continue
		}
		if err != nil {
			t.Fatalf("NormalizeShareURL(%q): unexpected error: %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("NormalizeShareURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestFetchURLHandlesGoogleDriveConfirmAndRejectsHTML(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/uc":
			if r.URL.Query().Get("confirm") == "t" {
				w.Header().Set("Content-Type", "text/yaml")
				_, _ = w.Write([]byte("trecta:\n  version: 1\n  default_outbound: direct\n"))
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!doctype html><html><body><form id="download-form" action="/download" method="get"><input type="hidden" name="id" value="123"><input type="hidden" name="export" value="download"><input type="hidden" name="confirm" value="t"><input type="hidden" name="uuid" value="u-99"></form></body></html>`))
		case "/download":
			if r.URL.Query().Get("confirm") != "t" || r.URL.Query().Get("uuid") != "u-99" {
				http.Error(w, "missing confirm", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte("trecta:\n  version: 1\n  default_outbound: direct\n"))
		case "/html-only":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<!DOCTYPE html><html><body>Not YAML</body></html>"))
		case "/login":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><body>Sign in at https://accounts.google.com/ServiceLogin</body></html>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Test HTML confirm extraction directly + FetchURL rejection of arbitrary HTML.
	confirmURL, ok := extractGoogleDriveConfirmURL(srv.URL+"/uc?id=123", []byte(`<form id="download-form" action="/download" method="get"><input type="hidden" name="id" value="123"><input type="hidden" name="confirm" value="t"><input type="hidden" name="uuid" value="u-99"></form>`))
	if !ok || !strings.Contains(confirmURL, "confirm=t") || !strings.Contains(confirmURL, "uuid=u-99") {
		t.Fatalf("unexpected extracted confirmURL: ok=%v url=%q", ok, confirmURL)
	}
	raw, err := FetchURL(context.Background(), srv.Client(), confirmURL, false)
	if err != nil {
		t.Fatalf("FetchURL on confirmURL failed: %v", err)
	}
	if !strings.Contains(string(raw), "default_outbound: direct") {
		t.Fatalf("unexpected body: %q", string(raw))
	}

	if _, err := FetchURL(context.Background(), srv.Client(), srv.URL+"/html-only", false); err == nil {
		t.Fatal("expected FetchURL to reject plain HTML payload")
	}
	if _, err := FetchURL(context.Background(), srv.Client(), srv.URL+"/login", false); err == nil || !strings.Contains(err.Error(), "authentication") {
		t.Fatalf("expected auth hint error on login HTML, got: %v", err)
	}
}
