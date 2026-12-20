package syncer_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/schorsch3000/SyncGoPhant/internal/plan"
)

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func waitFor(t *testing.T, what string, log *syncBuffer, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s; log:\n%s", what, log.String())
}

func TestWatch(t *testing.T) {
	e := setup(t, "")
	write(t, e.remote, "a.txt", "a1\n")
	write(t, e.remote, "m.txt", "1\n2\n3\n4\n5\n")
	write(t, e.remote, "c.txt", "base\n")
	write(t, e.remote, "gone.txt", "x\n")
	e.run(plan.Down)

	s := e.syncer()
	log := &syncBuffer{}
	s.Out, s.Err = log, log
	o := s.WatchDefaults()
	o.Debounce, o.Poll, o.Notify, o.Yes = 100*time.Millisecond, 300*time.Millisecond, false, true
	ready := make(chan struct{})
	o.Ready = func() { close(ready) }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- s.Watch(ctx, o) }()
	defer func() {
		cancel()
		<-done
	}()
	<-ready

	// Local edit is uploaded.
	write(t, e.local, "a.txt", "a2\n")
	waitFor(t, "upload", log, func() bool { return read(e.remote, "a.txt") == "a2\n" })

	// Remote edit is pulled by the poller.
	write(t, e.remote, "a.txt", "a3\n")
	waitFor(t, "pull", log, func() bool { return read(e.local, "a.txt") == "a3\n" })

	// New directory with a file.
	os.MkdirAll(filepath.Join(e.local, "newdir", "sub"), 0o755)
	write(t, e.local, "newdir/sub/n.txt", "n\n")
	waitFor(t, "new dir upload", log, func() bool { return read(e.remote, "newdir/sub/n.txt") == "n\n" })

	// Local delete propagates (with --yes).
	os.Remove(filepath.Join(e.local, "gone.txt"))
	waitFor(t, "delete", log, func() bool { return !exists(e.remote, "gone.txt") })

	// Both sides changed different lines: merged automatically.
	write(t, e.remote, "m.txt", "1\n2\n3\n4\nFIVE\n")
	write(t, e.local, "m.txt", "ONE\n2\n3\n4\n5\n")
	want := "ONE\n2\n3\n4\nFIVE\n"
	waitFor(t, "auto merge", log, func() bool { return read(e.remote, "m.txt") == want && read(e.local, "m.txt") == want })

	// Both sides changed the same line: nothing is overwritten, a warning appears.
	write(t, e.remote, "c.txt", "remote\n")
	write(t, e.local, "c.txt", "local\n")
	waitFor(t, "conflict warning", log, func() bool {
		return strings.Contains(log.String(), "c.txt") && strings.Contains(log.String(), "automatic merge not possible")
	})
	time.Sleep(500 * time.Millisecond)
	if read(e.remote, "c.txt") != "remote\n" || read(e.local, "c.txt") != "local\n" {
		t.Fatalf("conflict was overwritten: local %q remote %q", read(e.local, "c.txt"), read(e.remote, "c.txt"))
	}
	if n := strings.Count(log.String(), "automatic merge not possible"); n != 1 {
		t.Fatalf("conflict warning repeated %d times:\n%s", n, log.String())
	}
}
