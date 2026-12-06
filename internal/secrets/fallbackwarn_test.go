package secrets

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// warnRecorder collects the warnings a chain issues.
type warnRecorder struct {
	mu   sync.Mutex
	msgs []string
}

func (w *warnRecorder) warn(msg string, args ...any) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.msgs = append(w.msgs, msg)
}

func (w *warnRecorder) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.msgs)
}

func newWarnChain(dir string, env map[string]string, b Backend, w *warnRecorder) *Chain {
	return NewChain(ChainConfig{Dir: dir, LookupEnv: envOf(env), Keyring: b, Warn: w.warn})
}

// TestFallbackWarnsOnceWhenKeyringIsMissing pins the visible half of ruling
// A.6 #5: a failed keyring probe still sends the write to the dev key, but
// the first such write says so, and later ones do not repeat it.
func TestFallbackWarnsOnceWhenKeyringIsMissing(t *testing.T) {
	dir := t.TempDir()
	kr := newFakeBackend(nil)
	kr.getErr = errors.New("no secret service")
	w := &warnRecorder{}
	c := newWarnChain(dir, map[string]string{}, kr, w)
	ctx := context.Background()

	for _, key := range []string{"a", "b", "c"} {
		if err := c.Set(ctx, Ref{ServerID: "srv", Key: key}, "v"); err != nil {
			t.Fatalf("Set %s: %v", key, err)
		}
	}
	if err := c.Delete(ctx, Ref{ServerID: "srv", Key: "a"}); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if got := w.count(); got != 1 {
		t.Fatalf("warnings = %d, want exactly 1: %q", got, w.msgs)
	}
	for _, want := range []string{devKeyFileName, "agenthub doctor", EnvDevSecrets + "=1"} {
		if !strings.Contains(w.msgs[0], want) {
			t.Errorf("warning does not mention %q: %s", want, w.msgs[0])
		}
	}
}

// TestFallbackWarningOnlyForImplicitFallback pins who is NOT warned: an
// operator who chose the dev key, one who supplied AGENTHUB_SECRET_KEY, and
// a machine whose keyring works.
func TestFallbackWarningOnlyForImplicitFallback(t *testing.T) {
	broken := func() *fakeBackend {
		kr := newFakeBackend(nil)
		kr.getErr = errors.New("no secret service")
		return kr
	}
	cases := map[string]struct {
		env map[string]string
		kr  *fakeBackend
	}{
		"dev mode chosen":     {map[string]string{EnvDevSecrets: "1"}, broken()},
		"secret key set":      {map[string]string{EnvEncKey: "pass"}, broken()},
		"keyring available":   {map[string]string{}, newFakeBackend(nil)},
		"dev mode, keyring":   {map[string]string{EnvDevSecrets: "1"}, newFakeBackend(nil)},
		"secret key, keyring": {map[string]string{EnvEncKey: "pass"}, newFakeBackend(nil)},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			w := &warnRecorder{}
			c := newWarnChain(t.TempDir(), tc.env, tc.kr, w)
			if err := c.Set(context.Background(), Ref{ServerID: "srv", Key: "k"}, "v"); err != nil {
				t.Fatalf("Set: %v", err)
			}
			if got := w.count(); got != 0 {
				t.Fatalf("warnings = %d, want 0: %q", got, w.msgs)
			}
		})
	}
}

// TestUsesDevKey pins the predicate doctor reports on, including its
// failure direction: doubt answers true.
func TestUsesDevKey(t *testing.T) {
	writeKey := func(t *testing.T, dir string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, devKeyFileName), []byte(strings.Repeat("ab", 32)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("no key file", func(t *testing.T) {
		c := newTestChain(t.TempDir(), map[string]string{}, newFakeBackend(nil))
		if got, err := c.UsesDevKey(); got || err != nil {
			t.Fatalf("UsesDevKey = (%v, %v), want (false, nil)", got, err)
		}
	})
	t.Run("key file beside the vault", func(t *testing.T) {
		dir := t.TempDir()
		writeKey(t, dir)
		c := newTestChain(dir, map[string]string{}, newFakeBackend(nil))
		if got, err := c.UsesDevKey(); !got || err != nil {
			t.Fatalf("UsesDevKey = (%v, %v), want (true, nil)", got, err)
		}
	})
	t.Run("dev mode chosen still counts", func(t *testing.T) {
		dir := t.TempDir()
		writeKey(t, dir)
		c := newTestChain(dir, map[string]string{EnvDevSecrets: "1"}, newFakeBackend(nil))
		if got, err := c.UsesDevKey(); !got || err != nil {
			t.Fatalf("UsesDevKey = (%v, %v), want (true, nil)", got, err)
		}
	})
	t.Run("secret key overrides a leftover key file", func(t *testing.T) {
		dir := t.TempDir()
		writeKey(t, dir)
		c := newTestChain(dir, map[string]string{EnvEncKey: "pass"}, newFakeBackend(nil))
		if got, err := c.UsesDevKey(); got || err != nil {
			t.Fatalf("UsesDevKey = (%v, %v), want (false, nil)", got, err)
		}
	})
	t.Run("blank secret key does not", func(t *testing.T) {
		dir := t.TempDir()
		writeKey(t, dir)
		c := newTestChain(dir, map[string]string{EnvEncKey: "  "}, newFakeBackend(nil))
		if got, err := c.UsesDevKey(); !got || err != nil {
			t.Fatalf("UsesDevKey = (%v, %v), want (true, nil)", got, err)
		}
	})
	t.Run("stat error answers true", func(t *testing.T) {
		dir := t.TempDir()
		// A self-referencing symlink makes stat fail with ELOOP rather
		// than not-exist.
		link := filepath.Join(dir, devKeyFileName)
		if err := os.Symlink(link, link); err != nil {
			t.Skipf("symlink: %v", err)
		}
		c := newTestChain(dir, map[string]string{}, newFakeBackend(nil))
		if got, err := c.UsesDevKey(); !got || err == nil {
			t.Fatalf("UsesDevKey = (%v, %v), want (true, error)", got, err)
		}
	})
}
