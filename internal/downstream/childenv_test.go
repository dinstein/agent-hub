package downstream

import (
	"reflect"
	"testing"

	"github.com/dinstein/agent-hub/internal/mcp/transport"
)

// A host-runtime child is the third-party server, so it starts from the
// allowlist plus the entry's own passthrough list; the parent's credentials
// and agenthub's reserved variables never reach it.
func TestInheritedEnvWithholdsWhatNobodyNamed(t *testing.T) {
	t.Parallel()
	parent := []string{
		"PATH=/usr/bin", "HOME=/home/u", "GITHUB_TOKEN=ghp_x", "AWS_SECRET_ACCESS_KEY=a",
		"SSH_AUTH_SOCK=/s", "AGENTHUB_SECRET_KEY=k", "PROJECT_ROOT=/r",
	}
	env, withheld := inheritedEnv(parent, Spec{EnvPassthrough: []string{"PROJECT_ROOT"}})
	if want := []string{"PATH=/usr/bin", "HOME=/home/u", "PROJECT_ROOT=/r"}; !reflect.DeepEqual(env, want) {
		t.Fatalf("env = %v, want %v", env, want)
	}
	if want := []string{"GITHUB_TOKEN", "AWS_SECRET_ACCESS_KEY", "SSH_AUTH_SOCK"}; !reflect.DeepEqual(withheld, want) {
		t.Fatalf("withheld = %v, want %v", withheld, want)
	}
}

// The docker runtime spawns the docker CLI, whose own environment never
// reaches the container; it keeps what it needs to find its daemon, and only
// the reserved prefix is stripped.
func TestInheritedEnvKeepsTheDockerCLIEnvironment(t *testing.T) {
	t.Parallel()
	parent := []string{"PATH=/usr/bin", "DOCKER_HOST=unix:///d.sock", "AGENTHUB_DATA_DIR=/d"}
	env, withheld := inheritedEnv(parent, Spec{Docker: &transport.DockerConfig{Image: "img"}})
	if want := []string{"PATH=/usr/bin", "DOCKER_HOST=unix:///d.sock"}; !reflect.DeepEqual(env, want) {
		t.Fatalf("env = %v, want %v", env, want)
	}
	if len(withheld) != 0 {
		t.Fatalf("withheld = %v, want none reported for the docker CLI", withheld)
	}
}

// The entry's env block replaces an inherited variable of the same name
// rather than joining it, and lands in sorted order after the inherited part.
func TestBuildEnvOverlaysTheEnvBlock(t *testing.T) {
	t.Parallel()
	got := buildEnv([]string{"PATH=/usr/bin", "HOME=/home/u"}, map[string]string{"PATH": "/opt/bin", "B": "2", "A": "1"})
	if want := []string{"HOME=/home/u", "A=1", "B=2", "PATH=/opt/bin"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("buildEnv = %v, want %v", got, want)
	}
}
