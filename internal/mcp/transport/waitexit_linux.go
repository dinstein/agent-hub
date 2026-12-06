//go:build linux

package transport

import (
	"syscall"
	"unsafe"
)

// exitObservable: waitExit works here.
const exitObservable = true

const (
	idPPID   = 1          // P_PID
	wExited  = 0x00000004 // WEXITED
	wNoWait  = 0x01000000 // WNOWAIT
	sigInfoN = 128        // sizeof(siginfo_t)
)

// waitExit blocks until the child pid has exited, leaving it unreaped:
// waitid(P_PID, pid, WEXITED|WNOWAIT). The child stays a zombie, so its pid
// — and the process-group id it equals — cannot be reused until cmd.Wait
// reaps it. Package syscall has no waitid wrapper, hence the raw call.
func waitExit(pid int) error {
	var info [sigInfoN]byte
	for {
		_, _, e := syscall.Syscall6(syscall.SYS_WAITID, idPPID, uintptr(pid),
			uintptr(unsafe.Pointer(&info)), wExited|wNoWait, 0, 0)
		switch e {
		case 0:
			return nil
		case syscall.EINTR:
			continue
		default:
			return e
		}
	}
}
