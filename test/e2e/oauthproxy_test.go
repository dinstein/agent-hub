package e2e_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/dinstein/agent-hub/internal/testutil/fakeas"
)

func TestOAuthProxyResponseIssuer(t *testing.T) {
	const upstream = "https://identity.example.test/tenant"
	for _, tc := range []struct {
		name, replyIssuer, pinnedIssuer, wantError string
	}{
		{name: "standard"},
		{name: "proxied without a pin", replyIssuer: upstream, wantError: "issuer"},
		{name: "proxied with a pin", replyIssuer: upstream, pinnedIssuer: upstream},
		{name: "proxy named a different issuer", replyIssuer: "https://other.example.test", pinnedIssuer: upstream, wantError: "issuer"},
		{name: "proxy omitted issuer", pinnedIssuer: upstream, wantError: "no iss"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := vaultEnv(t.TempDir())
			p := newOAuthProvider(t, func(opts *fakeas.Options) {
				opts.CallbackIssuer = &tc.replyIssuer
				if tc.name == "standard" {
					opts.CallbackIssuer = nil
				}
			})
			runAgenthubEnv(t, env, "", "server", "add", "proxy",
				"--url", p.MCPURL(), "--local", "--json")

			args := []string{"auth", "login", "proxy", "--manual", "--allow-local", "--timeout", "10s", "--json"}
			if tc.pinnedIssuer != "" {
				args = append(args, "--response-issuer", tc.pinnedIssuer)
			}
			envlp := completeOAuthPaste(t, env, args)
			requests := p.Counts().TokenRequests
			if tc.wantError != "" {
				if envlp.OK || envlp.Error == nil || envlp.Error.Code != "E_AUTH_FAILED" || !strings.Contains(envlp.Error.Message, tc.wantError) || requests != 0 {
					t.Fatalf("expected %q before token exchange, got %+v after %d token requests", tc.wantError, envlp.Error, requests)
				}
				return
			}
			if !envlp.OK || requests != 1 || p.Counts().LastGrant != "authorization_code" {
				t.Fatalf("login failed or sent the wrong grant: %+v, counts %+v", envlp.Error, p.Counts())
			}
			runAgenthubEnv(t, env, "", "server", "test", "proxy", "--tool", "echo", "--args", `{"marker":"oauth-proxy"}`, "--json")
		})
	}
}

// Follow the provider's redirect without loading a real browser, then paste
// the unmodified callback in the command that asked for it.
func completeOAuthPaste(t *testing.T, env, args []string) e2eEnvelope {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, agenthubBin, args...)
	cmd.Env = env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		_ = cmd.Wait()
	}()

	scan := bufio.NewScanner(stdout)
	var events strings.Builder
	for scan.Scan() {
		line := scan.Text()
		fmt.Fprintln(&events, line)
		var evt struct {
			Event string `json:"event"`
			URL   string `json:"authorization_url"`
		}
		if err := json.Unmarshal(scan.Bytes(), &evt); err != nil {
			t.Fatal(err)
		}
		if evt.Event == "awaiting_paste" {
			client := &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			}}
			resp, err := client.Get(evt.URL)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			callback, err := resp.Location()
			if err != nil || resp.StatusCode != http.StatusFound {
				t.Fatalf("no callback from the provider: HTTP %d, %v", resp.StatusCode, err)
			}
			if _, err := io.WriteString(stdin, callback.String()+"\n"); err != nil {
				t.Fatal(err)
			}
			_ = stdin.Close()
		}
	}
	if err := scan.Err(); err != nil {
		t.Fatal(err)
	}
	waitErr := cmd.Wait()
	if events.Len() == 0 {
		t.Fatalf("no login output, command error %v: %s", waitErr, stderr.String())
	}
	last := lastEnvelope(t, events.String())
	if last.OK != (waitErr == nil) {
		t.Fatalf("login envelope disagrees with exit: %v\n%s\n%s", waitErr, events.String(), stderr.String())
	}
	return last
}

