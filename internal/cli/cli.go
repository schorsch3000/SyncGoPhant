// Package cli implements the sgp command line.
package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/schorsch3000/SyncGoPhant/internal/project"
	"github.com/schorsch3000/SyncGoPhant/internal/syncer"
)

type globals struct {
	dir     string
	verbose bool
	quiet   bool
	noColor bool
}

var g globals

// errSilent signals a failure that was already reported.
var errSilent = errors.New("")

// Execute runs the CLI and returns the exit code.
func Execute() int {
	root := newRoot()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := root.ExecuteContext(ctx); err != nil {
		if err != errSilent {
			fmt.Fprintln(os.Stderr, "error:", err)
		}
		return 1
	}
	return 0
}

func newRoot() *cobra.Command {
	root := &cobra.Command{
		Use:   progName(),
		Short: "SyncGoPhant: sync a working copy with a webspace via a PHP helper",
		Long: `SyncGoPhant (sgp) keeps a local working copy in sync with a webspace.
It detects changes on both sides since the last sync and never overwrites a
remote change unknowingly.`,
		Version:       versionLine(),
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRun: func(cmd *cobra.Command, args []string) {
			syncer.Color = !g.noColor && os.Getenv("NO_COLOR") == "" && isTerminal(os.Stdout)
		},
	}
	pf := root.PersistentFlags()
	pf.StringVarP(&g.dir, "dir", "C", "", "run as if started in `dir`")
	pf.BoolVarP(&g.verbose, "verbose", "v", false, "show more detail")
	pf.BoolVarP(&g.quiet, "quiet", "q", false, "don't list the handled paths, only the summary")
	pf.BoolVar(&g.noColor, "no-color", false, "disable colors")

	root.AddCommand(
		newInitCmd(), newCloneCmd(), newInfoCmd(),
		newStatusCmd(), newDiffCmd(),
		newSyncCmd("pull"), newSyncCmd("push"), newSyncCmd("sync"),
		newResolveCmd(), newHistoryCmd(), newRestoreCmd(), newWatchCmd(),
		newIgnoredCmd(), newCheckIgnoreCmd(), newIgnoreCmd(), newUnignoreCmd(),
		newHelperCmd(), newProbeCmd(), newRulesCmd(), newRefreshCmd(),
		newPlanCmd(), newApplyCmd(),
		newKeyCmd(), newLogCmd(), newLockCmd(false), newLockCmd(true), newLocksCmd(),
		newVersionCmd(), newSnapshotCmd(),
	)
	setupCompletion(root)
	return root
}

// progName is the name sgp was invoked as (sgp or syncgophant), so
// generated completion scripts register for the right command.
func progName() string {
	if n := filepath.Base(os.Args[0]); n == "syncgophant" {
		return n
	}
	return "sgp"
}

func isTerminal(f *os.File) bool { return term.IsTerminal(int(f.Fd())) }

// cwd returns the directory to start from.
func cwd() (string, error) {
	if g.dir != "" {
		return g.dir, nil
	}
	return os.Getwd()
}

func loadProject() (*project.Project, error) {
	d, err := cwd()
	if err != nil {
		return nil, err
	}
	return project.Find(d)
}

func openSyncer() (*syncer.Syncer, error) {
	p, err := loadProject()
	if err != nil {
		return nil, err
	}
	s, err := syncer.Open(p)
	if err != nil {
		return nil, err
	}
	s.Verbose = g.verbose
	s.Quiet = g.quiet
	s.Annotate = true
	s.TTY = isTerminal(os.Stdin)
	s.Progress = isTerminal(os.Stderr)
	return s, nil
}

// relArgs converts user paths to project-relative paths.
func relArgs(p *project.Project, args []string) ([]string, error) {
	d, err := cwd()
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(args))
	for _, a := range args {
		r, err := p.Rel(d, a)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// parseDurationOff parses a duration; "off" and "0" mean disabled.
func parseDurationOff(v string) (time.Duration, error) {
	if v == "off" || v == "0" {
		return 0, nil
	}
	return time.ParseDuration(v)
}
