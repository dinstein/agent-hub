//go:build unix && !linux && !darwin && !freebsd && !netbsd && !openbsd && !dragonfly

package transport

import "errors"

// exitObservable: waitExit cannot work here, and the sweep tests that need
// it skip themselves; the unobservable path is tested on every platform by
// injection.
const exitObservable = false

// waitExit cannot observe an exit without reaping on this platform, so
// processGroup.sweep kills nothing and only retires the group id (see its
// failure direction).
func waitExit(int) error {
	return errors.New("waiting without reaping is not supported on this platform")
}
