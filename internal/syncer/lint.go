package syncer

import (
	"bytes"
	"context"
	"os/exec"
	"path"
	"strings"
)

// lintMode resolves lint.php to "remote", "local" or "off" for this run.
func (s *Syncer) lintMode(ctx context.Context, rep *Report) string {
	s.lintOnce.Do(func() {
		if s.opts.NoLint {
			s.lint = "off"
			return
		}
		mode := s.P.Config.Lint.PHP
		remoteOK := false
		if mode == "auto" || mode == "remote" {
			if info, err := s.Info(ctx); err == nil {
				remoteOK = info.Features.Lint
			}
		}
		_, phpErr := exec.LookPath("php")
		switch {
		case mode == "off":
			s.lint = "off"
		case (mode == "auto" || mode == "remote") && remoteOK:
			s.lint = "remote"
		case (mode == "auto" || mode == "local") && phpErr == nil:
			s.lint = "local"
		default:
			s.lint = "off"
			if mode != "auto" {
				rep.note("PHP lint %q not available, uploading without syntax check", mode)
			}
		}
	})
	return s.lint
}

func (s *Syncer) needsLint(p string) bool {
	ext := strings.ToLower(path.Ext(p))
	for _, e := range s.P.Config.Lint.Extensions {
		if strings.ToLower(e) == ext {
			return true
		}
	}
	return false
}

// lintLocal runs `php -l` on data. It returns "" if the syntax is fine.
func lintLocal(data []byte) string {
	cmd := exec.Command("php", "-n", "-l")
	cmd.Stdin = bytes.NewReader(data)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return ""
	}
	msg := strings.TrimSpace(string(out))
	for _, line := range strings.Split(msg, "\n") {
		if strings.Contains(line, "error") {
			return "PHP syntax error (local php -l): " + strings.TrimSpace(strings.Replace(line, "in Standard input code ", "", 1))
		}
	}
	return "PHP syntax check failed: " + msg
}
