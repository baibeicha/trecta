//go:build windows

package autostart

import (
	"errors"

	"golang.org/x/sys/windows/registry"
)

const winRunRegPath = `Software\Microsoft\Windows\CurrentVersion\Run`

type winRegistryRunStore struct{}

func newOSBackend() Backend {
	return newWindowsBackendWithStore(&winRegistryRunStore{})
}

func (w *winRegistryRunStore) open(access uint32) (registry.Key, error) {
	return registry.OpenKey(registry.CURRENT_USER, winRunRegPath, access)
}

func (w *winRegistryRunStore) Get(name string) (string, bool, error) {
	k, err := w.open(registry.QUERY_VALUE)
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

func (w *winRegistryRunStore) Set(name, val string) error {
	k, err := w.open(registry.SET_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			created, _, cerr := registry.CreateKey(registry.CURRENT_USER, winRunRegPath, registry.SET_VALUE)
			if cerr != nil {
				return cerr
			}
			k = created
		} else {
			return err
		}
	}
	defer k.Close()
	return k.SetStringValue(name, val)
}

func (w *winRegistryRunStore) Delete(name string) error {
	k, err := w.open(registry.SET_VALUE)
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
