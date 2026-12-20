package syncer

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"

	"github.com/schorsch3000/SyncGoPhant/internal/project"
	"github.com/schorsch3000/SyncGoPhant/internal/remote/remotetest"
)

func TestBrokenHelperUpdateIsRolledBack(t *testing.T) {
	srv := remotetest.Start(t)
	local := t.TempDir()
	os.MkdirAll(filepath.Join(local, ".sgp"), 0o755)
	os.WriteFile(filepath.Join(local, ".sgp", "config.yaml"), []byte("remote:\n  url: "+srv.URL+"\n  key_id: k1\nhelper:\n  data_dir: .sgp-data-test\n  allow_http: true\n"), 0o644)
	os.WriteFile(filepath.Join(local, ".sgp", "secret"), []byte(base64.StdEncoding.EncodeToString(srv.Secret)), 0o600)
	p, err := project.Load(local)
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(filepath.Join(srv.Root, "sgp.php"))
	err = s.installHelper(context.Background(), []byte("<?php syntax error here"), s.C.Secret, false)
	if err == nil {
		t.Fatal("broken helper accepted")
	}
	after, _ := os.ReadFile(filepath.Join(srv.Root, "sgp.php"))
	if string(before) != string(after) {
		t.Fatal("helper changed despite failed self-test")
	}
	if staged, _ := filepath.Glob(filepath.Join(srv.Root, "sgp.new-*.php")); len(staged) != 0 {
		t.Fatalf("staged file left: %v", staged)
	}
	if _, err := s.C.Info(context.Background()); err != nil {
		t.Fatalf("helper broken after rollback: %v", err)
	}
}
