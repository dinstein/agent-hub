package secureenv

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestFilterTable(t *testing.T) {
	cases := []struct {
		name    string
		environ []string
		cfg     Config
		want    []string
	}{
		{
			name:    "default allowlist passes basics",
			environ: []string{"PATH=/usr/bin", "HOME=/home/u", "TMPDIR=/tmp", "LANG=en_US.UTF-8", "TZ=UTC"},
			want:    []string{"PATH=/usr/bin", "HOME=/home/u", "TMPDIR=/tmp", "LANG=en_US.UTF-8", "TZ=UTC"},
		},
		{
			name:    "deny by default drops unknown vars",
			environ: []string{"PATH=/usr/bin", "AWS_SECRET_ACCESS_KEY=x", "DATABASE_URL=y", "SSH_AUTH_SOCK=z"},
			want:    []string{"PATH=/usr/bin"},
		},
		{
			name:    "locale and XDG prefixes pass",
			environ: []string{"LC_ALL=C", "LC_CTYPE=UTF-8", "XDG_DATA_HOME=/d", "XDGX=v"},
			want:    []string{"LC_ALL=C", "LC_CTYPE=UTF-8", "XDG_DATA_HOME=/d"},
		},
		{
			name:    "AGENTHUB_ hard denied even when allowlisted",
			environ: []string{"AGENTHUB_SECRET_FOO=x", "AGENTHUB_DATA_DIR=/d", "PATH=/p"},
			cfg:     Config{Allow: []string{"AGENTHUB_SECRET_FOO"}, AllowPrefixes: []string{"AGENTHUB_"}},
			want:    []string{"PATH=/p"},
		},
		{
			name:    "custom exact names and prefixes",
			environ: []string{"MY_TOKEN_FILE=/f", "APP_MODE=dev", "APP2=x"},
			cfg:     Config{Allow: []string{"MY_TOKEN_FILE"}, AllowPrefixes: []string{"APP_"}},
			want:    []string{"MY_TOKEN_FILE=/f", "APP_MODE=dev"},
		},
		{
			name:    "proxy vars dropped by default",
			environ: []string{"HTTP_PROXY=http://p:3128", "https_proxy=http://p:3128", "NO_PROXY=localhost", "PATH=/p"},
			want:    []string{"PATH=/p"},
		},
		{
			name:    "proxy forwarded with userinfo stripped",
			environ: []string{"HTTP_PROXY=http://user:pass@proxy:3128", "NO_PROXY=localhost,.corp"},
			cfg:     Config{ForwardProxy: true},
			want:    []string{"HTTP_PROXY=http://proxy:3128", "NO_PROXY=localhost,.corp"},
		},
		{
			name:    "proxy without credentials forwarded verbatim",
			environ: []string{"https_proxy=http://proxy:3128"},
			cfg:     Config{ForwardProxy: true},
			want:    []string{"https_proxy=http://proxy:3128"},
		},
		{
			name: "unredactable credential-bearing proxy dropped",
			// scheme-less form parses with an opaque part, not userinfo —
			// fail-closed: dropped rather than forwarded.
			environ: []string{"HTTP_PROXY=user:pass@proxy:3128"},
			cfg:     Config{ForwardProxy: true},
			want:    []string{},
		},
		{
			name:    "malformed entries dropped",
			environ: []string{"NOEQUALS", "=novalue", "PATH=/p"},
			want:    []string{"PATH=/p"},
		},
		{
			name:    "empty input",
			environ: nil,
			want:    []string{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := filter(tc.environ, tc.cfg, false)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Filter = %v, want %v", got, tc.want)
			}
		})
	}
}

// A proxy variable named in Allow is forwarded the way ForwardProxy forwards
// it: naming it is consent to the endpoint, never to the credential in it.
func TestFilterAllowedProxyIsStillRedacted(t *testing.T) {
	got, _ := filter([]string{"HTTPS_PROXY=http://u:p@proxy:3128", "HTTP_PROXY=http://proxy:8080"},
		Config{Allow: []string{"HTTPS_PROXY"}}, false)
	want := []string{"HTTPS_PROXY=http://proxy:3128"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Filter = %v, want %v", got, want)
	}
}

