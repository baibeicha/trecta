//go:build windows

package sysproxy

import (
	"errors"
	"syscall"

	"golang.org/x/sys/windows/registry"
)

const (
	internetSettingsPath          = `Software\Microsoft\Windows\CurrentVersion\Internet Settings`
	internetOptionRefresh         = 37
	internetOptionSettingsChanged = 39
)

var (
	wininetDLL             = syscall.NewLazyDLL("wininet.dll")
	procInternetSetOptionW = wininetDLL.NewProc("InternetSetOptionW")
)

type windowsRegistryStore struct{}

func newOSRegistryStore() registryStore {
	return &windowsRegistryStore{}
}

func newOSProxyBackend(string) osProxyBackend {
	return nil
}

func (w *windowsRegistryStore) openKey(access uint32) (registry.Key, error) {
	return registry.OpenKey(registry.CURRENT_USER, internetSettingsPath, access)
}

func (w *windowsRegistryStore) GetDWORD(name string) (uint32, bool, error) {
	k, err := w.openKey(registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return 0, false, nil
		}
		return 0, false, err
	}
	defer k.Close()

	val, _, err := k.GetIntegerValue(name)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return 0, false, nil
		}
		return 0, false, err
	}
	return uint32(val), true, nil
}

func (w *windowsRegistryStore) SetDWORD(name string, val uint32) error {
	k, err := w.openKey(registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	return k.SetDWordValue(name, val)
}

func (w *windowsRegistryStore) GetString(name string) (string, bool, error) {
	k, err := w.openKey(registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	defer k.Close()

	val, _, err := k.GetStringValue(name)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	return val, true, nil
}

func (w *windowsRegistryStore) SetString(name string, val string) error {
	k, err := w.openKey(registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	return k.SetStringValue(name, val)
}

func (w *windowsRegistryStore) DeleteValue(name string) error {
	k, err := w.openKey(registry.SET_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		return err
	}
	defer k.Close()

	err = k.DeleteValue(name)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	return err
}

func (w *windowsRegistryStore) Notify() error {
	r1, _, err := procInternetSetOptionW.Call(0, uintptr(internetOptionSettingsChanged), 0, 0)
	if r1 == 0 {
		return err
	}
	r2, _, err := procInternetSetOptionW.Call(0, uintptr(internetOptionRefresh), 0, 0)
	if r2 == 0 {
		return err
	}
	return nil
}
