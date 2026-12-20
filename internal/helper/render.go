// Package helper contains the PHP helper source and renders it with a
// project's configuration baked in.
package helper

import (
	_ "embed"
	"fmt"
	"strings"
)

//go:embed sgp.php
var source string

// Version is the helper version embedded in sgp.php.
const Version = "0.3.0"

// Options configure a rendered helper.
type Options struct {
	Keys      map[string]string // key id -> base64 secret
	Root      string            // jail; "" = directory of the helper
	DataDir   string            // relative to the helper's directory, or absolute
	AllowHTTP bool              // testing only
	AllowIPs  []string
}

// Render returns the helper source with opts applied.
func Render(opts Options) (string, error) {
	const begin, end = "//SGP_CONFIG_BEGIN\n", "//SGP_CONFIG_END\n"
	i := strings.Index(source, begin)
	j := strings.Index(source, end)
	if i < 0 || j < i {
		return "", fmt.Errorf("helper template: config markers missing")
	}
	if len(opts.Keys) == 0 {
		return "", fmt.Errorf("helper: at least one key required")
	}
	if opts.DataDir == "" {
		return "", fmt.Errorf("helper: data dir required")
	}
	var b strings.Builder
	b.WriteString(begin)
	b.WriteString("const SGP_KEYS = array(")
	first := true
	for id, k := range opts.Keys {
		if !first {
			b.WriteString(", ")
		}
		first = false
		fmt.Fprintf(&b, "%s => %s", phpString(id), phpString(k))
	}
	b.WriteString(");\n")
	fmt.Fprintf(&b, "const SGP_ROOT = %s;\n", phpString(opts.Root))
	fmt.Fprintf(&b, "const SGP_DATA_DIR = %s;\n", phpString(opts.DataDir))
	fmt.Fprintf(&b, "const SGP_ALLOW_HTTP = %t;\n", opts.AllowHTTP)
	b.WriteString("const SGP_ALLOW_IPS = array(")
	for n, ip := range opts.AllowIPs {
		if n > 0 {
			b.WriteString(", ")
		}
		b.WriteString(phpString(ip))
	}
	b.WriteString(");\n")
	return source[:i] + b.String() + source[j:], nil
}

func phpString(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}
