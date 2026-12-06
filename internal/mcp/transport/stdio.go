package transport

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"time"

	"github.com/dinstein/agent-hub/internal/mcp"
)

// stderrTailSize is how much child stderr is retained for error reports
// (stdio stderr tail 4 KiB).
const stderrTailSize = 4 << 10

// stderrDrainGrace bounds how long Stderr waits for a dead child's stderr
// copier to finish. It is a diagnostic path: a tail that arrives late is
// worth a moment, a caller blocked forever is not.
const stderrDrainGrace = 2 * time.Second

// killGrace is how long Close waits after closing stdin before escalating
// to signals.
const killGrace = 3 * time.Second

// termGrace is how long the process tree gets between SIGTERM and SIGKILL,
// for a server that ignores stdin EOF but cleans up on a polite signal.
// Platforms without a polite signal to send skip straight to the kill.
const termGrace = 2 * time.Second

// reapGrace is how long Close waits for stdout EOF after the kill before
// closing the read end itself. A killed tree reaches EOF at once; still
// waiting after this means a descendant escaped the kill and holds stdout.
const reapGrace = 1 * time.Second

// waitDelay bounds how long cmd.Wait waits, once the process has exited,
// for exec's stderr copier — which a descendant holding stderr keeps open
// indefinitely. Past it exec closes the pipe and Wait returns.
const waitDelay = stderrDrainGrace

// closeBound is the longest Close can block for a host stdio child: every
// wait in the shutdown sequence below has a deadline, and after the last one
// only the reap of an already-killed process is left. The docker spawner
// adds its container removal after the reap; dockerCloseBound is its bound.
const closeBound = killGrace + termGrace + reapGrace + waitDelay

// StdioConfig describes the child process for a stdio transport. This
// package spawns exactly what it is given: spawn-guard policy, AGENTHUB_*
// env stripping, and secret resolution are the caller's job. Process-group
// management is split: the gateway setsids ITSELF, while each host child is
// put in a process tree of its own here (see launch), because only this
// package knows when that tree has to die.
type StdioConfig struct {
	Command string
	Args    []string
	// Env is the complete child environment (exec.Cmd semantics: nil
	// inherits the parent environment, empty slice means empty env).
	//
	// Its PATH also decides where Command is looked up, which exec.Cmd does
	// NOT do on its own — see LookPath. A caller that hands the child
	// a PATH gets that PATH used for the lookup too, instead of silently
	// resolving against this process's.
	Env []string
	Cwd string

	// Logger receives transport diagnostics. Nil discards them.
	Logger *slog.Logger

	// Docker selects the container runtime (docs/subsystems/protocol.md). nil — the
	// default, and what every registry entry without a `runtime` field
	// produces — spawns Command/Args directly on the host. Non-nil turns
	// Command/Args into the command executed INSIDE the container while
	// the process actually spawned on this host is `docker run`; Env then
	// belongs to the docker CLI itself (it needs PATH/HOME/DOCKER_HOST and
	// the credential helpers) and the container's own environment comes
	// from DockerConfig.Env.
	Docker *DockerConfig

	// Screen, when non-nil, vets the FINAL host command line — after any
	// docker rewrite — and refuses the spawn when it returns an error.
	// The signature is deliberately spawnguard.(*Guard).Check's: this
	// package owns no spawn policy (it is standard-library only and must
	// not import internal/guard), so the single guard implementation is
	// injected here instead of being re-implemented. nil means "the caller
	// screened already"; it is not a policy decision taken here.
	Screen func(command string, args, env []string) error
}

