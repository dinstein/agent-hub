// Package secrets is the credential vault of agenthub: a four-level
// resolution chain over environment variables, an encrypted file
// (secrets.enc) and the OS keyring (task M1).
//
// Resolution chain (first hit wins; empty / whitespace-only values count as
// unset at every level):
//
//  1. env AGENTHUB_SECRET_<KEY>
//  2. bare env <KEY> — only with the explicit opt-in
//     AGENTHUB_ALLOW_BARE_SECRET_ENV=1 (fail-closed by default: arbitrary
//     environment variables are never treated as secrets unless asked)
//  3. secrets.enc — active when AGENTHUB_SECRET_KEY is set (or via the dev
//     fallback below); the whole map is sealed with XChaCha20-Poly1305
//     under a random nonce and written atomically with 0600 permissions
//  4. OS keyring (zalando/go-keyring), hardened as follows:
//     availability probe uses a read, never a write (a Set probe triggers
//     the destructive macOS prompt); the probe result is cached for the
//     process lifetime; every operation runs under a hard timeout so a
//     hung keychain prompt cannot wedge the caller; and because OS
//     keyrings cannot enumerate, a self-managed key registry file mirrors
//     which storage keys live in the keyring.
//
// Composite vault key (ruling A.5 #26, promoted to M1): every entry is
// keyed by (ServerID, Scope) plus the entry Key, with Scope defaulting to
// "_global". The storage-key encoding is frozen and golden-tested — see
// Ref.StorageKey.
//
// Dev-mode fallback (ruling A.6 #5, decided): during development every
// `go build` produces a new unsigned binary, so the macOS keychain ACL
// re-prompts on each build. Ruling: when the keyring availability probe
// fails, or AGENTHUB_DEV_SECRETS=1 is set, writes automatically fall back
// to secrets.enc using an auto-generated 32-byte key persisted beside it
// (secrets.enc.key, 0600). Storing the key next to the ciphertext is
// obfuscation, not encryption at rest — an attacker who can read both
// files has the plaintext. That is acceptable for the dev fallback only;
// production paths use AGENTHUB_SECRET_KEY or the OS keyring.
//
// A failed probe is not only a developer's laptop, though: headless Linux,
// CI and containers usually have no Secret Service, so there the fallback
// is the default, not an accident. It stays automatic — refusing the write
// would break every such install that stores credentials today — but it is
// no longer silent. The first write that falls back because the probe
// failed issues one warning per chain (ChainConfig.Warn, stderr by default;
// AGENTHUB_DEV_SECRETS=1 is a deliberate choice and is not warned about),
// and `agenthub doctor` reports the vault as warn, not ok, whenever
// UsesDevKey holds: secrets.enc.key exists and AGENTHUB_SECRET_KEY is unset.
//
// Concurrency: two locks, in this order. A Chain serializes its own
// operations with an in-process mutex, and every WRITE additionally takes
// the cross-process vault lock — a dedicated vault.lock in the secrets
// directory, held across the whole read-modify-write cycle (vaultlock.go,
// ruling A.3 #1). All six write paths take it: Chain.Set, Chain.Delete, and
// the four backend-level methods behind Chain.Backend that Migrate drives.
//
// Why writes need it. Every one of them is a whole-file read-modify-write:
// setLocked loads the entire secrets.enc map, mutates one key and saves it
// back; registryAdd does the same to keyring-keys.json; encForWrite's dev
// branch does a read-then-create of secrets.enc.key. Unguarded, two
// processes writing different entries lost one of them — the daemon's
// refresher rotating a token while an operator runs `agenthub secret set` is
// the shape that reached it — and two processes generating a dev key at once
// left an enc file neither could open. multiproc_test.go reproduces both
// against a build with the lock removed.
//
// Reads do NOT take it, deliberately: writers publish by rename, so a reader
// sees one whole version or the next, and Get sits on the hot path of every
// ${SECRET_X} expansion. Neither does the credentials.rev announcement, for
// the reason announce.go gives — a hint does not earn a cross-process lock
// on the token-refresh path, and its worst case is one missed notification
// that the next write recovers.
//
// oauthflow's per-server <server>.refresh.lock (docs/status/oauth.md) is a
// different lock for a different job: it serializes REFRESHES of one server,
// upstream of the write that lands here.
//
// Tests never touch the real OS keychain: the keyring sits behind the
// Backend interface with a fake injected everywhere. Real-backend smoke
// tests run only under AGENTHUB_TEST_REAL_KEYRING=1.
package secrets
