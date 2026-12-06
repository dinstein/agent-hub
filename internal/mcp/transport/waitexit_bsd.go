//go:build darwin || freebsd || netbsd || openbsd || dragonfly

package transport

import (
	"errors"
	"syscall"
)

// exitObservable: waitExit works here.
const exitObservable = true

// waitExit blocks until the child pid has exited, leaving it unreaped. A
// kqueue EVFILT_PROC/NOTE_EXIT event observes the exit without consuming
// it, so the child stays a zombie and its pid — and the process-group id it
// equals — cannot be reused until cmd.Wait reaps it. (waitid with WNOWAIT
// would do, but package syscall does not bind it on these platforms.)
//
// ESRCH at registration means the process has already exited: it is our
// unreaped child, so it cannot be anything else.
func waitExit(pid int) error {
	kq, err := syscall.Kqueue()
	if err != nil {
		return err
	}
	defer func() { _ = syscall.Close(kq) }()
	var change syscall.Kevent_t
	syscall.SetKevent(&change, pid, syscall.EVFILT_PROC, syscall.EV_ADD|syscall.EV_ONESHOT)
	change.Fflags = syscall.NOTE_EXIT
	events := make([]syscall.Kevent_t, 1)
	for {
		n, err := syscall.Kevent(kq, []syscall.Kevent_t{change}, events, nil)
		switch {
		case errors.Is(err, syscall.EINTR):
			continue
		case errors.Is(err, syscall.ESRCH):
			return nil
		case err != nil:
			return err
		case n == 1 && events[0].Flags&syscall.EV_ERROR != 0:
			if errno := syscall.Errno(events[0].Data); errno != syscall.ESRCH && errno != 0 {
				return errno
			}
		}
		return nil
	}
}
