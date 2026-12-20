package syncer

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/schorsch3000/SyncGoPhant/internal/plan"
	"github.com/schorsch3000/SyncGoPhant/internal/project"
)

const (
	colReset  = "\033[0m"
	colRed    = "\033[31m"
	colGreen  = "\033[32m"
	colYellow = "\033[33m"
	colBlue   = "\033[34m"
	colBold   = "\033[1m"
	colDim    = "\033[2m"
)

// Color enables ANSI colors in output.
var Color = false

func paint(c, s string) string {
	if !Color {
		return s
	}
	return c + s + colReset
}

func kindColor(k plan.Kind) string {
	switch k {
	case plan.Push, plan.MkdirRemote:
		return colGreen
	case plan.Pull, plan.MkdirLocal:
		return colBlue
	case plan.DeleteLocal, plan.DeleteRemote, plan.RmdirLocal, plan.RmdirRemote:
		return colRed
	case plan.Conflict:
		return colBold + colRed
	case plan.Skip, plan.Hold:
		return colYellow
	}
	return colDim
}

// Visible reports whether an action is shown in plans without -v.
func Visible(a plan.Action, verbose bool) bool {
	return verbose || (a.Kind != plan.Record && a.Kind != plan.Forget)
}

// PrintPlan writes a human-readable plan.
func PrintPlan(w io.Writer, pl *plan.Plan, verbose bool) {
	width := 0
	for _, a := range pl.Actions {
		if Visible(a, verbose) {
			width = max(width, len(displayPath(a)))
		}
	}
	width = min(width, 70)
	for _, a := range pl.Actions {
		if !Visible(a, verbose) {
			continue
		}
		size := ""
		if n := a.Size(); n > 0 {
			size = project.FormatSize(n)
		}
		fmt.Fprintf(w, "%s %-*s %8s  %s\n",
			paint(kindColor(a.Kind), fmt.Sprintf("%-13s", a.Kind)), width, displayPath(a), size, paint(colDim, a.Reason))
	}
	PrintSummary(w, pl, verbose)
}

func displayPath(a plan.Action) string {
	if a.Dir {
		return a.Path + "/"
	}
	return a.Path
}

// PrintSummary writes a one-line summary of the plan.
func PrintSummary(w io.Writer, pl *plan.Plan, verbose bool) {
	var parts []string
	add := func(n int, label string) {
		if n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, label))
		}
	}
	var up, down int64
	for _, a := range pl.Actions {
		switch a.Kind {
		case plan.Push:
			up += a.Size()
		case plan.Pull:
			down += a.Size()
		}
	}
	if n := pl.Count(plan.Push); n > 0 {
		parts = append(parts, fmt.Sprintf("%d push (%s)", n, project.FormatSize(up)))
	}
	if n := pl.Count(plan.Pull); n > 0 {
		parts = append(parts, fmt.Sprintf("%d pull (%s)", n, project.FormatSize(down)))
	}
	add(pl.Count(plan.DeleteRemote)+pl.Count(plan.RmdirRemote), "delete remote")
	add(pl.Count(plan.DeleteLocal)+pl.Count(plan.RmdirLocal), "delete local")
	add(pl.Count(plan.MkdirRemote)+pl.Count(plan.MkdirLocal), "mkdir")
	add(pl.Count(plan.Conflict), "conflict")
	add(pl.Count(plan.Skip), "skipped")
	add(pl.Count(plan.Hold), "held by mode")
	if verbose {
		add(pl.Count(plan.Record)+pl.Count(plan.Forget), "state only")
	}
	if len(parts) == 0 {
		fmt.Fprintln(w, paint(colGreen, "in sync"))
		return
	}
	fmt.Fprintln(w, "─ "+strings.Join(parts, ", "))
}

// Diff prints a unified diff; an empty path means the file is absent.
func Diff(w io.Writer, a, b, la, lb string) {
	if a == "" {
		a = os.DevNull
	}
	if b == "" {
		b = os.DevNull
	}
	out, _ := exec.Command("diff", "-u", "--label", la, "--label", lb, a, b).Output()
	if bytes.Contains(out, []byte("Binary files")) || bytes.Contains(out[:min(len(out), 8000)], []byte{0}) {
		fmt.Fprintln(w, "binary files differ")
		return
	}
	for _, line := range strings.SplitAfter(string(out), "\n") {
		if Color {
			switch {
			case strings.HasPrefix(line, "+++"), strings.HasPrefix(line, "---"):
				line = "\033[1m" + strings.TrimSuffix(line, "\n") + "\033[0m\n"
			case strings.HasPrefix(line, "+"):
				line = "\033[32m" + strings.TrimSuffix(line, "\n") + "\033[0m\n"
			case strings.HasPrefix(line, "-"):
				line = "\033[31m" + strings.TrimSuffix(line, "\n") + "\033[0m\n"
			case strings.HasPrefix(line, "@@"):
				line = "\033[36m" + strings.TrimSuffix(line, "\n") + "\033[0m\n"
			}
		}
		fmt.Fprint(w, line)
	}
}
