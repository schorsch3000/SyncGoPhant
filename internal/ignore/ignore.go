// Package ignore implements .sgpignore matching with gitignore semantics,
// including nested ignore files.
package ignore

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

// FileName is the name of ignore files.
const FileName = ".sgpignore"

// Match explains why a path is (not) ignored.
type Match struct {
	Ignored bool
	Source  string // ignore file (project-relative), "built-in" or "" if no rule matched
	Line    int
	Pattern string
	Path    string // the path the rule matched: the path itself or an ignored parent
}

type pattern struct {
	re      *regexp.Regexp
	negate  bool
	dirOnly bool
	line    int
	text    string
}

type file struct {
	source   string
	patterns []pattern
}

// Matcher evaluates ignore rules for a project tree. It is safe for
// concurrent use.
type Matcher struct {
	root  string
	rules []rule
	mu    sync.Mutex
	files map[string]*file // dir -> parsed ignore file (nil if none)
	memo  map[string]Match // dir -> result
}

// New returns a matcher for the project rooted at root.
func New(root string) *Matcher {
	return &Matcher{root: root, files: map[string]*file{}, memo: map[string]Match{}}
}

// Ignored reports whether rel is ignored.
func (m *Matcher) Ignored(rel string, isDir bool) bool { return m.Match(rel, isDir).Ignored }

// Match evaluates rel (slash-separated, relative to the root). A path is
// ignored if it or one of its parent directories is ignored.
func (m *Matcher) Match(rel string, isDir bool) Match {
	if rel == "" || rel == "." {
		return Match{}
	}
	if dir := path.Dir(rel); dir != "." {
		if pm := m.matchDir(dir); pm.Ignored {
			return pm
		}
	}
	if isDir {
		return m.matchDir(rel)
	}
	return m.matchOne(rel, false)
}

func (m *Matcher) matchDir(dir string) Match {
	m.mu.Lock()
	r, ok := m.memo[dir]
	m.mu.Unlock()
	if ok {
		return r
	}
	if parent := path.Dir(dir); parent != "." {
		r = m.matchDir(parent)
	}
	if !r.Ignored {
		r = m.matchOne(dir, true)
	}
	m.mu.Lock()
	m.memo[dir] = r
	m.mu.Unlock()
	return r
}

// matchOne evaluates the rules for rel itself, ignoring parents.
func (m *Matcher) matchOne(rel string, isDir bool) Match {
	base := path.Base(rel)
	if base == FileName || base == ".sgp" {
		return Match{Ignored: true, Source: "built-in", Pattern: base, Path: rel}
	}
	if isDir && m.root != "" {
		if st, err := os.Stat(filepath.Join(m.root, filepath.FromSlash(rel), ".sgp")); err == nil && st.IsDir() {
			return Match{Ignored: true, Source: "built-in", Pattern: "nested working copy", Path: rel}
		}
	}
	if mode, i := m.Mode(rel, isDir); mode == ModeIgnore {
		r := m.rules[i]
		return Match{Ignored: true, Source: r.source, Pattern: r.text, Path: rel}
	}
	var res Match
	dirs := []string{""}
	if d := path.Dir(rel); d != "." {
		parts := strings.Split(d, "/")
		for i := range parts {
			dirs = append(dirs, strings.Join(parts[:i+1], "/"))
		}
	}
	for _, d := range dirs {
		f := m.load(d)
		if f == nil {
			continue
		}
		sub := rel
		if d != "" {
			sub = rel[len(d)+1:]
		}
		for _, p := range f.patterns {
			if p.dirOnly && !isDir {
				continue
			}
			if p.re.MatchString(sub) {
				res = Match{Ignored: !p.negate, Source: f.source, Line: p.line, Pattern: p.text, Path: rel}
			}
		}
	}
	return res
}

