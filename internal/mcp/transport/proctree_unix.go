//go:build unix

package transport

import (
	"os"
	"os/exec"
	"sync"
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
// shutdown runs the Close path that depends on it.
func setOwnProcessTree(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// processGroup is the child's process group; its id is the child's pid.
//
// The rule every signal here obeys: -pid is only signalled while the leader
// is unreaped. An unreaped pid cannot be reused, so neither can the group id
// it equals, and -pid can only name this group. The reap is cmd.Wait in
// launch's reaper, which runs sweep first; sweep sets gone under mu before
// it returns, on every path, and signal checks gone under the same mu. So a
// group signal either went out before the reap could start, or is not sent:
// after sweep only the direct child is signalled, through os.Process, which
// tracks its own reap and refuses to signal a reaped pid.
type processGroup struct {
	p *os.Process
	// waitExit is the package's waitExit; a field so tests can drive the
	// path where the exit cannot be observed on a platform where it can.
	waitExit func(pid int) error
	mu       sync.Mutex
	gone     bool // set by sweep, before the leader is reaped
}

func attachProcessTree(p *os.Process) (procTree, error) {
	return &processGroup{p: p, waitExit: waitExit}, nil
}

func (g *processGroup) terminate() error { return g.signal(syscall.SIGTERM) }
func (g *processGroup) kill() error      { return g.signal(syscall.SIGKILL) }
func (*processGroup) release()           {}

// sweep runs after stdout EOF and before the reap. It waits for the leader
// to exit WITHOUT reaping it (waitExit), then SIGKILLs whatever is left of
// the group and marks the tree gone.
//
// This is the path where the leader exits on its own — on stdin EOF from
// Close, or by itself — while a descendant that let go of stdout and stderr
// keeps running. Nothing holds the read loop open, so no escalation ever
// runs, and without the sweep that descendant outlives the server. SIGKILL
// rather than SIGTERM: the leader is gone, every member has closed the
// pipes, and a member still running is a leftover with nobody left to stop
// it — the rule a container runtime applies when PID 1 exits. A polite
// signal would need a grace period, and no member but the zombie leader can
// be probed for, so every exit would pay the whole grace.
//
// Failure direction: when the exit cannot be observed without reaping
// (waitExit unsupported on this platform, or failing), nothing is swept —
// sweep cannot tell when the leader has exited, so it cannot tell when -pid
// stops being safe — and the tree is marked gone all the same, because the
// reap follows. From then on the kill path reaches the direct child alone:
// a live leader can still be killed, and a descendant of a voluntarily
// exited one survives. Refusing the group is the safe side of the trade;
// signalling a group id that may have been reused is not.
func (g *processGroup) sweep() {
	err := g.waitExit(g.p.Pid)
	g.mu.Lock()
	defer g.mu.Unlock()
	if err == nil {
		_ = syscall.Kill(-g.p.Pid, syscall.SIGKILL)
	}
	g.gone = true
}

// signal sends sig to the whole group, falling back to the leader alone.
// After sweep it signals the leader alone.
//
// Failure direction: when the group signal fails (EPERM for every member,
// or ESRCH), or may no longer be sent, the leader is still signalled
// directly: the kill never reaches less than the direct child. os.Process
// knows whether it has been reaped, so the fallback cannot misfire.
func (g *processGroup) signal(sig syscall.Signal) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.gone {
		if err := syscall.Kill(-g.p.Pid, sig); err == nil {
			return nil
		}
	}
	return g.p.Signal(sig)
}
