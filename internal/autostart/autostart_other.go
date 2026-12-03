//go:build !windows && !linux

package autostart

func newOSBackend() Backend {
	return nil
}
