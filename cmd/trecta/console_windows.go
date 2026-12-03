//go:build windows

package main

import "syscall"

var (
	kernel32DLL     = syscall.NewLazyDLL("kernel32.dll")
	procFreeConsole = kernel32DLL.NewProc("FreeConsole")
)

func detachWindowsConsole() {
	_, _, _ = procFreeConsole.Call()
}
