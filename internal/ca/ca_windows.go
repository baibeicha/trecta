//go:build windows

package ca

import (
	"os/exec"
	"syscall"
)

func setHiddenCmdAttr(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000,
	}
}
