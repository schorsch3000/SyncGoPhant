package syncer_test

import (
	"context"
	"strings"
	"testing"

	"github.com/schorsch3000/SyncGoPhant/internal/plan"
	"github.com/schorsch3000/SyncGoPhant/internal/remote"
	"github.com/schorsch3000/SyncGoPhant/internal/syncer"
)

func (e *env) runWith(dir plan.Direction, st syncer.Strategy, force bool) *syncer.Report {
	e.t.Helper()
	s := e.syncer()
	ctx := context.Background()
	an, err := s.Analyze(ctx, nil)
	if err != nil {
		e.t.Fatal(err)
	}
	rep, err := s.Execute(ctx, an.Plan.ForDirection(dir), syncer.Options{Yes: true, Direction: dir, Strategy: st, ForceMarkers: force})
	if err != nil {
		e.t.Fatal(err)
	}
	return rep
}

// conflictEnv creates a synced file f.txt and then changes it on both sides.
func conflictEnv(t *testing.T, base, local, remoteContent string) *env {
	e := setup(t, "")
	write(t, e.remote, "f.txt", base)
	e.run(plan.Down)
	write(t, e.local, "f.txt", local)
	write(t, e.remote, "f.txt", remoteContent)
	return e
}

func TestResolveMineTheirs(t *testing.T) {
	e := conflictEnv(t, "base\n", "local\n", "remote\n")
	if rep := e.runWith(plan.Both, syncer.Mine, false); rep.Failed() {
		t.Fatalf("mine: %v", rep.Problems)
	}
	if read(e.remote, "f.txt") != "local\n" || len(e.status()) != 0 {
		t.Fatalf("mine: remote %q, status %v", read(e.remote, "f.txt"), e.status())
	}

	e = conflictEnv(t, "base\n", "local\n", "remote\n")
	if rep := e.runWith(plan.Both, syncer.Theirs, false); rep.Failed() {
		t.Fatalf("theirs: %v", rep.Problems)
	}
	if read(e.local, "f.txt") != "remote\n" || len(e.status()) != 0 {
		t.Fatal("theirs failed")
	}
	// The replaced local version is in the history.
	if !strings.Contains(globOne(t, e.local, ".sgp/history/*/f.txt"), "local") {
		t.Fatal("local version not kept")
	}
}

func TestResolveDeleteVsModify(t *testing.T) {
	// Deleted locally, modified remotely: mine deletes remote.
	e := setup(t, "")
	write(t, e.remote, "f.txt", "v1")
	e.run(plan.Down)
	removeFile(t, e.local, "f.txt")
	write(t, e.remote, "f.txt", "v2")
	e.runWith(plan.Both, syncer.Mine, false)
	if exists(e.remote, "f.txt") {
		t.Fatal("mine should delete remote")
	}
	// Modified locally, deleted remotely: theirs deletes local.
	write(t, e.remote, "g.txt", "v1")
	e.run(plan.Down)
	write(t, e.local, "g.txt", "v2")
	removeFile(t, e.remote, "g.txt")
	e.runWith(plan.Both, syncer.Theirs, false)
	if exists(e.local, "g.txt") || len(e.status()) != 0 {
		t.Fatalf("theirs should delete local: %v", e.status())
	}
}

func TestMergeClean(t *testing.T) {
	e := conflictEnv(t, "a\nb\nc\nd\ne\n", "a\nB\nc\nd\ne\n", "a\nb\nc\nd\nE\n")
	if rep := e.runWith(plan.Both, syncer.Merge, false); rep.Failed() {
		t.Fatalf("merge: %v", rep.Problems)
	}
	want := "a\nB\nc\nd\nE\n"
	if read(e.local, "f.txt") != want || read(e.remote, "f.txt") != want || len(e.status()) != 0 {
		t.Fatalf("merge result local %q remote %q status %v", read(e.local, "f.txt"), read(e.remote, "f.txt"), e.status())
	}
}

func TestMergeConflictMarkersBlockPush(t *testing.T) {
	e := conflictEnv(t, "a\n", "local\n", "remote\n")
	rep := e.runWith(plan.Both, syncer.Merge, false)
	if !rep.Failed() || !strings.Contains(read(e.local, "f.txt"), "<<<<<<< local") {
		t.Fatalf("expected markers: %q %v", read(e.local, "f.txt"), rep.Problems)
	}
	if read(e.remote, "f.txt") != "remote\n" {
		t.Fatal("remote must stay untouched")
	}
	// Now a plain local change on top of the remote base: push refuses markers.
	if st := e.status(); st["f.txt"] != "push" {
		t.Fatalf("status after merge: %v", st)
	}
	rep = e.runWith(plan.Up, syncer.Ask, false)
	if !strings.Contains(strings.Join(rep.Problems, "\n"), "conflict markers") || read(e.remote, "f.txt") != "remote\n" {
		t.Fatalf("marker guard: %v", rep.Problems)
	}
	write(t, e.local, "f.txt", "resolved\n")
	if rep := e.runWith(plan.Up, syncer.Ask, false); rep.Failed() || read(e.remote, "f.txt") != "resolved\n" {
		t.Fatalf("push after resolving: %v", rep.Problems)
	}
}

func TestKeepMineOnPull(t *testing.T) {
	e := conflictEnv(t, "base\n", "local\n", "remote\n")
	e.runWith(plan.Down, syncer.Mine, false)
	if read(e.local, "f.txt") != "local\n" || read(e.remote, "f.txt") != "remote\n" {
		t.Fatal("pull with mine must not upload or overwrite")
	}
	if st := e.status(); st["f.txt"] != "push" {
		t.Fatalf("kept file should be pending push: %v", st)
	}
}

func TestTheirsNotOnPush(t *testing.T) {
	e := conflictEnv(t, "base\n", "local\n", "remote\n")
	rep := e.runWith(plan.Up, syncer.Theirs, false)
	if !rep.Failed() || read(e.local, "f.txt") != "local\n" {
		t.Fatalf("theirs on push: %v", rep.Problems)
	}
}

func TestTrashAndRestore(t *testing.T) {
	e := conflictEnv(t, "base\n", "local\n", "remote\n")
	e.runWith(plan.Both, syncer.Mine, false) // overwrites "remote\n" on the server
	s := e.syncer()
	var entries []remote.TrashEntry
	if err := s.C.TrashList(context.Background(), "", func(te remote.TrashEntry) error {
		entries = append(entries, te)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Path != "f.txt" {
		t.Fatalf("trash: %+v", entries)
	}
	data, err := s.C.TrashGet(context.Background(), entries[0].ID, "f.txt")
	if err != nil || string(data) != "remote\n" {
		t.Fatalf("trash get: %q %v", data, err)
	}
	if err := s.RestoreLocal("f.txt", data); err != nil {
		t.Fatal(err)
	}
	if read(e.local, "f.txt") != "remote\n" || e.status()["f.txt"] != "push" {
		t.Fatal("restore")
	}
}
