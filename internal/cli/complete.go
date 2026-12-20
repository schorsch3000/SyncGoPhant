package cli

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/schorsch3000/SyncGoPhant/internal/plan"
	"github.com/schorsch3000/SyncGoPhant/internal/project"
	"github.com/schorsch3000/SyncGoPhant/internal/syncer"
)

// Completion never blocks long: the remote side gets a short network
// budget, then the cached manifest is used and refreshed in the background.

const defaultCompletionTimeout = 300 * time.Millisecond

type compContext struct {
	s      *syncer.Syncer
	an     *syncer.Analysis
	cwdRel string // cwd relative to the project root, "" = root
}

func loadCompletion(cmd *cobra.Command) *compContext {
	p, err := loadProject()
	if err != nil {
		return nil
	}
	s, err := syncer.Open(p)
	if err != nil {
		return nil
	}
	s.Out, s.Err = io.Discard, io.Discard
	s.Annotate = false
	timeout := defaultCompletionTimeout
	if v := p.Config.Completion.Timeout; v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			timeout = d
		}
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
	defer cancel()
	if timeout <= 0 {
		ctx, cancel = context.WithCancel(cmd.Context())
		cancel() // cache only
	}
	an, fresh, err := s.AnalyzeQuick(ctx, nil)
	if err != nil {
		return nil
	}
	if !fresh && timeout > 0 {
		refreshInBackground(p)
	}
	d, _ := cwd()
	rel, err := p.Rel(d, ".")
	if err != nil {
		rel = ""
	}
	return &compContext{s: s, an: an, cwdRel: rel}
}

// refreshInBackground starts a detached `sgp __refresh` to update the cache,
// at most every 30 seconds.
func refreshInBackground(p *project.Project) {
	stamp := p.Path("cache", "refresh.stamp")
	if st, err := os.Stat(stamp); err == nil && time.Since(st.ModTime()) < 30*time.Second {
		return
	}
	os.MkdirAll(p.Path("cache"), 0o755)
	os.WriteFile(stamp, nil, 0o644)
	exe, err := os.Executable()
	if err != nil {
		return
	}
	cmd := exec.Command(exe, "-C", p.Root, "__refresh")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if cmd.Start() == nil {
		cmd.Process.Release()
	}
}

func newRefreshCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "__refresh",
		Hidden: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := openSyncer()
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Minute)
			defer cancel()
			_, err = s.RemoteTree(ctx, nil, nil)
			return err
		},
	}
}

// display maps a project path to a path relative to cwd ("" if outside).
func (c *compContext) display(p string) (string, bool) {
	if c.cwdRel == "" {
		return p, true
	}
	if p == c.cwdRel {
		return ".", true
	}
	if strings.HasPrefix(p, c.cwdRel+"/") {
		return p[len(c.cwdRel)+1:], true
	}
	return "", false
}

// candidates turns project paths (with descriptions) into completions for
// toComplete. Long lists are collapsed to the next path segment, so big
// trees complete directory by directory.
func (c *compContext) candidates(items map[string]string, dirs map[string]bool, toComplete string, collapse bool) ([]string, cobra.ShellCompDirective) {
	type cand struct{ text, desc string }
	var list []cand
	for p, desc := range items {
		d, ok := c.display(p)
		if !ok || d == "." || !strings.HasPrefix(d, toComplete) {
			continue
		}
		if dirs[p] {
			d += "/"
		}
		list = append(list, cand{d, desc})
	}
	if collapse || len(list) > 100 {
		seen := map[string]string{}
		for _, x := range list {
			rest := x.text[len(toComplete):]
			if i := strings.Index(rest, "/"); i >= 0 && i < len(rest)-1 {
				seen[toComplete+rest[:i+1]] = ""
			} else if _, ok := seen[x.text]; !ok {
				seen[x.text] = x.desc
			}
		}
		list = list[:0]
		for t, d := range seen {
			list = append(list, cand{t, d})
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].text < list[j].text })
	out := make([]string, 0, len(list))
	noSpace := false
	for _, x := range list {
		if strings.HasSuffix(x.text, "/") {
			noSpace = true
		}
		if x.desc != "" {
			out = append(out, x.text+"\t"+x.desc)
		} else {
			out = append(out, x.text)
		}
	}
	dir := cobra.ShellCompDirectiveNoFileComp
	if noSpace {
		dir |= cobra.ShellCompDirectiveNoSpace
	}
	return out, dir
}

