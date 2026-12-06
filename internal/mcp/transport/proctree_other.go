//go:build !unix && !windows

package transport

import (
	"errors"
	"os"
	"os/exec"
)

// setOwnProcessTree has no mechanism to use on this platform.
func setOwnProcessTree(*exec.Cmd) {}

// attachProcessTree always fails here, so launch kills the direct child
// alone (its documented fallback).
func attachProcessTree(*os.Process) (procTree, error) {
	return nil, errors.New("process trees are not supported on this platform")
}
