//go:build windows

package cli

import (
	"errors"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

const winStillActive uint32 = 259

func startDetachedCommand(buildCmd func() *exec.Cmd) (*exec.Cmd, error) {
	cmd := buildCmd()
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_BREAKAWAY_FROM_JOB,
		HideWindow:    true,
	}
	err := cmd.Start()
	if err == nil {
		return cmd, nil
	}
	// Restricted Job Objects disallow CREATE_BREAKAWAY_FROM_JOB with ERROR_ACCESS_DENIED;
	// retry without breakaway so normal Windows Terminal / PowerShell launches still detach cleanly.
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		retryCmd := buildCmd()
		retryCmd.SysProcAttr = &syscall.SysProcAttr{
			CreationFlags: windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP,
			HideWindow:    true,
		}
		if retryErr := retryCmd.Start(); retryErr == nil {
			return retryCmd, nil
		} else {
			return nil, retryErr
		}
	}
	return nil, err
}

func isProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer func() { _ = windows.CloseHandle(h) }()

	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	return code == winStillActive
}

func signalProcessTerminate(pid int) error {
	if pid <= 0 {
		return errors.New("invalid pid")
	}
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return err
	}
	defer func() { _ = windows.CloseHandle(h) }()
	return windows.TerminateProcess(h, 1)
}
