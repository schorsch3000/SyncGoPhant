package syncer_test

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/schorsch3000/SyncGoPhant/internal/helper"
	"github.com/schorsch3000/SyncGoPhant/internal/plan"
	"github.com/schorsch3000/SyncGoPhant/internal/remote"
	"github.com/schorsch3000/SyncGoPhant/internal/syncer"
)

// setHelper replaces the server's helper with src rendered for the test key.
func (e *env) setHelper(src string) {
	e.t.Helper()
	out, err := helper.RenderFrom(src, helper.Options{
		Keys:      map[string]string{"k1": base64.StdEncoding.EncodeToString(e.srv.Secret)},
		DataDir:   ".sgp-data-test",
		AllowHTTP: true,
	})
	if err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.srv.Root, "sgp.php"), []byte(out), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

// fakeVersion is the current helper claiming another version.
func fakeVersion(t *testing.T, v string) string {
	src, err := helper.Render(helper.Options{Keys: map[string]string{"x": "eA=="}, DataDir: "d"})
	if err != nil {
		t.Fatal(err)
	}
	old := "public const VERSION = '" + helper.Version + "';"
	if !strings.Contains(src, old) {
		t.Fatal("version constant not found")
	}
	return strings.Replace(src, old, "public const VERSION = '"+v+"';", 1)
}

func analyzeErr(e *env) error {
	_, err := e.syncer().Analyze(context.Background(), nil)
	return err
}

func TestVersionMismatchRefused(t *testing.T) {
	e := setup(t, "")
	write(t, e.remote, "a.txt", "a")
	e.run(plan.Both) // in sync, info cached

	// Older helper. With the old info still cached, the helper refuses;
	// with fresh info, the client does.
	e.setHelper(fakeVersion(t, "0.3.9"))
	if err := analyzeErr(e); !errors.As(err, new(*syncer.VersionError)) || !strings.Contains(err.Error(), "run sgp helper update") {
		t.Fatalf("older helper, cached info: %v", err)
	}
	os.Remove(filepath.Join(e.local, ".sgp", "server.json"))
	var ve *syncer.VersionError
	if err := analyzeErr(e); !errors.As(err, &ve) || !strings.Contains(err.Error(), "run sgp helper update") {
		t.Fatalf("older helper: %v", err)
	}
	// Also refused by the helper itself, for clients that don't check.
	c := e.srv.Client("site")
	c.Version = "0.3.0"
	if err := c.Manifest(context.Background(), remote.ManifestOptions{}, func(remote.Entry) error { return nil }); err == nil || !strings.Contains(err.Error(), "update sgp") {
		t.Fatalf("helper side, older client: %v", err)
	}
	// helper update works across versions.
	if err := e.syncer().UpdateHelper(context.Background(), false); err != nil {
		t.Fatalf("update: %v", err)
	}
	if err := analyzeErr(e); err != nil {
		t.Fatalf("after update: %v", err)
	}

	// Newer helper: client must be updated; helper update refuses to downgrade.
	e.setHelper(fakeVersion(t, "9.0.0"))
	if err := analyzeErr(e); !errors.As(err, &ve) || !strings.Contains(err.Error(), "update sgp") {
		t.Fatalf("newer helper: %v", err)
	}
	if err := e.syncer().UpdateHelper(context.Background(), false); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Fatalf("downgrade not refused: %v", err)
	}
	if err := e.syncer().UpdateHelper(context.Background(), true); err != nil {
		t.Fatalf("forced downgrade: %v", err)
	}
	if err := analyzeErr(e); err != nil {
		t.Fatalf("after downgrade: %v", err)
	}
}

func TestHelperRefusesUnversionedClient(t *testing.T) {
	e := setup(t, "")
	c := e.srv.Client("site")
	c.Version = ""
	err := c.Manifest(context.Background(), remote.ManifestOptions{}, func(remote.Entry) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "before 0.4.0") {
		t.Fatalf("unversioned client: %v", err)
	}
	// An older sgp can't downgrade the helper through self_update either.
	c.Version = "0.3.5"
	if _, err := c.SelfStage(context.Background(), 1, []byte("<?php"), false); err == nil || !strings.Contains(err.Error(), "older") {
		t.Fatalf("helper-side downgrade guard: %v", err)
	}
}

// Released helpers are still replaced, in the update protocol they speak.
// Add the helper of every release here.
func TestUpdateFromReleasedHelper(t *testing.T) {
	for _, v := range []string{"0.3.0", "0.4.0", "0.5.0"} {
		t.Run(v, func(t *testing.T) {
			e := setup(t, "")
			old, err := os.ReadFile("testdata/sgp-" + v + ".php")
			if err != nil {
				t.Fatal(err)
			}
			e.setHelper(string(old))
			if err := analyzeErr(e); err == nil || !strings.Contains(err.Error(), "helper "+v) {
				t.Fatalf("%s helper not refused: %v", v, err)
			}
			if err := e.syncer().UpdateHelper(context.Background(), false); err != nil {
				t.Fatalf("update from %s: %v", v, err)
			}
			if err := analyzeErr(e); err != nil {
				t.Fatalf("after update: %v", err)
			}
		})
	}
}
