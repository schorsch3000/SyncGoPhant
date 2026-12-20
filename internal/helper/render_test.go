package helper

import (
	"strings"
	"testing"
)

func TestVersionMatchesSource(t *testing.T) {
	if !strings.Contains(source, "const SGP_VERSION = '"+Version+"';") {
		t.Fatalf("helper.Version %s does not match SGP_VERSION in sgp.php", Version)
	}
}
