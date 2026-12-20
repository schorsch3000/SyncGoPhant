// Package merge performs 3-way merges with git merge-file (or diff3) and
// runs external merge tools.
package merge

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Labels used in conflict markers.
const (
	LabelLocal  = "local"
	LabelBase   = "base"
	LabelRemote = "remote"
)

// Three performs a 3-way merge. conflicts is true if the result contains
// conflict markers. base may be nil (no common ancestor).
func Three(local, base, remote []byte) (merged []byte, conflicts bool, err error) {
	dir, err := os.MkdirTemp("", "sgp-merge-")
	if err != nil {
		return nil, false, err
	}
	defer os.RemoveAll(dir)
	lp, bp, rp := filepath.Join(dir, "local"), filepath.Join(dir, "base"), filepath.Join(dir, "remote")
	for p, b := range map[string][]byte{lp: local, bp: base, rp: remote} {
		if err := os.WriteFile(p, b, 0o600); err != nil {
			return nil, false, err
		}
	}
	var cmd *exec.Cmd
	if git, err := exec.LookPath("git"); err == nil {
		cmd = exec.Command(git, "merge-file", "-p", "-L", LabelLocal, "-L", LabelBase, "-L", LabelRemote, lp, bp, rp)
	} else if diff3, err := exec.LookPath("diff3"); err == nil {
		cmd = exec.Command(diff3, "-m", "-L", LabelLocal, "-L", LabelBase, "-L", LabelRemote, lp, bp, rp)
	} else {
		return nil, false, errors.New("3-way merge needs git or diff3 installed")
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return out, false, nil
	case errors.As(err, &ee) && ee.ExitCode() > 0 && ee.ExitCode() < 128:
		// git merge-file: number of conflicts; diff3 -m: 1 = conflicts.
		return out, true, nil
	default:
		return nil, false, fmt.Errorf("merge failed: %v %s", err, strings.TrimSpace(stderr.String()))
	}
}

// HasMarkers reports whether content contains conflict markers.
func HasMarkers(b []byte) bool {
	start := bytes.HasPrefix(b, []byte("<<<<<<< ")) || bytes.Contains(b, []byte("\n<<<<<<< "))
	end := bytes.Contains(b, []byte("\n>>>>>>> "))
	return start && end
}

// Known external tools. Placeholders: {base} {local} {remote} {merged}.
// {merged} is pre-filled with the builtin merge result (with markers).
var Tools = map[string]string{
	"meld":     "meld --auto-merge {local} {base} {remote} --output {merged}",
	"kdiff3":   "kdiff3 {base} {local} {remote} -o {merged}",
	"vimdiff":  "vim -d {merged} {local} {remote}",
	"nvimdiff": "nvim -d {merged} {local} {remote}",
	"code":     "code --wait --merge {local} {remote} {base} {merged}",
	"phpstorm": "phpstorm merge {local} {remote} {base} {merged}",
	"idea":     "idea merge {local} {remote} {base} {merged}",
}

// Detect returns the first installed known tool, or "".
func Detect() string {
	for _, name := range []string{"meld", "kdiff3", "code", "phpstorm", "nvimdiff", "vimdiff"} {
		bin := strings.Fields(Tools[name])[0]
		if _, err := exec.LookPath(bin); err == nil {
			return name
		}
	}
	return ""
}

// Command resolves a tool setting ("auto", a known name or a template).
// It returns "" if no tool is configured or found.
func Command(setting string) string {
	switch setting {
	case "", "builtin", "none":
		return ""
	case "auto":
		if t := Detect(); t != "" {
			return Tools[t]
		}
		return ""
	}
	if t, ok := Tools[setting]; ok {
		return t
	}
	return setting
}

// RunTool runs an external merge tool interactively and returns the merged
// content. prefill is written to the merged file before the tool starts.
func RunTool(template string, name string, local, base, remote, prefill []byte) ([]byte, error) {
	dir, err := os.MkdirTemp("", "sgp-tool-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	ext := filepath.Ext(name)
	files := map[string]string{
		"{local}":  filepath.Join(dir, "LOCAL"+ext),
		"{base}":   filepath.Join(dir, "BASE"+ext),
		"{remote}": filepath.Join(dir, "REMOTE"+ext),
		"{merged}": filepath.Join(dir, filepath.Base(name)),
	}
	for k, b := range map[string][]byte{"{local}": local, "{base}": base, "{remote}": remote, "{merged}": prefill} {
		if err := os.WriteFile(files[k], b, 0o600); err != nil {
			return nil, err
		}
	}
	args := strings.Fields(template)
	for i, a := range args {
		for k, v := range files {
			a = strings.ReplaceAll(a, k, v)
		}
		args[i] = a
	}
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("merge tool %s: %w", args[0], err)
	}
	return os.ReadFile(files["{merged}"])
}
