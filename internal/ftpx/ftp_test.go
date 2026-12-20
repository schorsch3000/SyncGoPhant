package ftpx

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// Runs against pyftpdlib if SGP_TEST_FTP_PYTHON names a python with it
// installed, e.g. SGP_TEST_FTP_PYTHON=/path/to/venv/bin/python.
func TestUpload(t *testing.T) {
	py := os.Getenv("SGP_TEST_FTP_PYTHON")
	if py == "" {
		t.Skip("SGP_TEST_FTP_PYTHON not set")
	}
	dir := t.TempDir()
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	cmd := exec.Command(py, "-m", "pyftpdlib", "-p", strconv.Itoa(port), "-d", dir, "-u", "u", "-P", "pw", "-w")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	time.Sleep(700 * time.Millisecond)
	c := Config{Host: "127.0.0.1", Port: port, User: "u", TLS: "none"}
	if err := Upload(context.Background(), c, "pw", "sgp.php", []byte("<?php // x")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "sgp.php")); string(b) != "<?php // x" {
		t.Fatalf("content %q", b)
	}
	if m, _ := filepath.Glob(filepath.Join(dir, ".*sgp-upload")); len(m) != 0 {
		t.Fatal("temp file left")
	}
	if err := Upload(context.Background(), c, "wrong", "sgp.php", nil); err == nil {
		t.Fatal("wrong password accepted")
	}
}
