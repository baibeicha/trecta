//go:build windows

package cli

import (
	"os"
	"syscall"

	"golang.org/x/sys/windows"
)

var (
	kernel32DLL     = syscall.NewLazyDLL("kernel32.dll")
	procFreeConsole = kernel32DLL.NewProc("FreeConsole")
)

func detachWindowsConsole() {
	_, _, _ = procFreeConsole.Call()
	// Replace inherited console handles with NUL when not already redirected by -d.
	if os.Getenv("TRECTA_DAEMON_CHILD") == "" {
		if f, err := os.OpenFile(os.DevNull, os.O_RDWR, 0); err == nil {
			h := windows.Handle(f.Fd())
			_ = windows.SetStdHandle(windows.STD_INPUT_HANDLE, h)
			_ = windows.SetStdHandle(windows.STD_OUTPUT_HANDLE, h)
			_ = windows.SetStdHandle(windows.STD_ERROR_HANDLE, h)
			os.Stdin = f
			os.Stdout = f
			os.Stderr = f
		}
	}
}

func ignoreHangupSignal() {}
