package sysproxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	regProxyEnable   = "ProxyEnable"
	regProxyServer   = "ProxyServer"
	regProxyOverride = "ProxyOverride"
)

// ErrUnsupported is returned on platforms where OS-level system proxy
// automation is not implemented.
var ErrUnsupported = errors.New("system proxy is only supported on Windows and Linux (GNOME/KDE)")

// Status describes the current OS system proxy state.
type Status struct {
	Enabled  bool
	Server   string
	Override string
	Backend  string
}

type osProxyBackend interface {
	Enable(proxyAddr string, bypass []string) error
	Restore() error
	Disable() error
	Status() (Status, error)
}

type registryStore interface {
	GetDWORD(name string) (val uint32, exists bool, err error)
	SetDWORD(name string, val uint32) error
	GetString(name string) (val string, exists bool, err error)
	SetString(name string, val string) error
	DeleteValue(name string) error
	Notify() error
}

type backupState struct {
	HadEnable     bool   `json:"had_enable"`
	ProxyEnable   uint32 `json:"proxy_enable"`
	HadServer     bool   `json:"had_server"`
	ProxyServer   string `json:"proxy_server"`
	HadOverride   bool   `json:"had_override"`
	ProxyOverride string `json:"proxy_override"`
}

// Manager manages OS system proxy settings with JSON backup/restore.
type Manager struct {
	BackupPath string
	store      registryStore
	backend    osProxyBackend
}

// NewManager creates a Manager using the platform's OS system proxy backend and
// the given JSON backup path.
func NewManager(backupPath string) *Manager {
	if b := newOSProxyBackend(backupPath); b != nil {
		return &Manager{
			BackupPath: backupPath,
			backend:    b,
		}
	}
	return &Manager{
		BackupPath: backupPath,
		store:      newOSRegistryStore(),
	}
}

func newManagerWithStore(backupPath string, store registryStore) *Manager {
	return &Manager{
		BackupPath: backupPath,
		store:      store,
	}
}

// Enable snapshots original registry values to BackupPath (if not already backed up),
// configures ProxyEnable=1, ProxyServer=proxyAddr, ProxyOverride=join(bypass, ";"),
// and notifies WinINET of the change.
func (m *Manager) Enable(proxyAddr string, bypass []string) error {
	if m.backend != nil {
		return m.backend.Enable(proxyAddr, bypass)
	}
	if strings.TrimSpace(proxyAddr) == "" {
		return errors.New("sysproxy: proxyAddr must not be empty")
	}

	if err := m.ensureBackup(); err != nil {
		return err
	}

	if err := m.store.SetDWORD(regProxyEnable, 1); err != nil {
		return fmt.Errorf("sysproxy: set %s: %w", regProxyEnable, err)
	}
	if err := m.store.SetString(regProxyServer, proxyAddr); err != nil {
		return fmt.Errorf("sysproxy: set %s: %w", regProxyServer, err)
	}
	if err := m.store.SetString(regProxyOverride, strings.Join(bypass, ";")); err != nil {
		return fmt.Errorf("sysproxy: set %s: %w", regProxyOverride, err)
	}
	if err := m.store.Notify(); err != nil {
		return fmt.Errorf("sysproxy: notify: %w", err)
	}
	return nil
}