// SpawnStdio starts the child process and returns a Transport speaking
// newline-delimited JSON-RPC over its stdin/stdout. Spawn failures return
// *Error with ClassUnavailable (they count toward the circuit breaker).
//
// When cfg.Docker is set the child is `docker run -i --rm ...` instead;
// see SpawnDocker for the isolation defaults.
//
// Lifecycle: when the child exits or closes stdout, every pending call
// fails with ClassUnavailable. Close closes stdin, waits killGrace for a
// voluntary exit, then signals the child's whole process tree (SIGTERM,
// termGrace, SIGKILL); the process is always reaped and Close returns
// within closeBound (dockerCloseBound for a docker child). Whatever is left
// of the tree once the child exits is killed before it is reaped, so a
// descendant that let go of stdout does not outlive the server either.
func SpawnStdio(cfg StdioConfig) (Transport, error) {
	if cfg.Docker != nil {
		return SpawnDocker(cfg)
	}
	if cfg.Command == "" {
		return nil, &Error{Class: ClassFatal, Err: fmt.Errorf("stdio transport: empty command")}
	}
	if err := screen(cfg.Screen, cfg.Command, cfg.Args, cfg.Env); err != nil {
		return nil, err
	}
	// Resolved AFTER the screen, and it makes no difference to the screen:
	// spawnguard matches on the command's basename, so it reaches the same
	// verdict for "npx" and for /opt/homebrew/bin/npx. Screening the name the
	// configuration actually wrote is the more legible of two equal options.
	command, err := LookPath(cfg.Command, cfg.Env)
	if err != nil {
		return nil, &Error{Class: ClassUnavailable, Err: fmt.Errorf("spawn %q: %w", cfg.Command, err)}
	}
	cmd := exec.Command(command, cfg.Args...)
	cmd.Dir = cfg.Cwd
	cmd.Env = cfg.Env
	return launch(cmd, cfg.Command, cfg.Logger, nil, nil, true)
}

// screen runs the injected spawn-guard predicate. A rejection is ClassFatal:
// it is a verdict on the configuration, not a transient failure, so it must
// never feed the circuit breaker and must never be retried.
//
// The command is named in the wrapped error because of WHEN this fires. The
// screen sits on the spawn path, so its verdict arrives when a server is
// connected — possibly long after the configuration that caused it was
// written, and to someone reading a failing server rather than a rejected
// `server add`. The guard's own message already names itself and the
// offending token; this adds the one thing it cannot know, which is what was
// being started.
func screen(fn func(string, []string, []string) error, command string, args, env []string) error {
	if fn == nil {
		return nil
	}
	if err := fn(command, args, env); err != nil {
		return &Error{Class: ClassFatal, Err: fmt.Errorf("refusing to spawn %q: %w", command, err)}
	}
	return nil
}

// launch starts cmd with its pipes wired to a conn.
//
//   - diagnose, when non-nil, decorates the stderr tail with a
//     human-readable classification of a known failure mode (docker uses it
//     so that "image not found" never reaches the operator as a bare
//     deadline-exceeded),
//   - cleanup, when non-nil, runs once the process has been reaped — on the
//     voluntary-exit path, the kill path, and on a failed Start,
//   - ownTree puts the child in a process tree of its own (a process group
//     on unix, a Job Object on Windows) that the kill path signals whole.
//     npx starts node, uvx starts python, `sh -c` starts anything: those
//     descendants inherit stdout, so a kill that reaches only the direct
//     child leaves them running and the read loop waiting for an EOF that
//     never comes. The docker spawner passes false: the workload there is
//     the container, which cleanup removes, so the CLI is killed alone.
//
// Invariant (os/exec pipe contract): cmd.Wait must not run before every
// stdout read has finished, so reaping is keyed off the read loop ending.
// The read loop ends at stdout EOF, which needs every holder of the pipe to
// be gone — the direct child AND any descendant. The kill path therefore
// signals the whole tree, and as a last resort closes the read end itself
// (see escalate), so the read loop always ends once Close gets that far.
func launch(cmd *exec.Cmd, what string, logger *slog.Logger, diagnose func(string) string, cleanup func(), ownTree bool) (Transport, error) {
	ring := newTailBuffer(stderrTailSize)
	cmd.Stderr = ring
	cmd.WaitDelay = waitDelay
	if ownTree {
		setOwnProcessTree(cmd)
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		if cleanup != nil {
			cleanup()
		}
		return nil, &Error{Class: ClassUnavailable, Err: fmt.Errorf("stdin pipe: %w", err)}
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		if cleanup != nil {
			cleanup()
		}
		return nil, &Error{Class: ClassUnavailable, Err: fmt.Errorf("stdout pipe: %w", err)}
	}
	if err := cmd.Start(); err != nil {
		if cleanup != nil {
			cleanup()
		}
		return nil, &Error{Class: ClassUnavailable, Err: fmt.Errorf("spawn %q: %w", what, err)}
	}

	c := newConn(stdin, stdout, mcp.MaxFrameSize)
	if logger != nil {
		c.log = logger
	}
	var tree procTree = directChild{cmd.Process}
	if ownTree {
		// Failure direction: a tree that cannot be attached degrades to
		// killing the direct child alone rather than refusing a server that
		// has already started. The read-end close in escalate still bounds
		// Close.
		t, err := attachProcessTree(cmd.Process)
		if err != nil {
			c.log.Warn("stdio: child process tree not attached; only the direct child will be killed",
				"command", what, "error", err)
		} else {
			tree = t
		}
	}
	procDone := make(chan struct{})

	// exec copies the child's stderr into the ring on its own goroutine and
	// only cmd.Wait guarantees that copy finished. Reading the ring before
	// then can yield an empty tail exactly when it matters most — the child
	// died and its last words are the diagnosis. So once the transport is
	// known dead, wait for the reaping before reporting. While the child is
	// alive there is nothing to wait for: the tail is a live snapshot by
	// definition.
	//
	// The trigger is failedErr, not readDone, and the difference is the whole
	// bug this replaced. A child that dies instantly — `docker run` on a
	// missing image, exit 125 — breaks the PIPE first, so the very next
	// WriteFrame fails and Call returns while the read loop has not yet
	// reached EOF. readDone was still open at that instant, the wait was
	// skipped, and the caller got an empty diagnosis precisely in the case
	// the diagnosis existed. failedErr is set by both paths that kill the
	// transport — the read loop ending AND a failed write — so it covers
	// that gap.
	//
	// A live child never pays this wait: a handshake that fails on a protocol
	// error returns ClassFatal without calling fail(), so failedErr stays nil
	// and the ring is read straight through.
	tail := func() string {
		if c.failedErr() != nil {
			deadline := time.NewTimer(stderrDrainGrace)
			defer deadline.Stop()
			// The read loop closing is what releases exec's stderr copier to
			// finish; the reap is what guarantees it did.
			select {
			case <-c.readDone:
				select {
				case <-procDone:
				case <-deadline.C:
				}
			case <-deadline.C:
			}
		}
		return ring.String()
	}
	c.stderrFn = tail
	if diagnose != nil {
		c.stderrFn = func() string { return diagnose(tail()) }
	}

	go func() {
		<-c.readDone
		tree.sweep() // before the reap: see processGroup
		_ = cmd.Wait()
		close(procDone)
	}()

	c.shutdown = func() {
		select {
		case <-procDone:
		case <-time.After(killGrace):
			escalate(tree, stdout, procDone)
		}
		tree.release()
		if cleanup != nil {
			cleanup()
		}
	}

	c.start()
	return c, nil
}

