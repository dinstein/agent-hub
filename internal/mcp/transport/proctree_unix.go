//go:build unix

package transport

import (
	"os"
	"os/exec"
	"syscall"
)

// setOwnProcessTree starts the child as the leader of a new process group,
// which every descendant joins unless it moves itself out (setsid/setpgid).
//
// A group, not a session: the gateway already setsids itself away from the
// AI client's terminal (docs/flows.md), so there is no terminal left to
// detach from, and a group is all the kill needs to address.
//
// The cost is the other direction: the child no longer shares its parent's
// group, so a signal sent to the PARENT's group — `agenthub daemon stop
// --force` SIGKILLs the daemon's — no longer reaches it. Such a child loses
// its stdin when the parent dies, which ends any server that honours EOF;
// one that does not outlives a forced stop. That trade is deliberate: a
// forced stop is rare and operator-driven, while every reconnect and
// shutdown runs the Close path this fixes.
func setOwnProcessTree(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// processGroup is the child's process group; its id is the child's pid.
type processGroup struct{ p *os.Process }

func attachProcessTree(p *os.Process) (procTree, error) { return processGroup{p}, nil }

func (g processGroup) terminate() error { return g.signal(syscall.SIGTERM) }
func (g processGroup) kill() error      { return g.signal(syscall.SIGKILL) }
func (processGroup) release()           {}

// signal sends sig to the whole group, falling back to the leader alone.
//
// Why -pid cannot hit a stranger: these signals are only sent before the
// leader is reaped (reaping waits for stdout EOF, and escalate runs only
// while that has not happened), and an unreaped pid cannot be reused, nor
// can a pid that still names a live group. The narrow exception is a leader
// reaped at stdout EOF while the kill path is already running (the reap then
// waits up to waitDelay on stderr) whose group has emptied — then -pid names
// nothing unless the pid space wrapped in between, and the error falls
// through to the leader-only signal.
//
// Failure direction: when the group signal fails (EPERM for every member,
// or ESRCH), the leader is still signalled directly: the kill never
// reaches less than the direct child.
func (g processGroup) signal(sig syscall.Signal) error {
	if err := syscall.Kill(-g.p.Pid, sig); err == nil {
		return nil
	}
	return g.p.Signal(sig)
}
