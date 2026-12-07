package calllog

import (
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"strings"
	"testing"
	"time"
)

// frameWriters counts the goroutines draining a frame queue, process-wide.
func frameWriters(t *testing.T) int {
	t.Helper()
	var b strings.Builder
	if err := pprof.Lookup("goroutine").WriteTo(&b, 2); err != nil {
		t.Fatal(err)
	}
	return strings.Count(b.String(), "calllog.(*frames).run")
}

// Tracing is off by default, so a store usually never sees a frame — and the
// queue it used to make at Open was about 2.3MB of slots plus a goroutine,
// once per gateway process and once per policy change. Not parallel: the
// allocation and goroutine counts are process-wide.
func TestOpenDoesNotStartTheFramePipeline(t *testing.T) {
	const stores = 4
	before := frameWriters(t)
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	opened := make([]*Store, 0, stores)
	for i := 0; i < stores; i++ {
		s, err := Open(Options{Root: filepath.Join(t.TempDir(), "calls")})
		if err != nil {
			t.Fatal(err)
		}
		opened = append(opened, s)
	}
	runtime.ReadMemStats(&m1)
	t.Cleanup(func() {
		for _, s := range opened {
			_ = s.Close()
		}
	})

	// One queue is 4096 slots of a few hundred bytes each; four stores
	// that made theirs would allocate several MB here.
	if got := m1.TotalAlloc - m0.TotalAlloc; got > 1<<20 {
		t.Errorf("opening %d stores allocated %d bytes; the frame queue is being made up front", stores, got)
	}
	if got := frameWriters(t); got != before {
		t.Errorf("frame writers went from %d to %d with no frame appended", before, got)
	}
	for _, s := range opened {
		if s.frames.ch != nil {
			t.Fatal("a store with no frames has a frame queue")
		}
	}
	if c := opened[0].FrameCounters(); c != (FrameCounters{}) {
		t.Errorf("counters = %+v", c)
	}
	opened[0].Sync() // nothing queued: must return, not block
}

// The first frame starts the pipeline, and everything after behaves exactly
// as it did when the pipeline started at Open.
func TestFirstFrameStartsThePipeline(t *testing.T) {
	root := filepath.Join(t.TempDir(), "calls")
	s, err := Open(Options{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	s.AppendFrame(Event{Kind: EventSent, CallID: "c1", Server: "srv"}, []byte(`{}`), false)
	if s.frames.ch == nil || cap(s.frames.ch) != frameQueueDepth {
		t.Fatal("the first frame did not start a full-depth queue")
	}
	s.AppendFrame(Event{Kind: EventRecv, CallID: "c1", Server: "srv"}, []byte(`{}`), false)
	s.Sync()
	if c := s.FrameCounters(); c.Written != 2 || c.Dropped != 0 || c.Failed != 0 {
		t.Fatalf("counters = %+v", c)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	n := 0
	if _, err := ScanFramesSince(root, time.Time{}, func(Event) error { n++; return nil }); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("frames read back = %d, want 2", n)
	}
}

// A store that closes before its first frame must not start a pipeline after
// the fact: the frame is dropped and counted, as it is on any closed store.
func TestFrameAfterCloseOnAnUnstartedStoreIsDropped(t *testing.T) {
	s, err := Open(Options{Root: filepath.Join(t.TempDir(), "calls")})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s.AppendFrame(Event{Kind: EventSent, CallID: "late"}, nil, false)
	if s.frames.ch != nil {
		t.Fatal("a closed store started a frame pipeline")
	}
	if c := s.FrameCounters(); c.Dropped != 1 || c.Written != 0 {
		t.Fatalf("counters = %+v", c)
	}
}
