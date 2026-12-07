package shaping

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultMemStoreEntries bounds a MemStore's retained cursors. A stdio
// gateway lives as long as its client, so an unbounded cache would grow for
// the whole session; the oldest cursor is evicted instead.
const DefaultMemStoreEntries = 64

// DefaultMemStoreBytes bounds the retained payload bytes of a MemStore. The
// entry bound alone let 64 cursors each hold a whole result — the payload is
// the full linearized text, up to the 16MB protocol read limit — so one
// gateway could keep about 1GB alive for cursors nobody would fetch again.
// It equals that read limit, so any single result a downstream can deliver
// still fits; the oldest cursors make room for it.
const DefaultMemStoreBytes = 16 << 20

// ErrEntryTooLarge is Put's refusal of one entry whose payload alone exceeds
// the store's byte bound. The caller fails open: shapeResult delivers the
// whole result instead of a page whose continuation it cannot keep.
var ErrEntryTooLarge = errors.New("shaping: cursor payload exceeds the store's byte bound")

// MemStore retains cursors in process memory. It is the stdio gateway's
// store: the process IS the session, so cursor lifetime aligns with the
// session by construction and nothing needs to survive a restart.
type MemStore struct {
	// Clock overrides time.Now for expiry checks (test seam). Set it
	// before the store is shared across goroutines.
	Clock func() time.Time

	max      int
	maxBytes int

	seq atomic.Uint64

	mu      sync.RWMutex
	entries map[string]memEntry
	// bytes is the sum of len(Full) over entries.
	bytes int
	// ord is the insertion counter used for eviction ordering. It is
	// separate from seq because Put may store an entry whose id was minted
	// elsewhere (or replaced), and eviction must follow insertion order.
	ord uint64
}

type memEntry struct {
	entry Entry
	ord   uint64
}

// NewMemStore builds an in-memory store holding at most max entries
// (<= 0 selects DefaultMemStoreEntries) and DefaultMemStoreBytes of payload.
func NewMemStore(max int) *MemStore { return NewMemStoreLimits(max, 0) }

// NewMemStoreLimits builds an in-memory store holding at most maxEntries
// entries and maxBytes of payload; a bound <= 0 selects its default.
func NewMemStoreLimits(maxEntries, maxBytes int) *MemStore {
	if maxEntries <= 0 {
		maxEntries = DefaultMemStoreEntries
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMemStoreBytes
	}
	return &MemStore{max: maxEntries, maxBytes: maxBytes, entries: make(map[string]memEntry, maxEntries)}
}

// NextID mints the next cursor id.
func (s *MemStore) NextID() string { return formatID(s.seq.Add(1)) }

// Put retains e. It first drops every entry already expired — Get only
// hides those, and nothing else ever runs Sweep on this store, so without
// this an expired cursor stayed resident until 64 newer ones pushed it out —
// and then evicts the oldest entries until both the entry and byte bounds
// hold. An entry larger than the byte bound on its own is refused with
// ErrEntryTooLarge rather than retained past it.
func (s *MemStore) Put(ctx context.Context, e Entry) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !validID(e.ID) {
		return ErrNotFound
	}
	if len(e.Full) > s.maxBytes {
		return fmt.Errorf("%w: %d > %d bytes", ErrEntryTooLarge, len(e.Full), s.maxBytes)
	}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked(now)
	if old, ok := s.entries[e.ID]; ok {
		s.bytes -= len(old.entry.Full)
	}
	s.ord++
	s.entries[e.ID] = memEntry{entry: e, ord: s.ord}
	s.bytes += len(e.Full)
	for len(s.entries) > s.max || s.bytes > s.maxBytes {
		oldest, found := "", uint64(0)
		for id, me := range s.entries {
			if oldest == "" || me.ord < found {
				oldest, found = id, me.ord
			}
		}
		s.bytes -= len(s.entries[oldest].entry.Full)
		delete(s.entries, oldest)
	}
	return nil
}

// Get returns the entry for (owner, id), or ErrNotFound for every failure
// mode alike (see ErrNotFound).
func (s *MemStore) Get(ctx context.Context, owner Owner, id string) (Entry, error) {
	if err := ctx.Err(); err != nil {
		return Entry{}, err
	}
	if !validID(id) {
		return Entry{}, ErrNotFound
	}
	s.mu.RLock()
	me, ok := s.entries[id]
	s.mu.RUnlock()
	if !ok || !me.entry.ownedBy(owner) || me.entry.Expired(s.now()) {
		return Entry{}, ErrNotFound
	}
	return me.entry, nil
}

func (s *MemStore) now() time.Time {
	if s.Clock != nil {
		return s.Clock()
	}
	return time.Now()
}

// Sweep drops entries expired at now.
func (s *MemStore) Sweep(ctx context.Context, now time.Time) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sweepLocked(now), nil
}

func (s *MemStore) sweepLocked(now time.Time) int {
	n := 0
	for id, me := range s.entries {
		if me.entry.Expired(now) {
			s.bytes -= len(me.entry.Full)
			delete(s.entries, id)
			n++
		}
	}
	return n
}

// Bytes reports the retained payload bytes. Diagnostics and tests only.
func (s *MemStore) Bytes() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.bytes
}

// Len reports the number of retained entries (expired ones included until
// the next Put or Sweep). Diagnostics and tests only.
func (s *MemStore) Len() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.entries)
}
