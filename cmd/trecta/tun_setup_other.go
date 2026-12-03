//go:build !linux

package main

import (
	"fmt"
	"runtime"

	"github.com/baibeicha/trectacore/tun"
)

func printLinuxTUNCheck(d tun.Diagnostic) {
	fmt.Printf("TUN backend check (%s): ready=%v\n", runtime.GOOS, d.Ready)
}

func installLinuxTUN(linuxTUNInstallConfig) error {
	return fmt.Errorf("linux tun setup is only supported on Linux (current OS: %s)", runtime.GOOS)
}

func uninstallLinuxTUN() error {
	return fmt.Errorf("linux tun uninstall is only supported on Linux (current OS: %s)", runtime.GOOS)
}
