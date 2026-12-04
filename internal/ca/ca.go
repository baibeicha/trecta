// Package ca manages the local trecta MITM Root CA certificate and key
// files and optional OS trust-store installation.
package ca

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/baibeicha/trectacore/mitm"
)

// DefaultDir returns the default directory for storing trecta's Root CA.
func DefaultDir() string {
	if runtime.GOOS == "windows" {
		if base := os.Getenv("LOCALAPPDATA"); base != "" {
			return filepath.Join(base, "trecta", "ca")
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".trecta", "ca")
	}
	return filepath.Join(".", ".trecta", "ca")
}

// DefaultPaths returns the default (certPath, keyPath) under dir (or DefaultDir).
func DefaultPaths(dir string) (string, string) {
	if dir == "" {
		dir = DefaultDir()
	}
	return filepath.Join(dir, "trecta-ca.crt"), filepath.Join(dir, "trecta-ca.key")
}

// Init generates and saves a new Root CA at certPath and keyPath if not already present.
func Init(certPath, keyPath string) (*mitm.CA, error) {
	if certPath == "" || keyPath == "" {
		certPath, keyPath = DefaultPaths("")
	}
	if _, err := os.Stat(certPath); err == nil {
		if _, kerr := os.Stat(keyPath); kerr == nil {
			return mitm.LoadCA(certPath, keyPath)
		}
	}

	if err := os.MkdirAll(filepath.Dir(certPath), 0o755); err != nil {
		return nil, fmt.Errorf("ca: mkdir %q: %w", filepath.Dir(certPath), err)
	}
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o755); err != nil {
		return nil, fmt.Errorf("ca: mkdir %q: %w", filepath.Dir(keyPath), err)
	}

	ca, err := mitm.GenerateCA("trecta Local MITM CA", 3650*24*time.Hour)
	if err != nil {
		return nil, err
	}
	if err := ca.SaveCA(certPath, keyPath); err != nil {
		return nil, err
	}
	return ca, nil
}

// LoadOrCreate loads an existing Root CA from certPath/keyPath or generates a new one.
func LoadOrCreate(certPath, keyPath string) (*mitm.CA, error) {
	return Init(certPath, keyPath)
}

// InstallUserRoot installs the CA certificate at certPath into the current user's
// Windows Trusted Root Certification Authorities store via certutil.
func InstallUserRoot(certPath string) error {
	if certPath == "" {
		certPath, _ = DefaultPaths("")
	}
	if _, err := os.Stat(certPath); err != nil {
		return fmt.Errorf("ca: certificate not found at %q: %w", certPath, err)
	}
	if runtime.GOOS != "windows" {
		return errors.New("ca: automatic user root installation is currently implemented for Windows; import " + certPath + " manually")
	}
	cmd := exec.Command("certutil", "-user", "-addstore", "Root", certPath)
	setHiddenCmdAttr(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("ca: certutil failed: %w (%s)", err, string(out))
	}
	return nil
}
