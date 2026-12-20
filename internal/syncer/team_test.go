package syncer_test

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/schorsch3000/SyncGoPhant/internal/plan"
	"github.com/schorsch3000/SyncGoPhant/internal/syncer"
)

func TestHelperUpdateAndRotateKey(t *testing.T) {
	e := setup(t, "")
	ctx := context.Background()
	s := e.syncer()
	if err := s.UpdateHelper(ctx, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(e.srv.Root, "sgp.php.bak")); err != nil {
		t.Fatal("no backup of the old helper")
	}
	staged, _ := filepath.Glob(filepath.Join(e.srv.Root, "sgp.new-*.php"))
	if len(staged) != 0 {
		t.Fatalf("staged helper left behind: %v", staged)
	}

	oldSecret := s.C.Secret
	if err := s.RotateKey(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.C.With("", "", oldSecret).Info(ctx); err == nil {
		t.Fatal("old secret still accepted")
	}
	// A fresh syncer reads the new secret from .sgp/secret.
	if _, err := e.syncer().C.Info(ctx); err != nil {
		t.Fatalf("new secret not working: %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.local, ".sgp", "secret.new")); err == nil {
		t.Fatal("secret.new left behind")
	}
}

// second creates another working copy for user id on the same server.
func (e *env) second(t *testing.T, id string) *env {
	s := e.syncer()
	raw := []byte("another-secret-another-secret-32")
	if _, err := s.C.Key(context.Background(), "add", id, base64.StdEncoding.EncodeToString(raw), false); err != nil {
		t.Fatal(err)
	}
	local := t.TempDir()
	os.MkdirAll(filepath.Join(local, ".sgp"), 0o755)
	cfg, _ := os.ReadFile(filepath.Join(e.local, ".sgp", "config.yaml"))
	os.WriteFile(filepath.Join(local, ".sgp", "config.yaml"), []byte(strings.Replace(string(cfg), "key_id: k1", "key_id: "+id, 1)), 0o644)
	os.WriteFile(filepath.Join(local, ".sgp", "secret"), []byte(base64.StdEncoding.EncodeToString(raw)), 0o600)
	return &env{t: t, srv: e.srv, local: local, remote: e.remote}
}

func TestUsersJournalAndLocks(t *testing.T) {
	e := setup(t, "")
	write(t, e.remote, "a.php", "<?php // 1")
	e.run(plan.Down)
	bob := e.second(t, "bob")
	bob.run(plan.Down)

	// Bob changes a file: the journal names him in our status.
	write(t, bob.local, "a.php", "<?php // bob")
	bob.run(plan.Up)
	s := e.syncer()
	s.Annotate = true
	an, err := s.Analyze(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(an.Plan.Actions) != 1 || !strings.Contains(an.Plan.Actions[0].Reason, "by bob") {
		t.Fatalf("annotation: %+v", an.Plan.Actions)
	}
	e.run(plan.Down)

	// Bob locks the file: our push is held, --ignore-locks overrides.
	if res, err := bob.syncer().C.SetLocks(context.Background(), []string{"a.php"}, false, false, "refactoring"); err != nil || res[0].Status != "ok" {
		t.Fatalf("lock: %+v %v", res, err)
	}
	write(t, e.local, "a.php", "<?php // mine")
	rep, _ := e.run(plan.Up)
	if read(e.remote, "a.php") != "<?php // bob" || len(rep.Problems) != 1 || !strings.Contains(rep.Problems[0], "locked by bob") {
		t.Fatalf("lock not enforced: %v", rep.Problems)
	}
	// We can't unlock bob's lock without force.
	if res, _ := e.syncer().C.SetLocks(context.Background(), []string{"a.php"}, true, false, ""); res[0].Status != "locked" {
		t.Fatalf("unlock of other's lock: %+v", res)
	}
	s = e.syncer()
	an, _ = s.Analyze(context.Background(), nil)
	rep, err = s.Execute(context.Background(), an.Plan, syncer.Options{Yes: true, IgnoreLocks: true})
	if err != nil || rep.Failed() || read(e.remote, "a.php") != "<?php // mine" {
		t.Fatalf("ignore-locks: %v %v", err, rep.Problems)
	}

	// Journal lists both users.
	j, err := e.syncer().C.Journal(context.Background(), 0, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	users := map[string]bool{}
	for _, x := range j {
		users[x.User] = true
	}
	if !users["bob"] || !users["k1"] {
		t.Fatalf("journal users: %v", users)
	}

	// Revoked keys stop working.
	if _, err := e.syncer().C.Key(context.Background(), "remove", "bob", "", false); err != nil {
		t.Fatal(err)
	}
	if _, err := bob.syncer().C.Info(context.Background()); err == nil {
		t.Fatal("revoked key still works")
	}
}

func TestPlanApply(t *testing.T) {
	e := setup(t, "")
	write(t, e.remote, "a.txt", "a1")
	write(t, e.remote, "b.txt", "b1")
	e.run(plan.Down)
	write(t, e.local, "a.txt", "a2")
	write(t, e.local, "b.txt", "b2")

	s := e.syncer()
	ctx := context.Background()
	an, _ := s.Analyze(ctx, nil)
	file := filepath.Join(t.TempDir(), "plan.json")
	if err := s.SavePlan(an.Plan, file); err != nil {
		t.Fatal(err)
	}
	write(t, e.local, "b.txt", "b3")          // changed after planning: must be skipped
	write(t, e.local, "c.txt", "not planned") // new after planning: must be ignored

	s = e.syncer()
	sp, err := s.LoadPlan(file)
	if err != nil {
		t.Fatal(err)
	}
	an, _ = s.Analyze(ctx, sp.Scope())
	pl, stale := sp.Match(an.Plan)
	if len(stale) != 1 || stale[0].Path != "b.txt" {
		t.Fatalf("stale: %+v", stale)
	}
	if _, err := s.Execute(ctx, pl, syncer.Options{Yes: true}); err != nil {
		t.Fatal(err)
	}
	if read(e.remote, "a.txt") != "a2" || read(e.remote, "b.txt") != "b1" || exists(e.remote, "c.txt") {
		t.Fatalf("apply: a=%q b=%q c=%v", read(e.remote, "a.txt"), read(e.remote, "b.txt"), exists(e.remote, "c.txt"))
	}
}
