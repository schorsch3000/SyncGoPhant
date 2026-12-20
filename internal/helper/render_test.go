package helper

import (
	"strings"
	"testing"
)

func TestVersionMatchesSource(t *testing.T) {
	if !strings.Contains(source, "public const VERSION = '"+Version+"';") {
		t.Fatalf("helper.Version %s does not match Sgp::VERSION in sgp.php (helper/src/Sgp.php; rebuild with composer build)", Version)
	}
}
