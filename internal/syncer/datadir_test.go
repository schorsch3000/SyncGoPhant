package syncer_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A helper update must keep the server's data dir: refuse a config that
// points elsewhere, and fill in a missing one from the server.
func TestHelperUpdateKeepsDataDir(t *testing.T) {
	e := setup(t, "")
	cfgPath := filepath.Join(e.local, ".sgp", "config.yaml")
	cfg, _ := os.ReadFile(cfgPath)

	os.WriteFile(cfgPath, []byte(strings.Replace(string(cfg), "data_dir: .sgp-data-test", "data_dir: .sgp-data-other", 1)), 0o644)
	if err := e.syncer().UpdateHelper(context.Background(), false); err == nil || !strings.Contains(err.Error(), ".sgp-data-test") {
		t.Fatalf("mismatching data dir not refused: %v", err)
	}

	os.WriteFile(cfgPath, []byte(strings.Replace(string(cfg), "  data_dir: .sgp-data-test\n", "", 1)), 0o644)
	if err := e.syncer().UpdateHelper(context.Background(), false); err != nil {
		t.Fatalf("missing data dir not taken from the server: %v", err)
	}
	b, _ := os.ReadFile(filepath.Join(e.srv.Root, "sgp.php"))
	if !strings.Contains(string(b), "const SGP_DATA_DIR = '.sgp-data-test';") {
		t.Fatal("updated helper uses another data dir")
	}
}
