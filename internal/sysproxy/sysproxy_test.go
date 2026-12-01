package sysproxy

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
)

type mockRegistryStore struct {
	mu      sync.Mutex
	dwords  map[string]uint32
	strings map[string]string
	notifies int
}

func newMockRegistryStore() *mockRegistryStore {
	return &mockRegistryStore{
		dwords:  make(map[string]uint32),
		strings: make(map[string]string),
	}
}

func (m *mockRegistryStore) GetDWORD(name string) (uint32, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.dwords[name]
	return v, ok, nil
}

func (m *mockRegistryStore) SetDWORD(name string, val uint32) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.dwords[name] = val
	return nil
}

func (m *mockRegistryStore) GetString(name string) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.strings[name]
	return v, ok, nil
}

func (m *mockRegistryStore) SetString(name string, val string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.strings[name] = val
	return nil
}

func (m *mockRegistryStore) DeleteValue(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.dwords, name)
	delete(m.strings, name)
	return nil
}

func (m *mockRegistryStore) Notify() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.notifies++
	return nil
}

func (m *mockRegistryStore) notifyCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.notifies
}

func TestManagerEnableRestoreExistingValues(t *testing.T) {
	store := newMockRegistryStore()
	_ = store.SetDWORD(regProxyEnable, 0)
	_ = store.SetString(regProxyServer, "old-proxy:8080")
	_ = store.SetString(regProxyOverride, "localhost")

	backupPath := filepath.Join(t.TempDir(), "state", "sysproxy.json")
	mgr := newManagerWithStore(backupPath, store)

	if err := mgr.Enable("127.0.0.1:8888", []string{"<local>", "*.corp"}); err != nil {
		t.Fatalf("Enable failed: %v", err)
	}

	st, err := mgr.Status()
	if err != nil {
		t.Fatalf("Status failed: %v", err)
	}
	if !st.Enabled || st.Server != "127.0.0.1:8888" || st.Override != "<local>;*.corp" {
		t.Fatalf("unexpected status after Enable: %+v", st)
	}
	if store.notifyCount() != 1 {
		t.Fatalf("expected 1 notify, got %d", store.notifyCount())
	}

	// Second Enable must not overwrite original backup.
	if err := mgr.Enable("127.0.0.1:9999", []string{"127.0.0.1"}); err != nil {
		t.Fatalf("second Enable failed: %v", err)
	}

	// Restore using a fresh Manager instance to verify backup persistence on disk.
	mgr2 := newManagerWithStore(backupPath, store)
	if err := mgr2.Restore(); err != nil {
		t.Fatalf("Restore failed: %v", err)
	}

	st, err = mgr2.Status()
	if err != nil {
		t.Fatalf("Status after Restore failed: %v", err)
	}
	if st.Enabled || st.Server != "old-proxy:8080" || st.Override != "localhost" {
		t.Fatalf("unexpected status after Restore: %+v", st)
	}

	if _, err := os.Stat(backupPath); !os.IsNotExist(err) {
		t.Fatalf("expected backup file %s to be removed, stat err=%v", backupPath, err)
	}
}

func TestManagerEnableRestoreMissingValues(t *testing.T) {
	store := newMockRegistryStore()
	backupPath := filepath.Join(t.TempDir(), "sysproxy.json")
	mgr := newManagerWithStore(backupPath, store)

	if err := mgr.Enable("127.0.0.1:8888", nil); err != nil {
		t.Fatalf("Enable failed: %v", err)
	}
	if err := mgr.Restore(); err != nil {
		t.Fatalf("Restore failed: %v", err)
	}

	if _, ok, _ := store.GetDWORD(regProxyEnable); ok {
		t.Fatalf("expected %s to be deleted on restore", regProxyEnable)
	}
	if _, ok, _ := store.GetString(regProxyServer); ok {
		t.Fatalf("expected %s to be deleted on restore", regProxyServer)
	}
	if _, ok, _ := store.GetString(regProxyOverride); ok {
		t.Fatalf("expected %s to be deleted on restore", regProxyOverride)
	}
}

func TestManagerDisableAndRestoreWithoutBackup(t *testing.T) {
	store := newMockRegistryStore()
	_ = store.SetDWORD(regProxyEnable, 1)
	_ = store.SetString(regProxyServer, "127.0.0.1:8888")

	backupPath := filepath.Join(t.TempDir(), "missing.json")
	mgr := newManagerWithStore(backupPath, store)

	if err := mgr.Disable(); err != nil {
		t.Fatalf("Disable failed: %v", err)
	}
	st, err := mgr.Status()
	if err != nil {
		t.Fatalf("Status failed: %v", err)
	}
	if st.Enabled || st.Server != "127.0.0.1:8888" {
		t.Fatalf("unexpected status after Disable: %+v", st)
	}

	_ = store.SetDWORD(regProxyEnable, 1)
	if err := mgr.Restore(); err != nil {
		t.Fatalf("Restore without backup failed: %v", err)
	}
	st, err = mgr.Status()
	if err != nil {
		t.Fatalf("Status after Restore failed: %v", err)
	}
	if st.Enabled {
		t.Fatalf("expected Enabled=false when Restore called without backup")
	}
}
