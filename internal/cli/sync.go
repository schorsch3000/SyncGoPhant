package cli

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/schorsch3000/SyncGoPhant/internal/ignore"
	"github.com/schorsch3000/SyncGoPhant/internal/plan"
	"github.com/schorsch3000/SyncGoPhant/internal/remote"
	"github.com/schorsch3000/SyncGoPhant/internal/scan"
	"github.com/schorsch3000/SyncGoPhant/internal/syncer"
)

func newStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status [paths...]",
		Short: "Show what changed locally and remotely since the last sync",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, scope, err := prepare(args)
			if err != nil {
				return err
			}
			an, err := s.Analyze(cmd.Context(), scope)
			if err != nil {
				return err
			}
			syncer.PrintPlan(s.Out, an.Plan, s.Verbose)
			return nil
		},
	}
}

func prepare(args []string) (*syncer.Syncer, plan.Scope, error) {
	s, err := openSyncer()
	if err != nil {
		return nil, nil, err
	}
	rel, err := relArgs(s.P, args)
	if err != nil {
		return nil, nil, err
	}
	scope, err := s.Scope(rel)
	if err != nil {
		return nil, nil, err
	}
	return s, scope, nil
}

func newSyncCmd(name string) *cobra.Command {
	var opts syncer.Options
	dir := map[string]plan.Direction{"pull": plan.Down, "push": plan.Up, "sync": plan.Both}[name]
	short := map[string]string{
		"pull": "Download remote changes",
		"push": "Upload local changes (each file is checked against the remote right before it is replaced)",
		"sync": "Pull and push in one run",
	}[name]
	cmd := &cobra.Command{
		Use:   name + " [paths...]",
		Short: short,
		RunE: func(cmd *cobra.Command, args []string) error {
			s, scope, err := prepare(args)
			if err != nil {
				return err
			}
			return runSync(cmd, s, scope, dir, opts)
		},
	}
	cmd.Flags().BoolVarP(&opts.DryRun, "dry-run", "n", false, "only show what would be done")
	cmd.Flags().BoolVarP(&opts.Yes, "yes", "y", false, "confirm all deletes")
	addStrategyFlags(cmd, &opts, dir != plan.Up)
	if dir != plan.Down {
		cmd.Flags().BoolVar(&opts.IgnoreLocks, "ignore-locks", false, "upload even if another user holds a lock")
	}
	return cmd
}

type strategyFlags struct{ mine, theirs, merge bool }

var stratFlags = map[*cobra.Command]*strategyFlags{}

// addStrategyFlags adds --mine/--theirs/--merge and --force-markers.
func addStrategyFlags(cmd *cobra.Command, opts *syncer.Options, withTheirs bool) {
	sf := &strategyFlags{}
	stratFlags[cmd] = sf
	f := cmd.Flags()
	f.BoolVar(&sf.mine, "mine", false, "resolve conflicts with the local version")
	if withTheirs {
		f.BoolVar(&sf.theirs, "theirs", false, "resolve conflicts with the remote version")
	}
	f.BoolVar(&sf.merge, "merge", false, "resolve conflicts by 3-way merge (unclean merges are left with markers)")
	f.BoolVar(&opts.ForceMarkers, "force-markers", false, "push files even if they contain conflict markers")
	f.BoolVar(&opts.NoLint, "no-lint", false, "upload PHP files without syntax check")
	cmd.MarkFlagsMutuallyExclusive("mine", "merge")
	if withTheirs {
		cmd.MarkFlagsMutuallyExclusive("mine", "theirs", "merge")
	}
}

func strategy(cmd *cobra.Command) syncer.Strategy {
	sf := stratFlags[cmd]
	switch {
	case sf == nil:
		return syncer.Ask
	case sf.mine:
		return syncer.Mine
	case sf.theirs:
		return syncer.Theirs
	case sf.merge:
		return syncer.Merge
	}
	return syncer.Ask
}

func runSync(cmd *cobra.Command, s *syncer.Syncer, scope plan.Scope, dir plan.Direction, opts syncer.Options) error {
	an, err := s.Analyze(cmd.Context(), scope)
	if err != nil {
		return err
	}
	pl := an.Plan.ForDirection(dir)
	opts.Direction = dir
	if opts.Strategy == syncer.Ask {
		opts.Strategy = strategy(cmd)
	}
	rep, err := s.Execute(cmd.Context(), pl, opts)
	if err != nil {
		return err
	}
	if opts.DryRun {
		return nil
	}
	syncer.PrintReport(s, rep)
	if rep.Failed() {
		return errSilent
	}
	return nil
}

