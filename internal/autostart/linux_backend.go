package autostart

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	systemdUnitName = "trecta.service"
	xdgDesktopName  = "trecta-serve.desktop"
)

type linuxRunner interface {
	LookPath(file string) (string, error)
	Run(ctx context.Context, name string, args ...string) (string, error)
	ReadFile(path string) ([]byte, error)
	WriteFile(path string, data []byte, perm os.FileMode) error
	Remove(path string) error
	Stat(path string) (os.FileInfo, error)
	ConfigHome() string
}

type linuxBackend struct {
	runner linuxRunner
}

func newLinuxBackendWithRunner(r linuxRunner) *linuxBackend {
	return &linuxBackend{runner: r}
}

func (b *linuxBackend) unitPath() string {
	return filepath.Join(b.runner.ConfigHome(), "systemd", "user", systemdUnitName)
}

func (b *linuxBackend) desktopPath() string {
	return filepath.Join(b.runner.ConfigHome(), "autostart", xdgDesktopName)
}

func (b *linuxBackend) hasSystemdUser(ctx context.Context) bool {
	if _, err := b.runner.LookPath("systemctl"); err != nil {
		return false
	}
	out, err := b.runner.Run(ctx, "systemctl", "--user", "show-environment")
	_ = out
	return err == nil
}

func (b *linuxBackend) Enable(opts Options) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if b.hasSystemdUser(ctx) {
		unitPath := b.unitPath()
		content := FormatSystemdUnit(opts)
		if err := b.runner.WriteFile(unitPath, []byte(content), 0o644); err != nil {
			return fmt.Errorf("autostart systemd: write %s: %w", unitPath, err)
		}
		if out, err := b.runner.Run(ctx, "systemctl", "--user", "daemon-reload"); err != nil {
			return fmt.Errorf("autostart systemd daemon-reload: %w (%s)", err, out)
		}
		// Enable only (without --now) so an already-running trecta instance does not collide on ports.
		if out, err := b.runner.Run(ctx, "systemctl", "--user", "enable", systemdUnitName); err != nil {
			return fmt.Errorf("autostart systemd enable: %w (%s)", err, out)
		}
		_ = b.runner.Remove(b.desktopPath())
		return nil
	}

	desktopPath := b.desktopPath()
	content := FormatXDGDesktop(opts)
	if err := b.runner.WriteFile(desktopPath, []byte(content), 0o644); err != nil {
		return fmt.Errorf("autostart xdg: write %s: %w", desktopPath, err)
	}
	return nil
}

func (b *linuxBackend) Disable() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var errs []error
	unitPath := b.unitPath()
	if b.hasSystemdUser(ctx) {
		_, _ = b.runner.Run(ctx, "systemctl", "--user", "disable", systemdUnitName)
	}
	if err := b.runner.Remove(unitPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		errs = append(errs, fmt.Errorf("remove %s: %w", unitPath, err))
	}
	if b.hasSystemdUser(ctx) {
		_, _ = b.runner.Run(ctx, "systemctl", "--user", "daemon-reload")
	}

	desktopPath := b.desktopPath()
	if err := b.runner.Remove(desktopPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		errs = append(errs, fmt.Errorf("remove %s: %w", desktopPath, err))
	}
	return errors.Join(errs...)
}

func (b *linuxBackend) Status() (Status, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	unitPath := b.unitPath()
	if raw, err := b.runner.ReadFile(unitPath); err == nil {
		enabled := true
		if b.hasSystemdUser(ctx) {
			out, ierr := b.runner.Run(ctx, "systemctl", "--user", "is-enabled", systemdUnitName)
			if ierr != nil && strings.TrimSpace(out) != "enabled" {
				enabled = false
			}
		}
		if enabled {
			return Status{
				Enabled: true,
				Backend: "systemd-user",
				Target:  unitPath,
				Command: extractINIField(string(raw), "ExecStart="),
			}, nil
		}
	}

	desktopPath := b.desktopPath()
	if raw, err := b.runner.ReadFile(desktopPath); err == nil {
		return Status{
			Enabled: true,
			Backend: "xdg-autostart",
			Target:  desktopPath,
			Command: extractINIField(string(raw), "Exec="),
		}, nil
	}

	backend := "xdg-autostart"
	target := desktopPath
	if b.hasSystemdUser(ctx) {
		backend = "systemd-user"
		target = unitPath
	}
	return Status{
		Enabled: false,
		Backend: backend,
		Target:  target,
	}, nil
}

func extractINIField(content, prefix string) string {
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(trimmed, prefix))
		}
	}
	return ""
}
