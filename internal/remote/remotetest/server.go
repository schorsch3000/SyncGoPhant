// Package remotetest runs the PHP helper with `php -S` for tests.
package remotetest

import (
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/schorsch3000/SyncGoPhant/internal/helper"
	"github.com/schorsch3000/SyncGoPhant/internal/remote"
)

// Server is a running helper.
type Server struct {
	URL     string
	Root    string // helper jail (document root)
	DataDir string
	Secret  []byte
}

// Start renders the helper into a temp docroot and serves it. Tests are
// skipped if php is not installed.
func Start(t testing.TB) *Server {
	t.Helper()
	php, err := exec.LookPath("php")
	if err != nil {
		t.Skip("php not installed")
	}
	root := t.TempDir()
	secret := []byte("0123456789abcdef0123456789abcdef")
	src, err := helper.Render(helper.Options{
		Keys:      map[string]string{"k1": base64.StdEncoding.EncodeToString(secret)},
		DataDir:   ".sgp-data-test",
		AllowHTTP: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sgp.php"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	cmd := exec.Command(php, "-d", "post_max_size=64M", "-S", addr, "-t", root)
	cmd.Env = append(os.Environ(), "PHP_CLI_SERVER_WORKERS=4")
	// Own process group: the server forks workers, which must die with it
	// before the temp dir is removed (they may still be writing to it).
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		cmd.Wait()
		// Wait until the workers are gone too.
		for i := 0; i < 100 && syscall.Kill(-cmd.Process.Pid, 0) == nil; i++ {
			time.Sleep(10 * time.Millisecond)
		}
	})
	url := fmt.Sprintf("http://%s/sgp.php", addr)
	for i := 0; ; i++ {
		resp, err := http.Get(url)
		if err == nil {
			resp.Body.Close()
			break
		}
		if i > 100 {
			t.Fatalf("php server did not start: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	return &Server{URL: url, Root: root, DataDir: filepath.Join(root, ".sgp-data-test"), Secret: secret}
}

// Client returns a client for the project subtree root.
func (s *Server) Client(root string) *remote.Client {
	return &remote.Client{URL: s.URL, KeyID: "k1", Secret: s.Secret, Root: root, Version: helper.Version}
}
