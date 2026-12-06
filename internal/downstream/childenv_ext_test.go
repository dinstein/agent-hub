package downstream_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/dinstein/agent-hub/internal/downstream"
	"github.com/dinstein/agent-hub/internal/mcp/transport"
)

// TestStdioChildEnvironmentIsAllowlisted is the regression for a host-runtime
// child inheriting agenthub's whole environment: every variable of the
// operator's shell — cloud credentials, API tokens, agent sockets — reached
// every third-party server. It asserts on the environment handed to the
// spawn itself, which is what the child receives.
func TestStdioChildEnvironmentIsAllowlisted(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "ghp_inherited")
	t.Setenv("OPENAI_API_KEY", "sk-inherited")
	t.Setenv("PROJECT_ROOT", "/srv/project")
	t.Setenv("AGENTHUB_DATA_DIR", "/agenthub/data")

	var logs bytes.Buffer
	var got []string
	sentinel := errors.New("captured")
	_, err := downstream.Connect(context.Background(),
		downstream.Spec{
			ID: "s", Kind: transport.Stdio, Command: "/bin/echo",
			Env:            map[string]string{"STATED": "from-entry"},
			EnvPassthrough: []string{"PROJECT_ROOT"},
		},
		downstream.Deps{
			Log: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
			Spawn: func(_ string, _, env []string) error {
				got = slices.Clone(env)
				return sentinel
			},
		})
	if !errors.Is(err, sentinel) {
		t.Fatalf("Connect error = %v, want the capturing screen's", err)
	}
	has := func(name string) bool {
		return slices.ContainsFunc(got, func(kv string) bool { return strings.HasPrefix(kv, name+"=") })
	}
	for _, name := range []string{"GITHUB_TOKEN", "OPENAI_API_KEY", "AGENTHUB_DATA_DIR"} {
		if has(name) {
			t.Errorf("%s reached the child", name)
		}
	}
	for _, kv := range []string{"PROJECT_ROOT=/srv/project", "STATED=from-entry"} {
		if !slices.Contains(got, kv) {
			t.Errorf("%s missing from the child environment %v", kv, got)
		}
	}
	if !has("PATH") {
		t.Errorf("PATH missing from the child environment %v", got)
	}

	// The withheld names are logged so a missing variable can be explained;
	// their values never are, and the reserved prefix is not news to anyone.
	out := logs.String()
	for _, name := range []string{"GITHUB_TOKEN", "OPENAI_API_KEY"} {
		if !strings.Contains(out, name) {
			t.Errorf("log does not name withheld %s:\n%s", name, out)
		}
	}
	for _, leaked := range []string{"ghp_inherited", "sk-inherited", "AGENTHUB_DATA_DIR"} {
		if strings.Contains(out, leaked) {
			t.Errorf("log carries %q:\n%s", leaked, out)
		}
	}
}