func (m *Matcher) load(dir string) *file {
	m.mu.Lock()
	f, ok := m.files[dir]
	m.mu.Unlock()
	if ok {
		return f
	}
	if m.root != "" {
		src := path.Join(dir, FileName)
		if fh, err := os.Open(filepath.Join(m.root, filepath.FromSlash(src))); err == nil {
			f = Parse(src, fh)
			fh.Close()
		}
	}
	m.mu.Lock()
	m.files[dir] = f
	m.mu.Unlock()
	return f
}

// AddRules adds rules for dir as if they came from an ignore file there.
// Used for tests and built-in defaults.
func (m *Matcher) AddRules(dir, source string, lines []string) {
	f := Parse(source, strings.NewReader(strings.Join(lines, "\n")))
	m.mu.Lock()
	m.files[dir] = f
	m.memo = map[string]Match{}
	m.mu.Unlock()
}

// Parse reads gitignore-style rules.
func Parse(source string, r io.Reader) *file {
	f := &file{source: source}
	sc := bufio.NewScanner(r)
	n := 0
	for sc.Scan() {
		n++
		if p, ok := compile(sc.Text()); ok {
			p.line = n
			f.patterns = append(f.patterns, p)
		}
	}
	return f
}

func compile(line string) (pattern, bool) {
	line = strings.TrimSuffix(line, "\r")
	// Trailing spaces are ignored unless escaped.
	for strings.HasSuffix(line, " ") && !strings.HasSuffix(line, `\ `) {
		line = line[:len(line)-1]
	}
	if line == "" || strings.HasPrefix(line, "#") {
		return pattern{}, false
	}
	p := pattern{text: line}
	if strings.HasPrefix(line, "!") {
		p.negate = true
		line = line[1:]
	} else if strings.HasPrefix(line, `\!`) || strings.HasPrefix(line, `\#`) {
		line = line[1:]
	}
	if strings.HasSuffix(line, "/") {
		p.dirOnly = true
		line = strings.TrimRight(line, "/")
	}
	if line == "" {
		return pattern{}, false
	}
	// A pattern with a slash (other than trailing) is anchored to the
	// ignore file's directory; otherwise it matches at any depth.
	if strings.Contains(line, "/") {
		line = strings.TrimPrefix(line, "/")
	} else {
		line = "**/" + line
	}
	re, err := regexp.Compile("^" + globToRegexp(line) + "$")
	if err != nil {
		return pattern{}, false
	}
	p.re = re
	return p, true
}