// escalate ends a child that did not exit within killGrace of its stdin
// closing, and returns once it is reaped. Every wait has a deadline, which
// is what gives Close its bound:
//
//  1. SIGTERM to the tree, then termGrace — skipped where the tree has no
//     polite signal (Windows, docker's CLI);
//  2. SIGKILL to the tree, then reapGrace for stdout EOF;
//  3. still no EOF means a descendant escaped the tree (it setsid'd, or was
//     started before a Job Object could be attached) and holds stdout. The
//     read end is closed here, which ends the read loop with an error
//     nobody reads: the transport is already closed. The reap that follows
//     waits only for the killed child and, at most, waitDelay for stderr.
//
// The escaped descendant itself is not chased: nothing here can name it.
func escalate(tree procTree, stdout io.Closer, procDone <-chan struct{}) {
	if tree.terminate() == nil {
		select {
		case <-procDone:
			return
		case <-time.After(termGrace):
		}
	}
	_ = tree.kill()
	select {
	case <-procDone:
	case <-time.After(reapGrace):
		_ = stdout.Close()
		<-procDone
	}
}

// procTree is the set of processes a stdio child's kill must reach.
type procTree interface {
	// terminate asks the tree to exit (SIGTERM). errNoPoliteStop means the
	// platform has no such request and the caller goes straight to kill.
	terminate() error
	// kill ends the tree unconditionally.
	kill() error
	// sweep runs between stdout EOF and the reap: it ends whatever is
	// left of the tree once the direct child has exited. It must not reap.
	sweep()
	// release frees what the tree holds once the child has been reaped.
	release()
}

// errNoPoliteStop reports that a procTree has no polite signal to send.
var errNoPoliteStop = errors.New("no polite stop on this tree")

// directChild is the tree of one: the docker CLI, and the fallback when a
// real tree could not be attached.
type directChild struct{ p *os.Process }

func (directChild) terminate() error { return errNoPoliteStop }
func (d directChild) kill() error    { return d.p.Kill() }
func (directChild) sweep()           {}
func (directChild) release()         {}
