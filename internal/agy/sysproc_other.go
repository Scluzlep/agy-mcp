//go:build !windows

package agy

import "os/exec"

func hideWindow(_ *exec.Cmd) {}
