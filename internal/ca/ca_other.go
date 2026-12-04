//go:build !windows

package ca

import "os/exec"

func setHiddenCmdAttr(*exec.Cmd) {}
