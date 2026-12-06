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

// A descendant that let go of stdout and stderr does not hold the read loop
// open, so the leader's exit reaches EOF and the reap at once. The
// descendant is still part of the server's process tree and must not
// outlive it, whether the leader exits because Close closed its stdin or
// on its own.
func TestSpawnStdioVoluntaryExitKillsDetachedDescendants(t *testing.T) {
	const reply = `printf '%s\n' '{"jsonrpc":"2.0","id":1,"result":{}}'`
	const detached = `sleep 600 </dev/null >/dev/null 2>&1 & echo $! >"$PIDFILE"; `
	cases := []struct {
		name   string
		script string
		close  bool // whether Close (stdin EOF) is what ends the leader
	}{
		{name: "leader exits on stdin EOF", script: detached + `read line; ` + reply + `; read line2`, close: true},
		{name: "leader exits on its own", script: detached + `read line; ` + reply + `; exit 0`},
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
			t.Cleanup(func() { _ = tr.Close() })
			if _, err := tr.Call(testCtx(t), mcp.MethodPing, nil); err != nil {
				t.Fatalf("ping: %v (stderr %q)", err, tr.Stderr())
			}
			pid := readPidFile(t, pidFile)
			t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })

			if tc.close {
				_ = tr.Close()
			}
			deadline := time.Now().Add(5 * time.Second)
			for processLive(pid) {
				if time.Now().After(deadline) {
					t.Fatalf("detached descendant (pid %d) outlived the server's exit", pid)
				}
				time.Sleep(20 * time.Millisecond)
			}
		})
	}
}

func readPidFile(t *testing.T, path string) int {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		t.Fatalf("pid file %q: %v", raw, err)
	}
	return pid
}

// The guarantee behind -pid: once sweep has run, the leader may be reaped at
// any moment and its group id reused, so no later signal may go out. Here
// the leader is killed directly (unreaped, as in launch), sweep observes the
// exit, kills the leftover group member, and every signal afterwards is
// refused without touching -pid.
func TestProcessGroupSignalsNothingOnceSwept(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "member.pid")
	cmd := exec.Command("/bin/sh", "-c", `sleep 600 </dev/null >/dev/null 2>&1 & echo $! >"$PIDFILE"; exec sleep 600`)
	cmd.Env = append(os.Environ(), "PIDFILE="+pidFile)
	setOwnProcessTree(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	tree, err := attachProcessTree(cmd.Process)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(pidFile); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("pid file never written")
		}
		time.Sleep(10 * time.Millisecond)
	}
	member := readPidFile(t, pidFile)
	t.Cleanup(func() { _ = syscall.Kill(member, syscall.SIGKILL) })

	// Only the leader dies; the member keeps the group alive.
	if err := syscall.Kill(cmd.Process.Pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	swept := make(chan struct{})
	go func() { tree.sweep(); close(swept) }()
	select {
	case <-swept:
	case <-time.After(5 * time.Second):
		t.Fatal("sweep did not observe the leader's exit")
	}
	for processLive(member) {
		if time.Now().After(deadline) {
			t.Fatalf("group member (pid %d) survived the sweep", member)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := tree.terminate(); !errors.Is(err, errTreeGone) {
		t.Fatalf("terminate after sweep = %v, want errTreeGone", err)
	}
	if err := tree.kill(); !errors.Is(err, errTreeGone) {
		t.Fatalf("kill after sweep = %v, want errTreeGone", err)
	}
	// sweep must not have reaped: the reap still belongs to cmd.Wait.
	if err := cmd.Wait(); err == nil || !strings.Contains(err.Error(), "killed") {
		t.Fatalf("cmd.Wait = %v, want the leader's SIGKILL exit status", err)
	}
}
