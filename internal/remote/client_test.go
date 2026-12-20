package remote_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/schorsch3000/SyncGoPhant/internal/remote"
	"github.com/schorsch3000/SyncGoPhant/internal/remote/remotetest"
)

func sha(b []byte) string {
	s := sha1.Sum(b)
	return hex.EncodeToString(s[:])
}

func TestHelperRoundTrip(t *testing.T) {
	srv := remotetest.Start(t)
	c := srv.Client("site")
	ctx := context.Background()

	info, err := c.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.HelperVersion == "" || info.Limits.PostMaxSize == 0 {
		t.Fatalf("info: %+v", info)
	}

	os.MkdirAll(filepath.Join(srv.Root, "site", "a", "empty"), 0o755)
	os.WriteFile(filepath.Join(srv.Root, "site", "a", "x.php"), []byte("<?php echo 1;"), 0o644)
	os.WriteFile(filepath.Join(srv.Root, "outside.txt"), []byte("no"), 0o644)

	list := func(opts remote.ManifestOptions) map[string]remote.Entry {
		m := map[string]remote.Entry{}
		if err := c.Manifest(ctx, opts, func(e remote.Entry) error { m[e.Path] = e; return nil }); err != nil {
			t.Fatal(err)
		}
		return m
	}
	m := list(remote.ManifestOptions{})
	if len(m) != 3 || m["a/x.php"].Hash != sha([]byte("<?php echo 1;")) || m["a/empty"].Type != "d" {
		t.Fatalf("manifest: %+v", m)
	}
	// Shards cover everything exactly once.
	all := map[string]remote.Entry{}
	for i := 0; i < 3; i++ {
		for k, v := range list(remote.ManifestOptions{Shard: i, Shards: 3}) {
			if _, dup := all[k]; dup {
				t.Fatalf("duplicate %s", k)
			}
			all[k] = v
		}
	}
	if len(all) != 3 {
		t.Fatalf("shards: %v", all)
	}
	if got := list(remote.ManifestOptions{Exclude: []string{"a/empty"}}); len(got) != 2 {
		t.Fatalf("exclude: %v", got)
	}

	// Put: new file, CAS update, CAS conflict, long path, binary.
	big := make([]byte, 3<<20)
	rand.Read(big)
	long := strings.Repeat("d", 60) + "/" + strings.Repeat("f", 80) + ".bin"
	res, err := c.Put(ctx, []remote.PutFile{
		{Path: "new/deep/n.txt", Data: []byte("hello"), Expect: remote.ExpectAbsent},
		{Path: "a/x.php", Data: []byte("<?php echo 2;"), Expect: sha([]byte("<?php echo 1;"))},
		{Path: "a/x.php", Data: []byte("<?php echo 3;"), Expect: sha([]byte("<?php echo 1;"))},
		{Path: long, Data: big, Expect: remote.ExpectAbsent},
		{Path: "../escape.txt", Data: []byte("x"), Expect: remote.ExpectAbsent},
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	status := []string{}
	for _, r := range res {
		status = append(status, r.Status)
	}
	if strings.Join(status, ",") != "ok,ok,conflict,ok,error" {
		t.Fatalf("put results: %+v", res)
	}
	if res[2].Current != sha([]byte("<?php echo 2;")) {
		t.Fatalf("conflict current: %+v", res[2])
	}
	if _, err := os.Stat(filepath.Join(srv.Root, "escape.txt")); err == nil {
		t.Fatal("path escaped the root")
	}

	// Get.
	got := map[string][]byte{}
	err = c.Get(ctx, []string{"a/x.php", long, "missing.txt"}, true, func(p string, size, mode int64, r io.Reader) error {
		b, err := io.ReadAll(r)
		got[p] = b
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(got["a/x.php"]) != "<?php echo 2;" || !bytes.Equal(got[long], big) || len(got) != 2 {
		t.Fatalf("get: %d entries", len(got))
	}

	// Chunked upload.
	id := "0123456789abcdef"
	data := make([]byte, 5000)
	rand.Read(data)
	if _, off, err := c.UploadChunk(ctx, id, "chunked.bin", 0, data[:2000], false, "", "", false); err != nil || off != 2000 {
		t.Fatalf("chunk 1: %d %v", off, err)
	}
	if _, _, err := c.UploadChunk(ctx, id, "chunked.bin", 1000, data[2000:], true, sha(data), remote.ExpectAbsent, false); err == nil {
		t.Fatal("offset mismatch not detected")
	} else if he := (*remote.Error)(nil); !errors.As(err, &he) || he.Code != "offset" {
		t.Fatalf("offset error: %v", err)
	}
	r, _, err := c.UploadChunk(ctx, id, "chunked.bin", 2000, data[2000:], true, sha(data), remote.ExpectAbsent, false)
	if err != nil || r == nil || r.Status != "ok" {
		t.Fatalf("chunk final: %+v %v", r, err)
	}
	if b, _ := os.ReadFile(filepath.Join(srv.Root, "site", "chunked.bin")); !bytes.Equal(b, data) {
		t.Fatal("chunked content mismatch")
	}

	// Mkdir and delete.
	if res, err := c.Mkdir(ctx, []string{"made/here"}); err != nil || res[0].Status != "ok" {
		t.Fatalf("mkdir: %+v %v", res, err)
	}
	res, err = c.Delete(ctx, []remote.DeleteItem{
		{Path: "a/x.php", Expect: "wrong"},
		{Path: "new/deep/n.txt", Expect: sha([]byte("hello"))},
		{Path: "a", Dir: true},
		{Path: "a/empty", Dir: true},
		{Path: "gone.txt", Expect: remote.ExpectAny},
	})
	if err != nil {
		t.Fatal(err)
	}
	status = status[:0]
	for _, r := range res {
		status = append(status, r.Status)
	}
	if strings.Join(status, ",") != "conflict,ok,not-empty,ok,missing" {
		t.Fatalf("delete results: %+v", res)
	}

	// The data dir is invisible and its files are guarded.
	m = list(remote.ManifestOptions{})
	keys := []string{}
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if strings.Contains(k, "sgp-data") || strings.Contains(k, "sgp-tmp") {
			t.Fatalf("reserved path listed: %s", k)
		}
	}
	trash, _ := filepath.Glob(filepath.Join(srv.DataDir, "trash", "*", "site", "a", "x.php.php"))
	if len(trash) == 0 {
		t.Fatal("no trash copy")
	}
	b, _ := os.ReadFile(trash[0])
	if !bytes.HasPrefix(b, []byte("<?php exit; ?>\n")) {
		t.Fatal("trash copy not guarded")
	}
}

func TestHelperRejectsWrongSecret(t *testing.T) {
	srv := remotetest.Start(t)
	c := srv.Client("")
	c.Secret = []byte("wrong-secret-wrong-secret-wrong!")
	if _, err := c.Info(context.Background()); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("expected 404 error, got %v", err)
	}
}
