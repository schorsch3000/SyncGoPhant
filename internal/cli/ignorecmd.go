package cli

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"syncgophant/internal/ignore"
	"syncgophant/internal/project"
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

func readRootIgnore(p *project.Project) ([]string, error) {
	b, err := os.ReadFile(p.Abs(ignore.FileName))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	s := strings.TrimSuffix(string(b), "\n")
	if s == "" {
		return nil, nil
	}
	return strings.Split(s, "\n"), nil
}

func writeRootIgnore(p *project.Project, lines []string) error {
	out := strings.Join(lines, "\n")
	if out != "" {
		out += "\n"
	}
	return project.WriteFileAtomic(p.Abs(ignore.FileName), []byte(out), 0o644)
}

func newIgnoreCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "ignore <paths...>",
		Short: "Add paths to the root " + ignore.FileName + " (absolute or relative to the current directory)",
		Long: `Add paths to the root ` + ignore.FileName + ` as exact, anchored rules.

Ignored paths are left alone on both sides: nothing is deleted, they just
stop being synced.`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := loadProject()
			if err != nil {
				return err
			}
			lines, err := readRootIgnore(p)
			if err != nil {
				return err
			}
			orig := append([]string(nil), lines...)
			var added []string
			for _, arg := range args {
				rel, isDir, err := ignoreTarget(p, arg)
				if err != nil {
					return err
				}
				m, err := p.Matcher()
				if err != nil {
					return err
				}
				m.AddRules("", ignore.FileName, lines)
				if mt := m.Match(rel, isDir); mt.Ignored {
					fmt.Printf("%s: already ignored by %s\n", arg, describe(mt))
					continue
				}
				lines = append(lines, ignore.EscapePath(rel, isDir))
				m.AddRules("", ignore.FileName, lines)
				if mt := m.Match(rel, isDir); !mt.Ignored {
					return fmt.Errorf("%s: would still not be ignored (re-included by %s); nothing changed", arg, describe(mt))
				}
				added = append(added, arg)
			}
			if len(lines) == len(orig) {
				return nil
			}
			if err := writeRootIgnore(p, lines); err != nil {
				return err
			}
			for _, a := range added {
				fmt.Printf("ignored %s\n", a)
			}
			return nil
		},
	}
}

func newUnignoreCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "unignore <paths...>",
		Short: "Remove exact rules for paths from the root " + ignore.FileName,
		Long: `Remove the rules that ignore exactly these paths from the root ` + ignore.FileName + `.

Only exact, anchored rules (as written by sgp ignore) are removed. Paths
ignored by a wildcard rule, a rule that matches at any depth, a rule in a
nested ignore file, a config rule or because a parent directory is ignored
are refused; edit the rules by hand for those.`,
		Args:              cobra.MinimumNArgs(1),
		ValidArgsFunction: unignoreCompletion,
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := loadProject()
			if err != nil {
				return err
			}
			lines, err := readRootIgnore(p)
			if err != nil {
				return err
			}
			var done []string
			for _, arg := range args {
				rel, isDir, err := ignoreTarget(p, arg)
				if err != nil {
					return err
				}
				next, err := unignoreOne(p, lines, arg, rel, isDir)
				if err != nil {
					return err
				}
				if next != nil {
					lines = next
					done = append(done, arg)
				}
			}
			if len(done) == 0 {
				return nil
			}
			if err := writeRootIgnore(p, lines); err != nil {
				return err
			}
			for _, a := range done {
				fmt.Printf("unignored %s\n", a)
			}
			return nil
		},
	}
}

// unignoreOne removes the exact rules ignoring rel from lines. It returns
// nil if rel isn't ignored, and an error if a rule it may not remove is
// involved.
func unignoreOne(p *project.Project, lines []string, arg, rel string, isDir bool) ([]string, error) {
	m, err := p.Matcher()
	if err != nil {
		return nil, err
	}
	changed := false
	for {
		m.AddRules("", ignore.FileName, lines)
		mt := m.Match(rel, isDir)
		switch {
		case !mt.Ignored && !changed:
			fmt.Printf("%s: not ignored\n", arg)
			return nil, nil
		case !mt.Ignored:
			return lines, nil
		case mt.Path != rel:
			return nil, fmt.Errorf("%s: ignored because its parent %s/ is ignored by %s; unignore %s/ instead (nothing changed)",
				arg, mt.Path, describe(mt), mt.Path)
		case mt.Source == "built-in":
			return nil, fmt.Errorf("%s: always ignored (%s)", arg, mt.Pattern)
		case mt.Line == 0:
			return nil, fmt.Errorf("%s: ignored by the rule %q in %s; change it there (nothing changed)", arg, mt.Pattern, project.DirName+"/config.yaml")
		case mt.Source != ignore.FileName:
			return nil, fmt.Errorf("%s: ignored by %s, not the root %s; edit that file (nothing changed)", arg, describe(mt), ignore.FileName)
		}
		lit, ok := ignore.LiteralPath(mt.Pattern)
		if !ok || lit != rel {
			kind := "wildcard rule"
			if !strings.ContainsAny(mt.Pattern, "*?[") {
				kind = "rule (it matches that name at any depth)"
			}
			return nil, fmt.Errorf("%s: ignored by the %s %s; refusing to change it, edit %s by hand (nothing changed)",
				arg, kind, describe(mt), ignore.FileName)
		}
		lines = append(append([]string(nil), lines[:mt.Line-1]...), lines[mt.Line:]...)
		changed = true
	}
}

// unignoreCompletion offers the paths with exact rules in the root ignore
// file, relative to the current directory.
func unignoreCompletion(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	p, err := loadProject()
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	f, err := os.Open(p.Abs(ignore.FileName))
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	defer f.Close()
	d, _ := cwd()
	here, err := p.Rel(d, ".")
	if err != nil {
		here = ""
	}
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		lit, ok := ignore.LiteralPath(sc.Text())
		if !ok {
			continue
		}
		show := lit
		if here != "" {
			if !strings.HasPrefix(lit, here+"/") {
				continue
			}
			show = lit[len(here)+1:]
		}
		if strings.HasSuffix(sc.Text(), "/") {
			show += "/"
		}
		if strings.HasPrefix(show, toComplete) {
			out = append(out, show)
		}
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}