// dropped is what a spawn logs to explain a missing variable, so it must name
// every withheld variable and carry no value.
func TestFilterReportsDroppedNamesWithoutValues(t *testing.T) {
	_, dropped := filter([]string{
		"PATH=/p", "GITHUB_TOKEN=ghp_secretvalue", "HTTP_PROXY=http://u:p@proxy",
		"AGENTHUB_SECRET_X=v", "NOEQUALS", "=C:=C:\\",
	}, Config{}, false)
	want := []string{"GITHUB_TOKEN", "HTTP_PROXY"}
	if !reflect.DeepEqual(dropped, want) {
		t.Fatalf("dropped = %v, want %v (no reserved, no malformed)", dropped, want)
	}
	for _, n := range dropped {
		if strings.Contains(n, "=") {
			t.Fatalf("dropped entry %q carries a value", n)
		}
	}
}

// Windows names are case-insensitive: the reserved prefix, the defaults, the
// caller's allowlist and the proxy set must all match whatever case the
// parent environment happens to spell them in.
func TestFilterFoldsCaseOnWindows(t *testing.T) {
	environ := []string{
		"Path=C:\\Windows", "SystemRoot=C:\\Windows", "agenthub_secret_key=k",
		"AgentHub_Data_Dir=d", "My_Token_File=f", "https_proxy=http://u:p@proxy:3128", "Aws_Secret=s",
	}
	got, dropped := filter(environ, Config{Allow: []string{"MY_TOKEN_FILE", "HTTPS_PROXY"}}, true)
	want := []string{"Path=C:\\Windows", "SystemRoot=C:\\Windows", "My_Token_File=f", "https_proxy=http://proxy:3128"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("kept = %v, want %v", got, want)
	}
	if !reflect.DeepEqual(dropped, []string{"Aws_Secret"}) {
		t.Fatalf("dropped = %v, want [Aws_Secret]", dropped)
	}
}

// The Windows defaults are Windows-only, and case still matters elsewhere:
// on Unix `path` and `agenthub_x` are not PATH and not reserved.
func TestFilterKeepsCaseOffWindows(t *testing.T) {
	got, dropped := filter([]string{"SystemRoot=/x", "path=/p", "agenthub_x=1"}, Config{}, false)
	if len(got) != 0 {
		t.Fatalf("kept = %v, want nothing", got)
	}
	if !reflect.DeepEqual(dropped, []string{"SystemRoot", "path", "agenthub_x"}) {
		t.Fatalf("dropped = %v", dropped)
	}
}

func TestNameKeyAndReserved(t *testing.T) {
	if got := nameKey("Path", true); got != "PATH" {
		t.Fatalf("nameKey fold = %q", got)
	}
	if got := nameKey("Path", false); got != "Path" {
		t.Fatalf("nameKey no fold = %q", got)
	}
	if !Reserved("AGENTHUB_SECRET_KEY") || Reserved("PATH") {
		t.Fatal("Reserved misclassifies the canonical spelling")
	}
	if got, want := Reserved("agenthub_secret_key"), runtime.GOOS == "windows"; got != want {
		t.Fatalf("Reserved(lower case) = %v, want %v on %s", got, want, runtime.GOOS)
	}
}

