package syncer_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/schorsch3000/SyncGoPhant/internal/plan"
	"github.com/schorsch3000/SyncGoPhant/internal/syncer"
)

func TestModes(t *testing.T) {
	e := setup(t, `rules:
  - path: uploads/
    mode: pull-only
  - path: dist/**
    mode: push-only
  - path: tmp/
    mode: ignore
`)
	write(t, e.remote, "uploads/a.jpg", "r1")
	write(t, e.remote, "dist/app.js", "r1")
	write(t, e.remote, "tmp/x", "r1")
	write(t, e.local, "dist/app.js", "l1")     // added both: push-only, local wins
	write(t, e.local, "uploads/a.jpg", "l1")   // added both: pull-only, remote wins
	write(t, e.local, "uploads/mine.jpg", "l") // local only in pull-only: held
	e.run(plan.Both)
	if read(e.local, "uploads/a.jpg") != "r1" || read(e.remote, "dist/app.js") != "l1" {
		t.Fatalf("modes: local uploads %q, remote dist %q", read(e.local, "uploads/a.jpg"), read(e.remote, "dist/app.js"))
	}
	if exists(e.remote, "uploads/mine.jpg") || exists(e.local, "tmp/x") {
		t.Fatal("held or ignored path transferred")
	}
	write(t, e.remote, "dist/app.js", "r2") // remote change in push-only: held
	st := e.status()
	if st["uploads/mine.jpg"] != "hold" || st["dist/app.js"] != "hold" {
		t.Fatalf("status: %v", st)
	}
}

func TestRemoteLint(t *testing.T) {
	e := setup(t, "")
	write(t, e.local, "ok.php", "<?php echo 1;")
	write(t, e.local, "bad.php", "<?php echo 1")
	write(t, e.local, "bad.txt", "<?php echo 1") // not linted
	rep, _ := e.run(plan.Up)
	if exists(e.remote, "bad.php") || !exists(e.remote, "ok.php") || !exists(e.remote, "bad.txt") {
		t.Fatal("lint result wrong")
	}
	if len(rep.Problems) != 1 || !strings.Contains(rep.Problems[0], "syntax error") {
		t.Fatalf("problems: %v", rep.Problems)
	}
}

func TestMultipartMode(t *testing.T) {
	e := setup(t, "transfer:\n  request_mode: multipart\n")
	write(t, e.local, "a.txt", "hello")
	if rep, _ := e.run(plan.Up); rep.Failed() || read(e.remote, "a.txt") != "hello" {
		t.Fatalf("multipart push: %v", rep.Problems)
	}
	write(t, e.remote, "b.txt", "world")
	if rep, _ := e.run(plan.Down); rep.Failed() || read(e.local, "b.txt") != "world" {
		t.Fatalf("multipart pull: %v", rep.Problems)
	}
}

func TestResumeLargeDownload(t *testing.T) {
	e := setup(t, "transfer:\n  batch_bytes: 256KB\n")
	big := make([]byte, 1<<20)
	rand.Read(big)
	os.WriteFile(filepath.Join(e.remote, "big.bin"), big, 0o644)
	// Simulate an interrupted earlier download: the first 300KB are there.
	sum := sha1.Sum(big)
	id := sha1.Sum([]byte("big.bin\x00" + hex.EncodeToString(sum[:])))
	os.MkdirAll(filepath.Join(e.local, ".sgp", "tmp"), 0o755)
	part := filepath.Join(e.local, ".sgp", "tmp", "partial-"+hex.EncodeToString(id[:10]))
	os.WriteFile(part, big[:300<<10], 0o644)
	if rep, _ := e.run(plan.Down); rep.Failed() {
		t.Fatalf("pull: %v", rep.Problems)
	}
	got, _ := os.ReadFile(filepath.Join(e.local, "big.bin"))
	if !bytes.Equal(got, big) {
		t.Fatal("resumed content mismatch")
	}
	if _, err := os.Stat(part); err == nil {
		t.Fatal("partial file left behind")
	}
}

// A proxy that rejects request bodies above a limit with 413, like a web
// server or CDN in front of PHP.
func TestUploadSplitsOn413(t *testing.T) {
	e := setup(t, "")
	target, _ := url.Parse(e.srv.URL)
	rp := httputil.NewSingleHostReverseProxy(target)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > 600<<10 {
			http.Error(w, "Request Entity Too Large", http.StatusRequestEntityTooLarge)
			return
		}
		r.URL.Path = target.Path
		rp.ServeHTTP(w, r)
	}))
	defer proxy.Close()
	cfgPath := filepath.Join(e.local, ".sgp", "config.yaml")
	cfg, _ := os.ReadFile(cfgPath)
	os.WriteFile(cfgPath, []byte(strings.Replace(string(cfg), e.srv.URL, proxy.URL, 1)), 0o644)

	files := map[string][]byte{}
	for _, n := range []string{"a", "b", "c", "d"} {
		b := make([]byte, 250<<10)
		rand.Read(b)
		files[n+".bin"] = b
		os.WriteFile(filepath.Join(e.local, n+".bin"), b, 0o644)
	}
	single := make([]byte, 1500<<10) // more than the proxy allows in one request
	rand.Read(single)
	files["single.bin"] = single
	os.WriteFile(filepath.Join(e.local, "single.bin"), single, 0o644)

	s := e.syncer()
	ctx := context.Background()
	an, err := s.Analyze(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	rep, err := s.Execute(ctx, an.Plan, syncer.Options{Yes: true})
	if err != nil || rep.Failed() {
		t.Fatalf("push: %v %v", err, rep.Problems)
	}
	for n, b := range files {
		got, _ := os.ReadFile(filepath.Join(e.remote, n))
		if !bytes.Equal(got, b) {
			t.Fatalf("%s mismatch", n)
		}
	}
	sc, _ := os.ReadFile(filepath.Join(e.local, ".sgp", "server.json"))
	if !strings.Contains(string(sc), "upload_limit") {
		t.Fatal("learned limit not stored")
	}
}