// Restore restores original registry values from BackupPath and removes the backup file.
// If no backup file exists, it disables the proxy.
func (m *Manager) Restore() error {
	if m.backend != nil {
		return m.backend.Restore()
	}
	if m.BackupPath == "" {
		return m.Disable()
	}

	data, err := os.ReadFile(m.BackupPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return m.Disable()
		}
		return fmt.Errorf("sysproxy: read backup %s: %w", m.BackupPath, err)
	}

	var st backupState
	if err := json.Unmarshal(data, &st); err != nil {
		return fmt.Errorf("sysproxy: parse backup %s: %w", m.BackupPath, err)
	}

	if st.HadEnable {
		if err := m.store.SetDWORD(regProxyEnable, st.ProxyEnable); err != nil {
			return fmt.Errorf("sysproxy: restore %s: %w", regProxyEnable, err)
		}
	} else {
		if err := m.store.DeleteValue(regProxyEnable); err != nil {
			return fmt.Errorf("sysproxy: delete %s: %w", regProxyEnable, err)
		}
	}

	if st.HadServer {
		if err := m.store.SetString(regProxyServer, st.ProxyServer); err != nil {
			return fmt.Errorf("sysproxy: restore %s: %w", regProxyServer, err)
		}
	} else {
		if err := m.store.DeleteValue(regProxyServer); err != nil {
			return fmt.Errorf("sysproxy: delete %s: %w", regProxyServer, err)
		}
	}

	if st.HadOverride {
		if err := m.store.SetString(regProxyOverride, st.ProxyOverride); err != nil {
			return fmt.Errorf("sysproxy: restore %s: %w", regProxyOverride, err)
		}
	} else {
		if err := m.store.DeleteValue(regProxyOverride); err != nil {
			return fmt.Errorf("sysproxy: delete %s: %w", regProxyOverride, err)
		}
	}

	if err := m.store.Notify(); err != nil {
		return fmt.Errorf("sysproxy: notify: %w", err)
	}

	if err := os.Remove(m.BackupPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("sysproxy: remove backup %s: %w", m.BackupPath, err)
	}
	return nil
}

// Disable sets ProxyEnable=0 and notifies WinINET.
func (m *Manager) Disable() error {
	if m.backend != nil {
		return m.backend.Disable()
	}
	if err := m.store.SetDWORD(regProxyEnable, 0); err != nil {
		return fmt.Errorf("sysproxy: disable %s: %w", regProxyEnable, err)
	}
	if err := m.store.Notify(); err != nil {
		return fmt.Errorf("sysproxy: notify: %w", err)
	}
	return nil
}

// Status reads the current proxy settings from the registry.
func (m *Manager) Status() (Status, error) {
	if m.backend != nil {
		return m.backend.Status()
	}
	enableVal, hasEnable, err := m.store.GetDWORD(regProxyEnable)
	if err != nil {
		return Status{}, fmt.Errorf("sysproxy: read %s: %w", regProxyEnable, err)
	}
	serverVal, _, err := m.store.GetString(regProxyServer)
	if err != nil {
		return Status{}, fmt.Errorf("sysproxy: read %s: %w", regProxyServer, err)
	}
	overrideVal, _, err := m.store.GetString(regProxyOverride)
	if err != nil {
		return Status{}, fmt.Errorf("sysproxy: read %s: %w", regProxyOverride, err)
	}
	return Status{
		Enabled:  hasEnable && enableVal != 0,
		Server:   serverVal,
		Override: overrideVal,
		Backend:  "wininet",
	}, nil
}

func (m *Manager) ensureBackup() error {
	if m.BackupPath == "" {
		return nil
	}
	if _, err := os.Stat(m.BackupPath); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("sysproxy: stat backup %s: %w", m.BackupPath, err)
	}

	enableVal, hasEnable, err := m.store.GetDWORD(regProxyEnable)
	if err != nil {
		return fmt.Errorf("sysproxy: snapshot %s: %w", regProxyEnable, err)
	}
	serverVal, hasServer, err := m.store.GetString(regProxyServer)
	if err != nil {
		return fmt.Errorf("sysproxy: snapshot %s: %w", regProxyServer, err)
	}
	overrideVal, hasOverride, err := m.store.GetString(regProxyOverride)
	if err != nil {
		return fmt.Errorf("sysproxy: snapshot %s: %w", regProxyOverride, err)
	}

	st := backupState{
		HadEnable:     hasEnable,
		ProxyEnable:   enableVal,
		HadServer:     hasServer,
		ProxyServer:   serverVal,
		HadOverride:   hasOverride,
		ProxyOverride: overrideVal,
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("sysproxy: marshal backup: %w", err)
	}

	if dir := filepath.Dir(m.BackupPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("sysproxy: mkdir %s: %w", dir, err)
		}
	}
	if err := os.WriteFile(m.BackupPath, raw, 0o600); err != nil {
		return fmt.Errorf("sysproxy: write backup %s: %w", m.BackupPath, err)
	}
	return nil
}
