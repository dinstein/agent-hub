package shaping

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// The entry bound alone let every cursor hold a whole result, so a gateway
// whose client hit the budget 64 times kept 64 full results alive — up to
// about 1GB at the protocol's 16MB frame limit. The byte bound holds however
// many entries that takes, evicting oldest first.
func TestMemStoreByteBoundEvictsOldest(t *testing.T) {
	const bound = 1000
	s := NewMemStoreLimits(64, bound)
	s.Clock = func() time.Time { return goldenNow }
	for i := 1; i <= 10; i++ {
		id := fmt.Sprintf("rc-%06d", i)
		if err := s.Put(t.Context(), fileEntry(id, goldenOwner, goldenNow, time.Hour, strings.Repeat("x", 300))); err != nil {
			t.Fatal(err)
		}
		if got := s.Bytes(); got > bound {
			t.Fatalf("after %d puts the store holds %d bytes, over its %d bound", i, got, bound)
		}
	}
	if s.Len() != 3 || s.Bytes() != 900 {
		t.Fatalf("len = %d, bytes = %d; want the 3 newest, 900 bytes", s.Len(), s.Bytes())
	}
	for i := 1; i <= 7; i++ {
		if _, err := s.Get(t.Context(), goldenOwner, fmt.Sprintf("rc-%06d", i)); !errors.Is(err, ErrNotFound) {
			t.Errorf("rc-%06d should have been evicted", i)
		}
	}
	for i := 8; i <= 10; i++ {
		if _, err := s.Get(t.Context(), goldenOwner, fmt.Sprintf("rc-%06d", i)); err != nil {
			t.Errorf("rc-%06d should have been kept: %v", i, err)
		}
	}
}

func TestMemStoreDefaultByteBound(t *testing.T) {
	s := NewMemStore(0)
	s.Clock = func() time.Time { return goldenNow }
	big := strings.Repeat("x", 6<<20)
	for i := 1; i <= 5; i++ {
		if err := s.Put(t.Context(), fileEntry(fmt.Sprintf("rc-%06d", i), goldenOwner, goldenNow, time.Hour, big)); err != nil {
			t.Fatal(err)
		}
	}
	// Summed through Get so the check reads what a client could still
	// fetch, not the store's own tally of it.
	held := 0
	for i := 1; i <= 5; i++ {
		if e, err := s.Get(t.Context(), goldenOwner, fmt.Sprintf("rc-%06d", i)); err == nil {
			held += len(e.Full)
		}
	}
	if held > 16<<20 {
		t.Fatalf("store holds %d bytes, over the 16MB default", held)
	}
	if s.Len() != 2 {
		t.Fatalf("len = %d, want the 2 newest 6MB entries", s.Len())
	}
}

// An entry that cannot fit even alone is refused, so the bound is never
// exceeded; the gateway then delivers the whole result.
func TestMemStoreRefusesAnEntryOverTheByteBound(t *testing.T) {
	s := NewMemStoreLimits(0, 100)
	s.Clock = func() time.Time { return goldenNow }
	if err := s.Put(t.Context(), fileEntry("rc-000001", goldenOwner, goldenNow, time.Hour, "keep")); err != nil {
		t.Fatal(err)
	}
	err := s.Put(t.Context(), fileEntry("rc-000002", goldenOwner, goldenNow, time.Hour, strings.Repeat("x", 101)))
	if !errors.Is(err, ErrEntryTooLarge) {
		t.Fatalf("Put of an oversized entry err = %v, want ErrEntryTooLarge", err)
	}
	if s.Len() != 1 || s.Bytes() != 4 {
		t.Fatalf("a refused Put disturbed the store: len = %d, bytes = %d", s.Len(), s.Bytes())
	}
}

// Replacing an id must not count its old payload twice.
func TestMemStoreReplaceAccountsBytesOnce(t *testing.T) {
	s := NewMemStoreLimits(0, 100)
	s.Clock = func() time.Time { return goldenNow }
	for _, full := range []string{strings.Repeat("a", 80), strings.Repeat("b", 90)} {
		if err := s.Put(t.Context(), fileEntry("rc-000001", goldenOwner, goldenNow, time.Hour, full)); err != nil {
			t.Fatal(err)
		}
	}
	if s.Len() != 1 || s.Bytes() != 90 {
		t.Fatalf("len = %d, bytes = %d; want 1 entry of 90 bytes", s.Len(), s.Bytes())
	}
}

// Get only hides an expired entry and nothing runs Sweep on a MemStore, so
// before Put swept, an expired cursor's whole result stayed resident until
// enough newer cursors pushed it out.
func TestMemStorePutSweepsExpiredEntries(t *testing.T) {
	now := goldenNow
	s := NewMemStore(0)
	s.Clock = func() time.Time { return now }
	if err := s.Put(t.Context(), fileEntry("rc-000001", goldenOwner, goldenNow, time.Minute, strings.Repeat("x", 1000))); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(t.Context(), fileEntry("rc-000002", goldenOwner, goldenNow, time.Hour, "live")); err != nil {
		t.Fatal(err)
	}
	now = goldenNow.Add(30 * time.Minute)
	if err := s.Put(t.Context(), fileEntry("rc-000003", goldenOwner, now, time.Hour, "new")); err != nil {
		t.Fatal(err)
	}
	if s.Len() != 2 {
		t.Fatalf("len = %d, want 2: the expired entry is still resident", s.Len())
	}
	n, err := s.Sweep(t.Context(), now)
	if err != nil || n != 0 {
		t.Fatalf("Sweep after Put found %d more expired (err %v)", n, err)
	}
}
