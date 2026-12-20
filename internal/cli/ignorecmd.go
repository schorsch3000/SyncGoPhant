package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/schorsch3000/SyncGoPhant/internal/ignore"
	"github.com/schorsch3000/SyncGoPhant/internal/project"
)

// ignoreTarget resolves a path argument (absolute or relative to the
// current directory) to a project path and whether it is a directory.
func ignoreTarget(p *project.Project, arg string) (string, bool, error) {
	rels, err := relArgs(p, []string{arg})
	if err != nil {
		return "", false, err
	}
	rel := rels[0]
	if rel == "" {
		return "", false, errors.New("cannot (un)ignore the project root")
	}
	return rel, strings.HasSuffix(arg, "/") || isDirMatch(p.Abs(rel)), nil
}

// ignoreFileFor resolves the ignore file to write: --ignorefile (a
// directory or an ignore file, absolute or relative to the current
// directory), --here (the current directory) or the root file. It returns
// the file's project-relative path and its directory ("" = root).
func ignoreFileFor(p *project.Project, here bool, file string) (source, dir string, err error) {
	switch {
	case file != "" && here:
		return "", "", errors.New("use either --here or --ignorefile")
	case here:
		file = "."
	case file == "":
		return ignore.FileName, "", nil
	}
	d, err := cwd()
	if err != nil {
		return "", "", err
	}
	abs := file
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(d, abs)
	}
	if filepath.Base(abs) == ignore.FileName && !isDirMatch(abs) {
		abs = filepath.Dir(abs)
	} else if st, err := os.Stat(abs); err != nil || !st.IsDir() {
		return "", "", fmt.Errorf("%s: not a directory or %s file", file, ignore.FileName)
	}
	rel, err := p.Rel(d, abs)
	if err != nil {
		return "", "", err
	}
	if rel == project.DirName || strings.HasPrefix(rel, project.DirName+"/") {
		return "", "", fmt.Errorf("%s: inside %s", file, project.DirName)
	}
	return path.Join(rel, ignore.FileName), rel, nil
}

func newIgnoreCmd() *cobra.Command {
	var here bool
	var file string
	cmd := &cobra.Command{
		Use:   "ignore <paths...>",
		Short: "Add exact rules for paths to an " + ignore.FileName + " (root by default)",
		Long: `Add paths (absolute or relative to the current directory) as exact,
anchored rules to the root ` + ignore.FileName + `, or with --here to the one in the
current directory, or with --ignorefile to the one in the given directory.
The paths must lie below that file's directory.

Ignored paths are left alone on both sides: nothing is deleted, they just
stop being synced.`,
		Example: `  sgp ignore cache/                 # root .sgpignore: /lib/cache/
  sgp ignore --here cache/          # ./.sgpignore: /cache/
  sgp ignore --ignorefile .. foo    # ../.sgpignore: /lib/foo`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := loadProject()
			if err != nil {
				return err
			}
			source, dir, err := ignoreFileFor(p, here, file)
			if err != nil {
				return err
			}
			files := &ignoreFiles{p: p, lines: map[string][]string{}}
			lines, err := files.get(source)
			if err != nil {
				return err
			}
			var added []string
			for _, arg := range args {
				rel, isDir, err := ignoreTarget(p, arg)
				if err != nil {
					return err
				}
				sub := rel
				if dir != "" {
					if !strings.HasPrefix(rel, dir+"/") {
						return fmt.Errorf("%s: not below %s/, where %s is", arg, dir, source)
					}
					sub = rel[len(dir)+1:]
				}
				m, err := files.matcher()
				if err != nil {
					return err
				}
				if mt := m.Match(rel, isDir); mt.Ignored {
					fmt.Printf("%s: already ignored by %s\n", arg, describe(mt))
					continue
				}
				lines = append(lines, ignore.EscapePath(sub, isDir))
				files.lines[source] = lines
				if m, err = files.matcher(); err != nil {
					return err
				}
				if mt := m.Match(rel, isDir); !mt.Ignored {
					return fmt.Errorf("%s: would still not be ignored (re-included by %s); nothing changed", arg, describe(mt))
				}
				added = append(added, arg)
			}
			if len(added) == 0 {
				return nil
			}
			files.changed = append(files.changed, source)
			if err := files.save(); err != nil {
				return err
			}
			for _, a := range added {
				fmt.Printf("ignored %s (%s)\n", a, source)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&here, "here", false, "write to the "+ignore.FileName+" in the current directory")
	cmd.Flags().StringVar(&file, "ignorefile", "", "write to the "+ignore.FileName+" in this directory (or this "+ignore.FileName+" file)")
	cmd.MarkFlagDirname("ignorefile")
	return cmd
}

func newUnignoreCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "unignore <paths...>",
		Short: "Remove the exact rules for paths from " + ignore.FileName + " files",
		Long: `Remove the rules that ignore exactly these paths, from the root or a nested
` + ignore.FileName + `.

Only exact, anchored rules (as written by sgp ignore) are removed. Paths
ignored by a wildcard rule, a rule that matches at any depth, a config rule
or because a parent directory is ignored are refused; edit the rules by hand
for those.`,
		Args:              cobra.MinimumNArgs(1),
		ValidArgsFunction: unignoreCompletion,
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := loadProject()
			if err != nil {
				return err
			}
			files := &ignoreFiles{p: p, lines: map[string][]string{}}
			var done []string
			for _, arg := range args {
				rel, isDir, err := ignoreTarget(p, arg)
				if err != nil {
					return err
				}
				ok, err := files.unignore(arg, rel, isDir)
				if err != nil {
					return err
				}
				if ok {
					done = append(done, arg)
				}
			}
			if err := files.save(); err != nil {
				return err
			}
			for _, a := range done {
				fmt.Printf("unignored %s\n", a)
			}
			return nil
		},
	}
}

