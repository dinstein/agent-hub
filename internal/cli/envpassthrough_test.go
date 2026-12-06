package cli

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestServerAddEnvPassthrough(t *testing.T) {
	setDataDir(t)
	code, out, errOut := runCLI(t, "", "server", "add", "gh", "--json",
		"--cmd", "npx", "--env-passthrough", "GITHUB_TOKEN", "--env-passthrough", "PROJECT_ROOT")
	if code != ExitOK {
		t.Fatalf("exit = %d\n%s\n%s", code, out, errOut)
	}
	var added struct {
		Added []ServerRow `json:"added"`
	}
	if err := json.Unmarshal(decodeEnvelope(t, out).Data, &added); err != nil {
		t.Fatal(err)
	}
	if len(added.Added) != 1 || !slices.Equal(added.Added[0].EnvPassthrough, []string{"GITHUB_TOKEN", "PROJECT_ROOT"}) {
		t.Fatalf("added = %+v", added.Added)
	}

	// An entry without the flag must not grow the member.
	code, out, _ = runCLI(t, "", "server", "add", "plain", "--json", "--cmd", "npx")
	if code != ExitOK || strings.Contains(out, "envPassthrough") {
		t.Fatalf("exit = %d, plain entry acquired envPassthrough:\n%s", code, out)
	}
}

func TestServerAddEnvPassthroughRejections(t *testing.T) {
	for _, tt := range []struct {
		name string
		args []string
	}{
		{"on an http entry", []string{"--url", "https://mcp.example.com/mcp", "--env-passthrough", "A"}},
		{"on a container", []string{"--cmd", "node", "--image", "alpine", "--env-passthrough", "A"}},
		{"a reserved name", []string{"--cmd", "node", "--env-passthrough", "AGENTHUB_SECRET_KEY"}},
		{"a pattern", []string{"--cmd", "node", "--env-passthrough", "AWS_*"}},
		{"with --stdin", []string{"--stdin", "--env-passthrough", "A"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			setDataDir(t)
			args := append([]string{"server", "add", "s", "--json"}, tt.args...)
			code, out, _ := runCLI(t, `{"command":"npx"}`, args...)
			if code == ExitOK {
				t.Fatalf("accepted, want rejection:\n%s", out)
			}
			if env := decodeEnvelope(t, out); env.Error == nil || env.Error.Code != CodeUsage {
				t.Fatalf("error = %+v, want code %s", env.Error, CodeUsage)
			}
		})
	}
}
