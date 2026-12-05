package buildrules

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestChangeCheckSelectsVerification(t *testing.T) {
	script := filepath.Join(repoRoot(t), "scripts", "change-check.sh")
	dir := t.TempDir()
	run := func(command string, args ...string) string {
		t.Helper()
		cmd := exec.Command(command, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v\n%s", command, args, err, out)
		}
		return string(out)
	}
	write := func(name, content string) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run("git", "init", "-q")
	run("git", "config", "user.name", "Test")
	run("git", "config", "user.email", "test@example.invalid")
	write("source.go", "package source")
	run("git", "add", ".")
	run("git", "commit", "-qm", "Base")
	run("git", "branch", "base")

	write("docs/design notes.md", "# Design notes")
	run("git", "add", ".")
	if got := run("bash", script, "base", ""); got != "docs-check\nbuildrules\n" {
		t.Fatalf("docs-only lane: %q", got)
	}
	write("docs/generate.sh", "#!/bin/sh")
	if got := run("bash", script, "base", ""); got != "ci\n" {
		t.Fatalf("executable under docs: %q", got)
	}
	run("git", "add", ".")
	run("git", "commit", "-qm", "Feature")
	if got := run("bash", script, "base", "HEAD"); got != "" {
		t.Fatalf("unchanged landing head: %q", got)
	}
	if got := run("bash", script, "base", "base"); got != "ci-landing\n" {
		t.Fatalf("changed landing head: %q", got)
	}
}
