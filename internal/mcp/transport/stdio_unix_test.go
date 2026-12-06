//go:build unix

package transport

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dinstein/agent-hub/internal/mcp"
)

// A stdio server is rarely the process agenthub spawned: npx starts node, uvx
// starts python, `sh -c` starts whatever it is given. Every such descendant
// inherits the stdout pipe, so a kill that reaches only the direct child
// leaves the read loop waiting for an EOF that never comes — Close blocks
// forever and the descendant is orphaned. Both shapes below hang Close
// unless the kill reaches the whole process group:
//
//   - the server ignores stdin EOF (and SIGTERM), so the kill path runs while
//     the direct child is alive;
//   - the server exits on stdin EOF as it should, but a background child it
//     started keeps stdout open, so the "voluntary exit" never reaches EOF.
//
// Either way Close must return within its bound and the background sleep
// must be dead afterwards.
func TestSpawnStdioCloseKillsDescendantsHoldingStdout(t *testing.T) {
	const reply = `printf '%s\n' '{"jsonrpc":"2.0","id":1,"result":{}}'`
	cases := []struct {
		name   string
		script string
	}{
		{
			name: "server ignores stdin EOF and SIGTERM",
			// trap '' is inherited across fork and exec: the background sleep
			// and the exec'd server both ignore SIGTERM, so only the SIGKILL
			// escalation can end them.
			script: `trap '' TERM; sleep 600 & echo $! >"$PIDFILE"; read line; ` + reply + `; exec sleep 600`,
		},
		{
			name:   "server exits on stdin EOF, background child keeps stdout",
			script: `sleep 600 & echo $! >"$PIDFILE"; read line; ` + reply + `; read line2`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pidFile := filepath.Join(t.TempDir(), "sleep.pid")
			tr, err := SpawnStdio(StdioConfig{
				Command: "/bin/sh",
				Args:    []string{"-c", tc.script},
				Env:     append(os.Environ(), "PIDFILE="+pidFile),
			})
			if err != nil {
				t.Fatal(err)
			}
			// The ping proves the script is past writing the pid file.
			if _, err := tr.Call(testCtx(t), mcp.MethodPing, nil); err != nil {
				t.Fatalf("ping: %v (stderr %q)", err, tr.Stderr())
			}
			raw, err := os.ReadFile(pidFile)
			if err != nil {
				t.Fatal(err)
			}
			pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
			if err != nil || pid <= 0 {
				t.Fatalf("pid file %q: %v", raw, err)
			}
			// A failing run must not leave the sleep behind for the next one.
			t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })

			closed := make(chan struct{})
			go func() {
				_ = tr.Close()
				close(closed)
			}()
			select {
			case <-closed:
			case <-time.After(closeBound + 5*time.Second):
				t.Fatalf("Close still blocked after %v: a descendant holding stdout outlived the kill", closeBound+5*time.Second)
			}

			deadline := time.Now().Add(5 * time.Second)
			for processLive(pid) {
				if time.Now().After(deadline) {
					t.Fatalf("background sleep (pid %d) survived Close", pid)
				}
				time.Sleep(20 * time.Millisecond)
			}
		})
	}
}

// processLive reports whether pid names a process that has not yet exited. A
// zombie counts as dead: the orphaned sleep is reparented to init (or a
// subreaper), and when it is reaped is not this package's to decide.
func processLive(pid int) bool {
	if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
		return false
	}
	out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return false // ps exits non-zero once the pid is gone
	}
	return !strings.HasPrefix(strings.TrimSpace(string(out)), "Z")
}

// A descendant that leaves the process group (setsid) is out of the kill's
// reach and keeps stdout and stderr open. Close must still return within its
// bound: escalate closes the stdout read end itself and WaitDelay releases
// the stderr copier. The escaped process is not chased (nothing can name
// it), so the test kills it itself.
func TestSpawnStdioCloseIsBoundedWhenADescendantEscapesTheGroup(t *testing.T) {
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("setsid(1) not installed")
	}
	t.Parallel()
	pidFile := filepath.Join(t.TempDir(), "escaped.pid")
	const script = `setsid sleep 600 & echo $! >"$PIDFILE"; read line; ` +
		`printf '%s\n' '{"jsonrpc":"2.0","id":1,"result":{}}'; exec sleep 600`
	tr, err := SpawnStdio(StdioConfig{
		Command: "/bin/sh",
		Args:    []string{"-c", script},
		Env:     append(os.Environ(), "PIDFILE="+pidFile),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Call(testCtx(t), mcp.MethodPing, nil); err != nil {
		t.Fatalf("ping: %v (stderr %q)", err, tr.Stderr())
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		t.Fatalf("pid file %q: %v", raw, err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })

	start := time.Now()
	closed := make(chan struct{})
	go func() {
		_ = tr.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(closeBound + 5*time.Second):
		t.Fatalf("Close still blocked after %v with an escaped descendant holding stdout", closeBound+5*time.Second)
	}
	if took := time.Since(start); took > closeBound+time.Second {
		t.Fatalf("Close took %v, beyond closeBound %v", took, closeBound)
	}
}