// changedCompletion completes paths with planned actions selected by keep,
// plus their parent directories.
func changedCompletion(keep func(plan.Action) bool) cobra.CompletionFunc {
	return func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		c := loadCompletion(cmd)
		if c == nil {
			return nil, cobra.ShellCompDirectiveDefault
		}
		items, dirs := map[string]string{}, map[string]bool{}
		for _, a := range c.an.Plan.Actions {
			if !keep(a) {
				continue
			}
			items[a.Path] = a.Kind.String() + ": " + a.Reason
			if a.Dir {
				dirs[a.Path] = true
			}
			for d := path.Dir(a.Path); d != "."; d = path.Dir(d) {
				if _, ok := items[d]; !ok {
					items[d] = ""
				}
				dirs[d] = true
			}
		}
		return c.candidates(items, dirs, toComplete, false)
	}
}

// treeCompletion completes any path known locally or remotely.
func treeCompletion(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	c := loadCompletion(cmd)
	if c == nil {
		return nil, cobra.ShellCompDirectiveDefault
	}
	items, dirs := map[string]string{}, map[string]bool{}
	for _, t := range []plan.Tree{c.an.Local.Tree, c.an.Remote} {
		for p, e := range t {
			items[p] = ""
			if e.Type == plan.Dir {
				dirs[p] = true
			}
		}
	}
	return c.candidates(items, dirs, toComplete, true)
}

func isUp(a plan.Action) bool   { return a.Kind.Direction() == plan.Up || a.Kind == plan.Conflict }
func isDown(a plan.Action) bool { return a.Kind.Direction() == plan.Down || a.Kind == plan.Conflict }
func isConflict(a plan.Action) bool {
	return a.Kind == plan.Conflict
}
func isChange(a plan.Action) bool {
	return a.Kind != plan.Record && a.Kind != plan.Forget
}

func restoreCompletion(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	s, err := openSyncer()
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	var scope plan.Scope
	if len(args) == 1 {
		rels, err := relArgs(s.P, args)
		if err != nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		scope = plan.Scope{rels[0]}
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), defaultCompletionTimeout)
	defer cancel()
	vs, err := listVersions(ctx, s, scope, true)
	if err != nil {
		vs, _ = listVersions(cmd.Context(), s, scope, false)
	}
	var out []string
	for _, v := range vs {
		if len(args) == 0 {
			out = append(out, v.path)
		} else if v.path == scope[0] {
			out = append(out, v.id+"\t"+v.where+" "+v.when.Format("2006-01-02 15:04:05")+" "+project.FormatSize(v.size))
		}
	}
	sort.Strings(out)
	return compactStrings(out), cobra.ShellCompDirectiveNoFileComp
}

func compactStrings(s []string) []string {
	out := s[:0]
	for i, x := range s {
		if i == 0 || x != s[i-1] {
			out = append(out, x)
		}
	}
	return out
}

// setupCompletion attaches completion functions to commands.
func setupCompletion(root *cobra.Command) {
	root.MarkPersistentFlagDirname("dir")
	for _, c := range root.Commands() {
		switch c.Name() {
		case "push":
			c.ValidArgsFunction = changedCompletion(isUp)
		case "pull":
			c.ValidArgsFunction = changedCompletion(isDown)
		case "resolve":
			c.ValidArgsFunction = changedCompletion(isConflict)
		case "diff":
			c.ValidArgsFunction = changedCompletion(isChange)
		case "status", "sync", "ignored", "ignore", "rules", "history", "watch", "plan", "lock", "unlock", "log":
			c.ValidArgsFunction = treeCompletion
		case "check-ignore":
			c.ValidArgsFunction = func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
				return nil, cobra.ShellCompDirectiveDefault
			}
		case "restore":
			c.ValidArgsFunction = restoreCompletion
		case "init", "clone":
			c.ValidArgsFunction = func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
				return nil, cobra.ShellCompDirectiveFilterDirs
			}
		}
	}
}