func TestOAuthLoginSelectsRegistrationMechanism(t *testing.T) {
	const metadataURL = "https://client.example.test/agenthub.json"
	for _, tc := range []struct {
		name, clientID, documentURL, wantError string
		preconfigured, cimd, disableDCR        bool
		registrations                          int
	}{
		{name: "explicit pre-registration beats CIMD", clientID: "operator-client", documentURL: metadataURL, preconfigured: true, cimd: true, disableDCR: true},
		{name: "CIMD without DCR", clientID: metadataURL, documentURL: metadataURL, cimd: true, disableDCR: true},
		{name: "automatic DCR", clientID: "e2e-registered-client", registrations: 1},
		{name: "explicit CIMD with no issuer support", documentURL: metadataURL, wantError: "does not advertise client ID metadata document support"},
		{name: "invalid explicit CIMD URL", documentURL: "http://client.example.test/agenthub.json", wantError: "OAuth client metadata URL must be HTTPS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := vaultEnv(t.TempDir())
			p := newOAuthProvider(t, func(opts *fakeas.Options) {
				opts.ClientID = tc.clientID
				opts.CIMD = tc.cimd
				opts.NoRegistration = tc.disableDCR
				opts.RequireResource = true
			})
			runAgenthubEnv(t, env, "", "server", "add", "identity", "--url", p.MCPURL(), "--local", "--json")
			args := []string{"auth", "login", "identity", "--manual", "--allow-local", "--json"}
			if tc.documentURL != "" {
				args = append(args, "--client-metadata-url", tc.documentURL)
			}
			if tc.preconfigured {
				args = append(args, "--client-id", tc.clientID, "--issuer", strings.TrimSuffix(p.MCPURL(), "/mcp"))
			}
			before := p.Counts()
			got := completeOAuthPaste(t, env, args)
			counts := p.Counts()
			if tc.wantError != "" {
				if got.OK || got.Error == nil || !strings.Contains(got.Error.Message, tc.wantError) {
					t.Fatalf("expected %q, got %+v", tc.wantError, got.Error)
				}
				if counts.Registrations != before.Registrations || counts.TokenRequests != before.TokenRequests {
					t.Fatalf("failed CIMD selection contacted registration or token endpoint: %+v", counts)
				}
				if tc.documentURL != metadataURL && counts.Challenges != before.Challenges {
					t.Fatalf("invalid CIMD URL reached issuer discovery: %+v", counts)
				}
				return
			}
			if !got.OK {
				t.Fatalf("login: %+v", got.Error)
			}
			if counts.Registrations != tc.registrations || counts.TokenRequests != 1 {
				t.Fatalf("unexpected registration or grant: %+v", counts)
			}
			runAgenthubEnv(t, env, "", "server", "test", "identity", "--tool", "echo", "--json")
		})
	}
}

func TestOAuthRegistrationIsBoundToItsIssuer(t *testing.T) {
	env := vaultEnv(t.TempDir())
	first := newOAuthProvider(t, func(opts *fakeas.Options) {
		opts.ClientID = "first-issuer-client"
	})
	second := newOAuthProvider(t, func(opts *fakeas.Options) {
		opts.ClientID = "e2e-registered-client"
	})
	runAgenthubEnv(t, env, "", "server", "add", "identity", "--url", first.MCPURL(), "--local", "--json")
	args := []string{"auth", "login", "identity", "--manual", "--allow-local", "--json", "--issuer"}
	if e := completeOAuthPaste(t, env, append(args, strings.TrimSuffix(first.MCPURL(), "/mcp"),
		"--client-id", "first-issuer-client")); !e.OK {
		t.Fatalf("first issuer: %+v", e.Error)
	}
	if e := completeOAuthPaste(t, env, append(args, strings.TrimSuffix(second.MCPURL(), "/mcp"))); !e.OK {
		t.Fatalf("new issuer: %+v", e.Error)
	}
	if first.Counts().Registrations != 0 || second.Counts().Registrations != 1 {
		t.Fatalf("the new issuer did not get its own registration: first=%+v second=%+v", first.Counts(), second.Counts())
	}
}
