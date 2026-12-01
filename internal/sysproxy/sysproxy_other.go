//go:build !windows

package sysproxy

type unsupportedRegistryStore struct{}

func newOSRegistryStore() registryStore {
	return &unsupportedRegistryStore{}
}

func (u *unsupportedRegistryStore) GetDWORD(string) (uint32, bool, error) {
	return 0, false, ErrUnsupported
}

func (u *unsupportedRegistryStore) SetDWORD(string, uint32) error {
	return ErrUnsupported
}

func (u *unsupportedRegistryStore) GetString(string) (string, bool, error) {
	return "", false, ErrUnsupported
}

func (u *unsupportedRegistryStore) SetString(string, string) error {
	return ErrUnsupported
}

func (u *unsupportedRegistryStore) DeleteValue(string) error {
	return ErrUnsupported
}

func (u *unsupportedRegistryStore) Notify() error {
	return ErrUnsupported
}