func newDiffCmd() *cobra.Command {
	var base bool
	cmd := &cobra.Command{
		Use:   "diff [paths...]",
		Short: "Show differences between local and remote (--base: local vs last sync)",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, scope, err := prepare(args)
			if err != nil {
				return err
			}
			tmp, err := os.MkdirTemp(s.P.Path(), "diff-")
			if err != nil {
				return err
			}
			defer os.RemoveAll(tmp)
			if base {
				return diffBase(s, scope)
			}
			an, err := s.Analyze(cmd.Context(), scope)
			if err != nil {
				return err
			}
			var actions []plan.Action
			var fetch []string
			for _, a := range an.Plan.Actions {
				if a.Dir || a.Kind == plan.Record || a.Kind == plan.Forget || a.Kind == plan.Skip {
					continue
				}
				actions = append(actions, a)
				if a.Remote != nil && !a.Remote.IsLink() {
					fetch = append(fetch, a.Path)
				}
			}
			remoteFiles := map[string]string{}
			if len(fetch) > 0 {
				i := 0
				err := s.C.Get(cmd.Context(), fetch, true, func(p string, size, mode int64, r io.Reader) error {
					i++
					f := filepath.Join(tmp, fmt.Sprintf("r%d", i))
					out, err := os.Create(f)
					if err != nil {
						return err
					}
					defer out.Close()
					if _, err := io.Copy(out, r); err != nil {
						return err
					}
					remoteFiles[p] = f
					return nil
				})
				if err != nil {
					return err
				}
			}
			for i, a := range actions {
				l := syncer.DiffFile(tmp, fmt.Sprintf("l%d", i), a.Local, s.P.Abs(a.Path))
				r := remoteFiles[a.Path]
				if a.Remote.IsLink() {
					r = syncer.DiffFile(tmp, fmt.Sprintf("rl%d", i), a.Remote, "")
				}
				fmt.Fprintf(s.Out, "%s\n", headerLine(a.Kind.String()+" "+a.Path+"  ("+a.Reason+")"))
				syncer.Diff(s.Out, r, l, "remote/"+a.Path, "local/"+a.Path)
			}
			if len(actions) == 0 {
				fmt.Fprintln(s.Out, "no differences")
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&base, "base", false, "compare local files with the last synced version (offline)")
	return cmd
}

func diffBase(s *syncer.Syncer, scope plan.Scope) error {
	snap := s.State.Snapshot()
	paths := make([]string, 0, len(snap))
	for p, f := range snap {
		if !f.IsDir() && scope.Contains(p) {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	any := false
	for _, p := range paths {
		f := snap[p]
		abs := s.P.Abs(p)
		st, err := os.Lstat(abs)
		target, lerr := os.Readlink(abs)
		if lerr == nil || plan.IsLink(f.Hash) {
			// Symlinks: no base copy, show old and new target.
			if lerr == nil && plan.LinkHash(target) == f.Hash {
				continue
			}
			any = true
			fmt.Fprintln(s.Out, headerLine("modified locally "+p))
			now := "(not a symlink)"
			if lerr == nil {
				now = strings.TrimSpace(syncer.LinkText(target))
			} else if err != nil {
				now = "(deleted)"
			}
			fmt.Fprintln(s.Out, "now: "+now)
			continue
		}
		if err == nil && st.Mode().IsRegular() && st.Size() == f.Size && st.ModTime().UnixNano() == f.LocalMtime {
			continue
		}
		if err == nil {
			if h, err := hashFile(abs); err == nil && h == f.Hash {
				continue
			}
		} else {
			abs = ""
		}
		any = true
		fmt.Fprintln(s.Out, headerLine("modified locally "+p))
		if !f.BaseStored {
			fmt.Fprintln(s.Out, "(no base copy: binary or too large)")
			continue
		}
		syncer.Diff(s.Out, filepath.Join(s.P.Dir, "base", filepath.FromSlash(p)), abs, "base/"+p, "local/"+p)
	}
	if !any {
		fmt.Fprintln(s.Out, "no local changes since the last sync")
	}
	return nil
}

func headerLine(s string) string {
	if syncer.Color {
		return "\033[1m" + s + "\033[0m"
	}
	return s
}

func newIgnoredCmd() *cobra.Command {
	var withRemote bool
	cmd := &cobra.Command{
		Use:   "ignored [paths...]",
		Short: "List ignored paths and the rule that ignores them",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, scope, err := prepare(args)
			if err != nil {
				return err
			}
			found := map[string]ignore.Match{}
			where := map[string]string{}
			starts := []string(scope)
			if len(starts) == 0 {
				starts = []string{""}
			}
			for _, start := range starts {
				filepath.WalkDir(s.P.Abs(start), func(p string, d fs.DirEntry, err error) error {
					if err != nil {
						return nil
					}
					r, _ := filepath.Rel(s.P.Root, p)
					rel := filepath.ToSlash(r)
					if rel == "." {
						return nil
					}
					if rel == ".sgp" {
						return filepath.SkipDir
					}
					if m := s.Ignore.Match(rel, d.IsDir()); m.Ignored {
						found[rel] = m
						where[rel] = "local"
						if d.IsDir() {
							return filepath.SkipDir
						}
					}
					return nil
				})
			}
			if withRemote {
				for _, start := range starts {
					err := s.C.Manifest(cmd.Context(), remote.ManifestOptions{Prefix: start}, func(e remote.Entry) error {
						m := s.Ignore.Match(e.Path, e.Type == "d")
						if !m.Ignored || m.Path != e.Path {
							return nil // not ignored, or covered by an ignored parent
						}
						if where[e.Path] == "local" {
							where[e.Path] = "both"
						} else {
							where[e.Path] = "remote"
							found[e.Path] = m
						}
						return nil
					})
					if err != nil {
						return err
					}
				}
			}
			paths := make([]string, 0, len(found))
			for p := range found {
				paths = append(paths, p)
			}
			sort.Strings(paths)
			for _, p := range paths {
				m := found[p]
				name := p
				if isDirMatch(s.P.Abs(p)) {
					name += "/"
				}
				loc := ""
				if withRemote {
					loc = fmt.Sprintf("%-7s ", where[p])
				}
				fmt.Fprintf(s.Out, "%s%-50s %s\n", loc, name, describe(m))
			}
			return nil
		},
	}
	cmd.Flags().BoolVarP(&withRemote, "remote", "r", false, "include paths that exist only remotely")
	return cmd
}

func isDirMatch(abs string) bool {
	st, err := os.Stat(abs)
	return err == nil && st.IsDir()
}

func describe(m ignore.Match) string {
	src := m.Source
	if m.Line > 0 {
		src = fmt.Sprintf("%s:%d", m.Source, m.Line)
	}
	s := fmt.Sprintf("%s  %s", src, m.Pattern)
	if syncer.Color {
		s = "\033[2m" + s + "\033[0m"
	}
	return s
}

func newCheckIgnoreCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "check-ignore <paths...>",
		Short: "Explain whether and why paths are ignored",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := loadProject()
			if err != nil {
				return err
			}
			rels, err := relArgs(p, args)
			if err != nil {
				return err
			}
			m, err := p.Matcher()
			if err != nil {
				return err
			}
			for i, rel := range rels {
				isDir := strings.HasSuffix(args[i], "/") || isDirMatch(p.Abs(rel))
				mt := m.Match(rel, isDir)
				switch {
				case mt.Ignored && mt.Path != rel:
					fmt.Printf("%s: ignored, because %s/ is ignored by %s\n", args[i], mt.Path, describe(mt))
				case mt.Ignored:
					fmt.Printf("%s: ignored by %s\n", args[i], describe(mt))
				case mt.Source != "":
					fmt.Printf("%s: not ignored (re-included by %s)\n", args[i], describe(mt))
				default:
					fmt.Printf("%s: not ignored\n", args[i])
				}
			}
			return nil
		},
	}
}