func TestRedactProxyValue(t *testing.T) {
	cases := []struct {
		name, varName, val string
		want               string
		wantOK             bool
	}{
		{"no credentials", "HTTP_PROXY", "http://proxy:3128", "http://proxy:3128", true},
		{"userinfo stripped", "HTTP_PROXY", "http://u:p@proxy:3128", "http://proxy:3128", true},
		{"user only stripped", "HTTPS_PROXY", "socks5://u@proxy:1080", "socks5://proxy:1080", true},
		{"no_proxy verbatim", "NO_PROXY", "a@b,localhost", "a@b,localhost", true},
		{"no_proxy lowercase verbatim", "no_proxy", "a@b", "a@b", true},
		{"schemeless credentials dropped", "HTTP_PROXY", "u:p@proxy:3128", "", false},
		{"empty value", "HTTP_PROXY", "", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := RedactProxyValue(tc.varName, tc.val)
			if got != tc.want || ok != tc.wantOK {
				t.Errorf("RedactProxyValue(%q, %q) = (%q, %v), want (%q, %v)",
					tc.varName, tc.val, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

// writeFakeShell writes an executable script usable as the login shell.
func writeFakeShell(t *testing.T, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake-shell tests are unix-only")
	}
	path := filepath.Join(t.TempDir(), "fakeshell")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCaptureLoginPATHLastLine(t *testing.T) {
	// Login profiles may print greetings before the echo; the last
	// non-empty line wins.
	shell := writeFakeShell(t, "echo 'welcome banner'\necho '/fake/bin:/usr/bin'\n")
	got, err := CaptureLoginPATH(context.Background(), shell)
	if err != nil {
		t.Fatalf("CaptureLoginPATH: %v", err)
	}
	if got != "/fake/bin:/usr/bin" {
		t.Fatalf("got %q, want /fake/bin:/usr/bin", got)
	}
}

func TestCaptureLoginPATHEmptyOutput(t *testing.T) {
	shell := writeFakeShell(t, "true\n")
	if _, err := CaptureLoginPATH(context.Background(), shell); err == nil {
		t.Fatal("expected error for shell printing nothing")
	}
}

func TestCaptureLoginPATHTimeout(t *testing.T) {
	shell := writeFakeShell(t, "sleep 5\necho /never\n")
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := CaptureLoginPATH(ctx, shell)
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("context state: %v", ctx.Err())
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("capture blocked %v past its context", elapsed)
	}
}

func TestCaptureLoginPATHMissingShell(t *testing.T) {
	if _, err := CaptureLoginPATH(context.Background(), "/nonexistent/shell-xyz"); err == nil {
		t.Fatal("expected error for missing shell")
	}
}

// TestLoginPATHCached: the process-wide capture is stable across calls
// and never empty when the process has a PATH (fail-open fallback).
func TestLoginPATHCached(t *testing.T) {
	first := LoginPATH()
	second := LoginPATH()
	if first != second {
		t.Fatalf("LoginPATH not cached: %q vs %q", first, second)
	}
	if os.Getenv("PATH") != "" && first == "" {
		t.Fatal("LoginPATH empty despite process PATH being set")
	}
}

func TestMergePATHTable(t *testing.T) {
	sep := string(os.PathListSeparator)
	j := func(parts ...string) string { return strings.Join(parts, sep) }

	cases := []struct {
		name        string
		base, extra string
		want        string
	}{
		{
			name:  "appends only what is missing, in extra's order",
			base:  j("/usr/bin", "/bin"),
			extra: j("/usr/bin", "/opt/homebrew/bin", "/bin", "/Users/u/.cargo/bin"),
			want:  j("/usr/bin", "/bin", "/opt/homebrew/bin", "/Users/u/.cargo/bin"),
		},
		{
			name:  "a base that already contains everything is unchanged",
			base:  j("/a", "/b", "/c"),
			extra: j("/c", "/a"),
			want:  j("/a", "/b", "/c"),
		},
		{
			name:  "base keeps its precedence rather than extra's",
			base:  j("/first", "/second"),
			extra: j("/second", "/first"),
			want:  j("/first", "/second"),
		},
		{
			name:  "empty base takes extra without a leading empty entry",
			base:  "",
			extra: j("/a", "/b"),
			want:  j("/a", "/b"),
		},
		{
			name:  "empty entries in extra are dropped",
			base:  "/a",
			extra: j("", "/b", ""),
			want:  j("/a", "/b"),
		},
		{
			name:  "an empty entry already in base is left alone",
			base:  j("/a", "", "/b"),
			extra: j("/c"),
			want:  j("/a", "", "/b", "/c"),
		},
		{
			name:  "extra repeating itself contributes one entry",
			base:  "/a",
			extra: j("/b", "/b"),
			want:  j("/a", "/b"),
		},
		{
			name:  "empty extra is a no-op",
			base:  j("/a", "/b"),
			extra: "",
			want:  j("/a", "/b"),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := MergePATH(tc.base, tc.extra); got != tc.want {
				t.Fatalf("MergePATH(%q, %q) = %q, want %q", tc.base, tc.extra, got, tc.want)
			}
		})
	}
}

// TestMergePATHKeepsBaseResolution is the invariant the callers rely on:
// whatever base resolved before the merge resolves to the same file after
// it. A machine whose PATH was never truncated must spawn what it always
// spawned, which is what lets the merge run unconditionally.
func TestMergePATHKeepsBaseResolution(t *testing.T) {
	dirA, dirB := t.TempDir(), t.TempDir()
	name := "shadowed-tool"
	if runtime.GOOS == "windows" {
		name += ".bat"
	}
	for _, dir := range []string{dirA, dirB} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatalf("write stand-in: %v", err)
		}
	}

	// dirA wins under base; the merge must not let extra's dirB take over.
	merged := MergePATH(dirA, dirB)
	t.Setenv("PATH", merged)
	got, err := exec.LookPath(name)
	if err != nil {
		t.Fatalf("LookPath under merged PATH: %v", err)
	}
	if want := filepath.Join(dirA, name); got != want {
		t.Fatalf("merge changed resolution: got %q, want %q", got, want)
	}
}

// TestCaptureLoginPATHPrefersInteractive is the bug this ladder exists for:
// the directory holding npx is conventionally added by the interactive rc
// file, which a plain `-l` shell never sources.
func TestCaptureLoginPATHPrefersInteractive(t *testing.T) {
	shell := writeFakeShell(t, `
case "$1" in
  -i) echo '/rc/bin:/profile/bin' ;;
   *) echo '/profile/bin' ;;
esac
`)
	got, err := CaptureLoginPATH(context.Background(), shell)
	if err != nil {
		t.Fatalf("CaptureLoginPATH: %v", err)
	}
	if got != "/rc/bin:/profile/bin" {
		t.Fatalf("got %q, want the interactive shell's PATH", got)
	}
}

// A shell that refuses to be interactive without a tty must not cost us the
// plain login capture that would have worked.
func TestCaptureLoginPATHFallsBackWhenInteractiveFails(t *testing.T) {
	shell := writeFakeShell(t, `
case "$1" in
  -i) echo 'cannot set terminal process group' >&2; exit 1 ;;
   *) echo '/profile/bin' ;;
esac
`)
	got, err := CaptureLoginPATH(context.Background(), shell)
	if err != nil {
		t.Fatalf("CaptureLoginPATH: %v", err)
	}
	if got != "/profile/bin" {
		t.Fatalf("got %q, want the login shell's PATH", got)
	}
}

// An interactive shell that prints nothing usable still falls through.
func TestCaptureLoginPATHFallsBackWhenInteractiveIsSilent(t *testing.T) {
	shell := writeFakeShell(t, `
case "$1" in
  -i) exit 0 ;;
   *) echo '/profile/bin' ;;
esac
`)
	got, err := CaptureLoginPATH(context.Background(), shell)
	if err != nil {
		t.Fatalf("CaptureLoginPATH: %v", err)
	}
	if got != "/profile/bin" {
		t.Fatalf("got %q, want the login shell's PATH", got)
	}
}

// A cancelled context stops the ladder rather than spending the caller's
// remaining budget on a second timeout.
func TestCaptureLoginPATHTimeoutDoesNotRetry(t *testing.T) {
	shell := writeFakeShell(t, "sleep 5\necho /never\n")
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := CaptureLoginPATH(ctx, shell); err == nil {
		t.Fatal("expected timeout error")
	}
	// Two 5s sleeps back to back would blow well past this; one plus the
	// WaitDelay does not.
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("capture spent %v, which is more than one attempt's worth", elapsed)
	}
}