// ignoreFiles holds edited copies of ignore files, keyed by their
// project-relative path.
type ignoreFiles struct {
	p       *project.Project
	lines   map[string][]string
	changed []string
}

func (f *ignoreFiles) get(source string) ([]string, error) {
	if l, ok := f.lines[source]; ok {
		return l, nil
	}
	b, err := os.ReadFile(f.p.Abs(source))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	var l []string
	if s := strings.TrimSuffix(string(b), "\n"); s != "" {
		l = strings.Split(s, "\n")
	}
	f.lines[source] = l
	return l, nil
}

// matcher returns a matcher that sees the edited copies.
func (f *ignoreFiles) matcher() (*ignore.Matcher, error) {
	m, err := f.p.Matcher()
	if err != nil {
		return nil, err
	}
	for source, l := range f.lines {
		dir := path.Dir(source)
		if dir == "." {
			dir = ""
		}
		m.AddRules(dir, source, l)
	}
	return m, nil
}

// unignore removes the exact rules ignoring rel. It reports false if rel
// isn't ignored, and an error (changing nothing) if a rule it may not remove
// is involved.
func (f *ignoreFiles) unignore(arg, rel string, isDir bool) (bool, error) {
	backup := map[string][]string{}
	for k, v := range f.lines {
		backup[k] = v
	}
	fail := func(format string, a ...any) (bool, error) {
		f.lines = backup
		return false, fmt.Errorf(format+" (nothing changed)", a...)
	}
	var touched []string
	for {
		m, err := f.matcher()
		if err != nil {
			return false, err
		}
		mt := m.Match(rel, isDir)
		switch {
		case !mt.Ignored && len(touched) == 0:
			fmt.Printf("%s: not ignored\n", arg)
			return false, nil
		case !mt.Ignored:
			f.changed = append(f.changed, touched...)
			return true, nil
		case mt.Path != rel:
			return fail("%s: ignored because its parent %s/ is ignored by %s; unignore %s/ instead", arg, mt.Path, describe(mt), mt.Path)
		case mt.Source == "built-in":
			return fail("%s: always ignored (%s)", arg, mt.Pattern)
		case mt.Line == 0:
			return fail("%s: ignored by the rule %q in %s; change it there", arg, mt.Pattern, project.DirName+"/config.yaml")
		}
		lit, ok := ignore.LiteralPath(mt.Pattern)
		if dir := path.Dir(mt.Source); ok && dir != "." {
			lit = dir + "/" + lit
		}
		if !ok || lit != rel {
			kind := "wildcard rule"
			if !strings.ContainsAny(mt.Pattern, "*?[") {
				kind = "rule (it matches that name at any depth)"
			}
			return fail("%s: ignored by the %s %s; refusing to change it, edit %s by hand", arg, kind, describe(mt), mt.Source)
		}
		l, err := f.get(mt.Source)
		if err != nil {
			return false, err
		}
		if mt.Line > len(l) {
			return fail("%s: %s changed while reading it", arg, mt.Source)
		}
		f.lines[mt.Source] = append(append([]string(nil), l[:mt.Line-1]...), l[mt.Line:]...)
		touched = append(touched, mt.Source)
	}
}

// save writes the changed files. A nested file left without any line is
// removed; the root file is kept.
func (f *ignoreFiles) save() error {
	seen := map[string]bool{}
	for _, source := range f.changed {
		if seen[source] {
			continue
		}
		seen[source] = true
		l := f.lines[source]
		if len(l) == 0 && source != ignore.FileName {
			if err := os.Remove(f.p.Abs(source)); err != nil && !os.IsNotExist(err) {
				return err
			}
			continue
		}
		out := strings.Join(l, "\n")
		if out != "" {
			out += "\n"
		}
		if err := project.WriteFileAtomic(f.p.Abs(source), []byte(out), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// unignoreCompletion offers the paths with exact rules in any ignore file,
// relative to the current directory.
func unignoreCompletion(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	p, err := loadProject()
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	m, err := p.Matcher()
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	d, _ := cwd()
	here, err := p.Rel(d, ".")
	if err != nil {
		here = ""
	}
	var out []string
	filepath.WalkDir(p.Root, func(abs string, e fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		r, _ := filepath.Rel(p.Root, abs)
		rel := filepath.ToSlash(r)
		if e.IsDir() {
			if rel != "." && (e.Name() == project.DirName || m.Ignored(rel, true)) {
				return fs.SkipDir // rules in ignored dirs don't apply
			}
			return nil
		}
		if e.Name() != ignore.FileName {
			return nil
		}
		dir := path.Dir(rel)
		f, err := os.Open(abs)
		if err != nil {
			return nil
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			lit, ok := ignore.LiteralPath(sc.Text())
			if !ok {
				continue
			}
			if dir != "." {
				lit = dir + "/" + lit
			}
			show := lit
			if here != "" {
				if !strings.HasPrefix(lit, here+"/") {
					continue
				}
				show = lit[len(here)+1:]
			}
			if strings.HasSuffix(strings.TrimSpace(sc.Text()), "/") {
				show += "/"
			}
			if strings.HasPrefix(show, toComplete) {
				out = append(out, show)
			}
		}
		return nil
	})
	sort.Strings(out)
	return compactStrings(out), cobra.ShellCompDirectiveNoFileComp
}