func globToRegexp(g string) string {
	var b strings.Builder
	for i := 0; i < len(g); i++ {
		c := g[i]
		switch {
		case strings.HasPrefix(g[i:], "**/"):
			b.WriteString("(?:.*/)?")
			i += 2
		case strings.HasPrefix(g[i:], "/**") && i+3 == len(g):
			b.WriteString("/.*")
			i += 2
		case strings.HasPrefix(g[i:], "**"):
			b.WriteString(".*")
			i++
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		case c == '\\' && i+1 < len(g):
			i++
			b.WriteString(regexp.QuoteMeta(string(g[i])))
		case c == '[':
			end := strings.IndexByte(g[i+1:], ']')
			if end < 0 {
				b.WriteString(`\[`)
				continue
			}
			class := g[i+1 : i+1+end]
			if strings.HasPrefix(class, "!") {
				class = "^" + class[1:]
			}
			b.WriteString("[" + strings.ReplaceAll(class, `\`, `\\`) + "]")
			i += end + 1
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	return b.String()
}

// Sync modes.
const (
	ModeSync     = "sync"
	ModePullOnly = "pull-only"
	ModePushOnly = "push-only"
	ModeIgnore   = "ignore"
)

// Rule assigns a mode to paths matching Path (gitignore glob syntax,
// relative to the project root).
type Rule struct {
	Path  string `yaml:"path"`
	Mode  string `yaml:"mode"`
	Watch *bool  `yaml:"watch,omitempty"`
}

type rule struct {
	pattern
	mode   string
	source string
	watch  bool
}

// SetRules installs mode rules. First match wins; a rule matching a
// directory applies to everything inside it.
func (m *Matcher) SetRules(rules []Rule) error {
	var out []rule
	for i, r := range rules {
		switch r.Mode {
		case ModeSync, ModePullOnly, ModePushOnly, ModeIgnore:
		case "":
			r.Mode = ModeSync
		default:
			return fmt.Errorf("rules[%d]: unknown mode %q (sync, pull-only, push-only, ignore)", i, r.Mode)
		}
		p, ok := compile(r.Path)
		if !ok || p.negate {
			return fmt.Errorf("rules[%d]: invalid path pattern %q", i, r.Path)
		}
		out = append(out, rule{pattern: p, mode: r.Mode, source: fmt.Sprintf("config.yaml rules[%d]", i), watch: r.Watch == nil || *r.Watch})
	}
	m.mu.Lock()
	m.rules = out
	m.memo = map[string]Match{}
	m.mu.Unlock()
	return nil
}

// Mode returns the sync mode of rel and the index of the deciding rule
// (-1 if no rule matched, mode sync).
func (m *Matcher) Mode(rel string, isDir bool) (string, int) {
	if len(m.rules) == 0 || rel == "" {
		return ModeSync, -1
	}
	cands := []string{rel}
	for d := path.Dir(rel); d != "."; d = path.Dir(d) {
		cands = append(cands, d)
	}
	for i, r := range m.rules {
		for j, c := range cands {
			if r.dirOnly && j == 0 && !isDir {
				continue
			}
			if r.re.MatchString(c) {
				return r.mode, i
			}
		}
	}
	return ModeSync, -1
}

// Polled reports whether watch mode polls rel for remote changes (rules
// with watch: false are skipped).
func (m *Matcher) Polled(rel string, isDir bool) bool {
	_, i := m.Mode(rel, isDir)
	return i < 0 || m.rules[i].watch
}

// RuleSource describes rule i.
func (m *Matcher) RuleSource(i int) (source, pattern string) {
	if i < 0 || i >= len(m.rules) {
		return "", ""
	}
	return m.rules[i].source, m.rules[i].text
}

// DefaultFile is the content of a freshly generated .sgpignore.
const DefaultFile = `# SyncGoPhant ignore rules (gitignore syntax).
# Nested .sgpignore files in subdirectories work like nested .gitignore files.
# Show what is ignored: sgp ignored    Explain a path: sgp check-ignore <path>

.git/
.idea/
.vscode/
*.swp
*.swo
*~
.#*
.DS_Store
4913
`

// EscapePath returns an ignore rule that matches exactly rel (relative to
// the ignore file's directory): anchored, with glob characters escaped.
func EscapePath(rel string, isDir bool) string {
	var b strings.Builder
	b.WriteByte('/')
	for _, c := range rel {
		if strings.ContainsRune(`*?[\`, c) {
			b.WriteByte('\\')
		}
		b.WriteRune(c)
	}
	s := b.String()
	if strings.HasSuffix(s, " ") {
		s = s[:len(s)-1] + `\ `
	}
	if isDir {
		s += "/"
	}
	return s
}

// LiteralPath reports whether an ignore pattern matches exactly one path:
// anchored, not negated, no wildcards. It returns that path (relative to
// the ignore file's directory).
func LiteralPath(pattern string) (string, bool) {
	p := strings.TrimSuffix(pattern, "\r")
	for strings.HasSuffix(p, " ") && !strings.HasSuffix(p, `\ `) {
		p = p[:len(p)-1]
	}
	if p == "" || p[0] == '!' || p[0] == '#' {
		return "", false
	}
	p = strings.TrimRight(p, "/")
	if !strings.Contains(p, "/") {
		return "", false // matches at any depth
	}
	p = strings.TrimPrefix(p, "/")
	var b strings.Builder
	for i := 0; i < len(p); i++ {
		c := p[i]
		switch {
		case c == '\\' && i+1 < len(p):
			i++
			b.WriteByte(p[i])
		case c == '*' || c == '?' || c == '[':
			return "", false
		default:
			b.WriteByte(c)
		}
	}
	return b.String(), b.Len() > 0
}