func hashFile(p string) (string, error) { return scan.HashFile(p) }

func newPlanCmd() *cobra.Command {
	var out string
	cmd := &cobra.Command{
		Use:   "plan [paths...]",
		Short: "Show and save what sync would do, to execute it later with sgp apply",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, scope, err := prepare(args)
			if err != nil {
				return err
			}
			an, err := s.Analyze(cmd.Context(), scope)
			if err != nil {
				return err
			}
			syncer.PrintPlan(s.Out, an.Plan, s.Verbose)
			if out == "" {
				out = s.P.Path("plan.json")
			}
			if err := s.SavePlan(an.Plan, out); err != nil {
				return err
			}
			fmt.Fprintf(s.Err, "plan saved to %s; run sgp apply to execute exactly this\n", out)
			return nil
		},
	}
	cmd.Flags().StringVarP(&out, "output", "o", "", "plan file (default .sgp/plan.json)")
	return cmd
}

func newApplyCmd() *cobra.Command {
	var opts syncer.Options
	cmd := &cobra.Command{
		Use:   "apply [plan-file]",
		Short: "Execute a saved plan; actions whose files changed since are skipped",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := openSyncer()
			if err != nil {
				return err
			}
			file := s.P.Path("plan.json")
			if len(args) == 1 {
				file = args[0]
			}
			sp, err := s.LoadPlan(file)
			if err != nil {
				return err
			}
			if len(sp.Actions) == 0 {
				fmt.Fprintln(s.Out, "plan is empty")
				return nil
			}
			an, err := s.Analyze(cmd.Context(), sp.Scope())
			if err != nil {
				return err
			}
			pl, stale := sp.Match(an.Plan)
			opts.Direction = plan.Both
			opts.Strategy = strategy(cmd)
			rep, err := s.Execute(cmd.Context(), pl, opts)
			if err != nil {
				return err
			}
			for _, a := range stale {
				fmt.Fprintf(s.Err, "! skipped %s %s: changed since the plan was made\n", a.Kind, a.Path)
			}
			syncer.PrintReport(s, rep)
			if rep.Failed() || len(stale) > 0 {
				return errSilent
			}
			os.Remove(file)
			return nil
		},
	}
	cmd.Flags().BoolVarP(&opts.Yes, "yes", "y", false, "confirm all deletes")
	cmd.Flags().BoolVar(&opts.IgnoreLocks, "ignore-locks", false, "upload even if another user holds a lock")
	addStrategyFlags(cmd, &opts, true)
	return cmd
}
