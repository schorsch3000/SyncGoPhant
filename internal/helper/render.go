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
const Version = "0.4.0"

// UpdateProtocols are the versions of the helper's self_update op this sgp
// can speak, oldest first. sgp can replace any helper that shares one of
// them, so old versions are kept here as long as such helpers may be around.
// Helpers before 0.4.0 don't report theirs; they speak 1.
var UpdateProtocols = []int{1}

// Options configure a rendered helper.
type Options struct {
	Keys      map[string]string // key id -> base64 secret
	Root      string            // jail; "" = directory of the helper
	DataDir   string            // relative to the helper's directory, or absolute
	AllowHTTP bool              // testing only
	AllowIPs  []string
}

// Render returns the helper source with opts applied.
func Render(opts Options) (string, error) { return RenderFrom(source, opts) }

// RenderFrom applies opts to another helper source (tests use it to run
// released helpers).
func RenderFrom(source string, opts Options) (string, error) {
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
