package merge

import (
	"strings"
	"testing"
)

func TestThree(t *testing.T) {
	base := []byte("a\nb\nc\nd\ne\n")
	local := []byte("a\nB-local\nc\nd\ne\n")
	remote := []byte("a\nb\nc\nd\nE-remote\n")
	out, conflicts, err := Three(local, base, remote)
	if err != nil || conflicts || string(out) != "a\nB-local\nc\nd\nE-remote\n" {
		t.Fatalf("clean merge: %q %v %v", out, conflicts, err)
	}

	remote = []byte("a\nB-remote\nc\nd\ne\n")
	out, conflicts, err = Three(local, base, remote)
	if err != nil || !conflicts || !HasMarkers(out) || !strings.Contains(string(out), "<<<<<<< local") {
		t.Fatalf("conflict merge: %q %v %v", out, conflicts, err)
	}

	// No base: identical parts merge, differing parts conflict.
	out, conflicts, err = Three([]byte("x\n"), nil, []byte("x\n"))
	if err != nil || conflicts || string(out) != "x\n" {
		t.Fatalf("no base: %q %v %v", out, conflicts, err)
	}
}

func TestHasMarkers(t *testing.T) {
	if HasMarkers([]byte("a\n=======\nb\n")) {
		t.Fatal("separator alone is not a conflict")
	}
	if !HasMarkers([]byte("<<<<<<< local\na\n=======\nb\n>>>>>>> remote\n")) {
		t.Fatal("markers not detected")
	}
}
