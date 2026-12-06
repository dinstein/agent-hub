//go:build unix

package transport

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/dinstein/agent-hub/internal/mcp"
)

// The docker path's worst case: the CLI ignores stdin EOF, something it
// started holds stdout and stderr after the CLI is killed, and `docker rm`
// hangs. Every step still has a deadline — the read-end close, WaitDelay,
// and dockerStopGrace on the removal — so Close returns within
// dockerCloseBound, and the removal is attempted on the way.
func TestSpawnDockerCloseIsBoundedWhenRemovalHangs(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	bin := filepath.Join(dir, "docker")
	pidFile := filepath.Join(dir, "holder.pid")
	rmMark := filepath.Join(dir, "rm-called")
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = rm ]; then : >\"$RMMARK\"; exec sleep 600; fi\n" +
		"sleep 600 & echo $! >\"$PIDFILE\"\n" +
		"read line\n" +
		"printf '%s\\n' '{\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{}}'\n" +
		"exec sleep 600\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	tr, err := SpawnStdio(StdioConfig{
		Command: "server",
		Env:     []string{"PATH=/usr/bin:/bin", "PIDFILE=" + pidFile, "RMMARK=" + rmMark},
		Docker:  &DockerConfig{Image: "alpine:test", ServerID: "slow-rm", Binary: bin},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Call(testCtx(t), mcp.MethodPing, nil); err != nil {
		t.Fatalf("ping: %v (stderr %q)", err, tr.Stderr())
	}
	pid := readPidFile(t, pidFile)
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })

	start := time.Now()
	closed := make(chan struct{})
	go func() {
		_ = tr.Close()
		close(closed)
	}()
	limit := dockerCloseBound + 2*time.Second
	select {
	case <-closed:
	case <-time.After(limit + 5*time.Second):
		t.Fatalf("Close still blocked after %v", limit+5*time.Second)
	}
	if took := time.Since(start); took > limit {
		t.Fatalf("Close took %v, beyond dockerCloseBound %v", took, dockerCloseBound)
	}
	if _, err := os.Stat(rmMark); err != nil {
		t.Fatalf("container removal was never attempted: %v", err)
	}
}
