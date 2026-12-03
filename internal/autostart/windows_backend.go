package autostart

import (
	"errors"
	"strings"
)

type windowsRunStore interface {
	Get(name string) (val string, exists bool, err error)
	Set(name string, val string) error
	Delete(name string) error
}

type windowsBackend struct {
	store windowsRunStore
}

func newWindowsBackendWithStore(s windowsRunStore) *windowsBackend {
	return &windowsBackend{store: s}
}

func (w *windowsBackend) Enable(opts Options) error {
	cmdLine := FormatWindowsRunCommand(opts)
	return w.store.Set(ValueName, cmdLine)
}

func (w *windowsBackend) Disable() error {
	return w.store.Delete(ValueName)
}

func (w *windowsBackend) Status() (Status, error) {
	val, exists, err := w.store.Get(ValueName)
	if err != nil {
		return Status{Backend: "windows-run"}, err
	}
	return Status{
		Enabled: exists && strings.TrimSpace(val) != "",
		Backend: "windows-run",
		Target:  `HKCU\Software\Microsoft\Windows\CurrentVersion\Run\` + ValueName,
		Command: strings.TrimSpace(val),
	}, nil
}

var _ = errors.Is
