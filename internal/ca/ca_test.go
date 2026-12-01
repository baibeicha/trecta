package ca

import (
	"path/filepath"
	"testing"
)

func TestInitAndReloadCA(t *testing.T) {
	dir := t.TempDir()
	certPath, keyPath := DefaultPaths(dir)

	ca1, err := Init(certPath, keyPath)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	if len(ca1.CertPEM()) == 0 {
		t.Fatal("expected non-empty CA PEM")
	}

	ca2, err := LoadOrCreate(certPath, keyPath)
	if err != nil {
		t.Fatalf("LoadOrCreate: %v", err)
	}
	if string(ca1.CertPEM()) != string(ca2.CertPEM()) {
		t.Fatal("expected LoadOrCreate to reload existing CA rather than regenerating")
	}
	if filepath.Base(certPath) != "trecta-ca.crt" {
		t.Fatalf("unexpected cert path %q", certPath)
	}
}
