//go:build unix && !linux && !darwin && !freebsd && !netbsd && !openbsd && !dragonfly

package transport

import "errors"

// waitExit cannot observe an exit without reaping on this platform, so
// processGroup.sweep does nothing (see its failure direction).
func waitExit(int) error {
	return errors.New("waiting without reaping is not supported on this platform")
}
