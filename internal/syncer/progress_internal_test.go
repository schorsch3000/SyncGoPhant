package syncer

import (
	"testing"
	"time"
)

func TestProgressFraction(t *testing.T) {
	if f := progressFraction(0, 0, 10, 0); f != 0 {
		t.Fatalf("start: %v", f)
	}
	if f := progressFraction(5, 0, 10, 0); f != 0.5 {
		t.Fatalf("half the empty files: %v", f)
	}
	// One big file done, the small ones still pending: mostly done.
	if f := progressFraction(1, 100<<20, 101, 100<<20+100*1024); f < 0.9 {
		t.Fatalf("big file done: %v", f)
	}
	if f := progressFraction(10, 10, 10, 5); f != 1 {
		t.Fatalf("capped: %v", f)
	}
}

func TestFormatETA(t *testing.T) {
	for d, want := range map[time.Duration]string{
		1500 * time.Millisecond:                     "2s",
		3*time.Minute + 7*time.Second:               "3m07s",
		2*time.Hour + 5*time.Minute + 3*time.Second: "2h05m",
	} {
		if got := formatETA(d); got != want {
			t.Errorf("%v: got %q want %q", d, got, want)
		}
	}
}
