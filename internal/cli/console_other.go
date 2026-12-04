//go:build !windows

package cli

import (
	"os/signal"
	"syscall"
)

func detachWindowsConsole() {
	ignoreHangupSignal()
}

func ignoreHangupSignal() {
	signal.Ignore(syscall.SIGHUP)
}
