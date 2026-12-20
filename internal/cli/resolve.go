package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/schorsch3000/SyncGoPhant/internal/plan"
	"github.com/schorsch3000/SyncGoPhant/internal/project"
	"github.com/schorsch3000/SyncGoPhant/internal/remote"
	"github.com/schorsch3000/SyncGoPhant/internal/syncer"
)

func newResolveCmd() *cobra.Command {
	var opts syncer.Options
	cmd := &cobra.Command{
		Use:   "resolve [paths...]",
		Short: "Resolve conflicts: mine, theirs or 3-way merge (interactive without flags)",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, scope, err := prepare(args)
			if err != nil {
				return err
			}
			opts.Direction = plan.Both
			opts.Strategy = strategy(cmd)
			opts.Yes = true // deletes chosen while resolving are explicit
			if opts.Strategy == syncer.Ask && !s.TTY {
				return fmt.Errorf("not interactive: use --mine, --theirs or --merge")
			}
			an, err := s.Analyze(cmd.Context(), scope)
			if err != nil {
				return err
			}
			pl := an.Plan.Filter(func(a plan.Action) bool { return a.Kind == plan.Conflict })
			if len(pl.Actions) == 0 {
				fmt.Fprintln(s.Out, "no conflicts")
				return nil
			}
			rep, err := s.Execute(cmd.Context(), pl, opts)
			if err != nil {
				return err
			}
			syncer.PrintReport(s, rep)
			if rep.Failed() {
				return errSilent
			}
			return nil
		},
	}
	addStrategyFlags(cmd, &opts, true)
	return cmd
}

// version is one saved version of a file.
type version struct {
	id    string // L<time> for local history, R<trash id> for server trash
	path  string
	when  time.Time
	size  int64
	where string
}

func listVersions(ctx context.Context, s *syncer.Syncer, scope plan.Scope, withRemote bool) ([]version, error) {
	var out []version
	histRoot := s.P.Path("history")
	runs, _ := os.ReadDir(histRoot)
	for _, run := range runs {
		t, err := time.ParseInLocation("20060102-150405", run.Name(), time.Local)
		if err != nil {
			continue
		}
		base := filepath.Join(histRoot, run.Name())
		filepath.Walk(base, func(p string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() {
				return nil
			}
			r, _ := filepath.Rel(base, p)
			rel := filepath.ToSlash(r)
			if scope.Contains(rel) {
				out = append(out, version{id: "L" + run.Name(), path: rel, when: t, size: info.Size(), where: "local"})
			}
			return nil
		})
	}
	if withRemote {
		prefixes := []string(scope)
		if len(prefixes) == 0 {
			prefixes = []string{""}
		}
		for _, pre := range prefixes {
			err := s.C.TrashList(ctx, pre, func(e remote.TrashEntry) error {
				t, err := time.ParseInLocation("20060102-150405", e.ID[:15], time.UTC)
				if err != nil {
					return nil
				}
				out = append(out, version{id: "R" + e.ID, path: e.Path, when: t.Local(), size: e.Size, where: "remote"})
				return nil
			})
			if err != nil {
				return nil, err
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].path != out[j].path {
			return out[i].path < out[j].path
		}
		return out[i].when.After(out[j].when)
	})
	return out, nil
}

func newHistoryCmd() *cobra.Command {
	var localOnly bool
	cmd := &cobra.Command{
		Use:   "history [paths...]",
		Short: "List saved versions: local history and the server's trash",
		Long: `List saved versions of files.

local:  versions sgp replaced or deleted in the working copy (.sgp/history)
remote: versions sgp replaced or deleted on the server (helper trash)

Restore one with: sgp restore <path> <id>`,
		RunE: func(cmd *cobra.Command, args []string) error {
			s, scope, err := prepare(args)
			if err != nil {
				return err
			}
			vs, err := listVersions(cmd.Context(), s, scope, !localOnly)
			if err != nil {
				return err
			}
			if len(vs) == 0 {
				fmt.Fprintln(s.Out, "no saved versions")
				return nil
			}
			for _, v := range vs {
				fmt.Fprintf(s.Out, "%-6s  %s  %8s  %-24s  %s\n", v.where, v.when.Format("2006-01-02 15:04:05"),
					project.FormatSize(v.size), v.id, v.path)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&localOnly, "local", false, "only local history (no network)")
	return cmd
}

func newRestoreCmd() *cobra.Command {
	var output string
	cmd := &cobra.Command{
		Use:   "restore <path> <id>",
		Short: "Write a saved version into the working copy (push it afterwards to publish it)",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := openSyncer()
			if err != nil {
				return err
			}
			rels, err := relArgs(s.P, args[:1])
			if err != nil {
				return err
			}
			rel, id := rels[0], args[1]
			var data []byte
			switch {
			case strings.HasPrefix(id, "L"):
				saved := filepath.Join(s.P.Path("history"), id[1:], filepath.FromSlash(rel))
				if target, lerr := os.Readlink(saved); lerr == nil {
					if output != "" {
						return os.Symlink(target, output)
					}
					if err := s.RestoreLink(rel, target); err != nil {
						return err
					}
					fmt.Fprintf(s.Out, "restored symlink %s -> %s from %s; the replaced version is in the local history\n", args[0], target, id)
					return nil
				}
				data, err = os.ReadFile(saved)
			case strings.HasPrefix(id, "R"):
				data, err = s.C.TrashGet(cmd.Context(), id[1:], rel)
			default:
				err = fmt.Errorf("invalid id %q (see sgp history)", id)
			}
			if err != nil {
				return err
			}
			if output != "" {
				return os.WriteFile(output, data, 0o644)
			}
			if err := s.RestoreLocal(rel, data); err != nil {
				return err
			}
			fmt.Fprintf(s.Out, "restored %s from %s; the replaced version is in the local history\n", args[0], id)
			return nil
		},
	}
	cmd.Flags().StringVarP(&output, "output", "o", "", "write to this file instead of the working copy")
	return cmd
}
