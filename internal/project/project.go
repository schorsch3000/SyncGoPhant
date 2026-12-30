// Package project finds and loads a working copy: the directory containing
// .sgp/ with its config and secret.
package project

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/schorsch3000/SyncGoPhant/internal/ftpx"
	"github.com/schorsch3000/SyncGoPhant/internal/helper"
	"github.com/schorsch3000/SyncGoPhant/internal/ignore"
	"github.com/schorsch3000/SyncGoPhant/internal/remote"
)

// DirName is the name of the state directory that marks a working copy.
const DirName = ".sgp"

// ErrNotFound is returned when no working copy is found.
var ErrNotFound = errors.New("not inside an sgp working copy (no .sgp/ directory found; run `sgp init`)")

// Size is a byte size that accepts values like "50MB" in YAML.
type Size int64

func (s *Size) UnmarshalYAML(n *yaml.Node) error {
	v, err := ParseSize(n.Value)
	if err != nil {
		return err
	}
	*s = Size(v)
	return nil
}

func (s Size) MarshalYAML() (any, error) { return FormatSize(int64(s)), nil }

// ParseSize parses "123", "64KB", "50MB", "1GB" (binary units).
func ParseSize(v string) (int64, error) {
	v = strings.TrimSpace(strings.ToUpper(v))
	mult := int64(1)
	for _, u := range []struct {
		suffix string
		mult   int64
	}{{"GB", 1 << 30}, {"MB", 1 << 20}, {"KB", 1 << 10}, {"G", 1 << 30}, {"M", 1 << 20}, {"K", 1 << 10}, {"B", 1}} {
		if strings.HasSuffix(v, u.suffix) {
			v, mult = strings.TrimSpace(strings.TrimSuffix(v, u.suffix)), u.mult
			break
		}
	}
	n, err := strconv.ParseFloat(v, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("invalid size %q", v)
	}
	return int64(n * float64(mult)), nil
}

// FormatSize formats bytes human-readably.
func FormatSize(n int64) string {
	switch {
	case n >= 1<<30:
		return strconv.FormatFloat(float64(n)/(1<<30), 'f', 1, 64) + "GB"
	case n >= 1<<20:
		return strconv.FormatFloat(float64(n)/(1<<20), 'f', 1, 64) + "MB"
	case n >= 1<<10:
		return strconv.FormatFloat(float64(n)/(1<<10), 'f', 1, 64) + "KB"
	}
	return strconv.FormatInt(n, 10) + "B"
}

// Config is .sgp/config.yaml.
type Config struct {
	Remote struct {
		URL   string `yaml:"url"`
		Root  string `yaml:"root"`   // project subtree within the helper's jail
		KeyID string `yaml:"key_id"` // default k1
	} `yaml:"remote"`
	FTP     *ftpx.Config  `yaml:"ftp,omitempty"` // optional: only for installing/repairing the helper
	Include []string      `yaml:"include,omitempty"`
	Rules   []ignore.Rule `yaml:"rules,omitempty"`
	Lint    struct {
		PHP        string   `yaml:"php,omitempty"`        // auto | remote | local | off
		Extensions []string `yaml:"extensions,omitempty"` // default .php .phtml
	} `yaml:"lint"`
	Helper struct {
		Root      string   `yaml:"root,omitempty"` // jail on the server, "" = helper's directory
		DataDir   string   `yaml:"data_dir"`
		AllowHTTP bool     `yaml:"allow_http,omitempty"`
		AllowIPs  []string `yaml:"allow_ips,omitempty"`
	} `yaml:"helper"`
	Transfer struct {
		Workers    int    `yaml:"workers,omitempty"`
		BatchBytes Size   `yaml:"batch_bytes,omitempty"`  // upper bound, the server limits are applied too
		Compress   string `yaml:"compress,omitempty"`     // auto | always | never
		Timeout    string `yaml:"timeout,omitempty"`      // per request, default 10m
		Request    string `yaml:"request_mode,omitempty"` // auto | raw | multipart
	} `yaml:"transfer"`
	Manifest struct {
		Shards int `yaml:"shards,omitempty"`
	} `yaml:"manifest"`
	Merge struct {
		Tool string `yaml:"tool,omitempty"` // auto | builtin | meld | kdiff3 | vimdiff | code | phpstorm | template
	} `yaml:"merge"`
	Watch struct {
		Debounce  string `yaml:"debounce,omitempty"`   // default 500ms
		Poll      string `yaml:"poll,omitempty"`       // remote poll interval, default 30s
		AutoPull  *bool  `yaml:"auto_pull,omitempty"`  // default true
		AutoMerge string `yaml:"auto_merge,omitempty"` // true (default) | false | ask
		Notify    *bool  `yaml:"notify,omitempty"`     // desktop notifications, default true
	} `yaml:"watch"`
	Completion struct {
		Timeout string `yaml:"timeout,omitempty"` // network budget, default 300ms; 0 = cache only
	} `yaml:"completion"`
	History struct {
		MaxAge string `yaml:"max_age,omitempty"` // e.g. 30d
	} `yaml:"history"`
	Snapshot Snapshot `yaml:"snapshot,omitempty"`
}

// Snapshot configures sgp snapshot: commits of the remote state into a bare
// git repository.
type Snapshot struct {
	Repo        string `yaml:"repo,omitempty"`        // bare repository; relative to the working copy
	Branch      string `yaml:"branch,omitempty"`      // default main
	Author      string `yaml:"author,omitempty"`      // "Name <email>", default sgp snapshot <sgp@host>
	EmptyDirs   *bool  `yaml:"empty_dirs,omitempty"`  // keep empty directories with a placeholder; default true
	Placeholder string `yaml:"placeholder,omitempty"` // default .gitkeep
	Push        string `yaml:"push,omitempty"`        // remote to push to after each commit
	MaxLines    int    `yaml:"max_lines,omitempty"`   // commit body limit, default 1000
	RetryDelay  string `yaml:"retry_delay,omitempty"` // before refetching files that changed while downloading, default 5s
}

// Project is a loaded working copy.
type Project struct {
	Root   string // absolute working copy root
	Dir    string // absolute .sgp directory
	Config *Config
}

// Find searches from start upwards for a .sgp directory. $SGP_DIR, if set,
// names the working copy root directly.
func Find(start string) (*Project, error) {
	if env := os.Getenv("SGP_DIR"); env != "" {
		return Load(env)
	}
	dir, err := filepath.Abs(start)
	if err != nil {
		return nil, err
	}
	for {
		if st, err := os.Stat(filepath.Join(dir, DirName)); err == nil && st.IsDir() {
			return Load(dir)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil, ErrNotFound
		}
		dir = parent
	}
}

// Load loads the working copy at root.
func Load(root string) (*Project, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	p := &Project{Root: root, Dir: filepath.Join(root, DirName)}
	b, err := os.ReadFile(p.ConfigPath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%s missing", p.ConfigPath())
		}
		return nil, err
	}
	cfg := &Config{}
	if err := yaml.Unmarshal(b, cfg); err != nil {
		return nil, fmt.Errorf("%s: %w", p.ConfigPath(), err)
	}
	cfg.applyDefaults()
	p.Config = cfg
	return p, nil
}

func (c *Config) applyDefaults() {
	if c.Remote.KeyID == "" {
		c.Remote.KeyID = "k1"
	}
	c.Remote.Root = strings.Trim(c.Remote.Root, "/")
	if c.Transfer.Workers <= 0 {
		c.Transfer.Workers = 4
	}
	if c.Transfer.BatchBytes <= 0 {
		c.Transfer.BatchBytes = 32 << 20
	}
	if c.Transfer.Compress == "" {
		c.Transfer.Compress = "auto"
	}
	if c.Lint.PHP == "" {
		c.Lint.PHP = "auto"
	}
	if len(c.Lint.Extensions) == 0 {
		c.Lint.Extensions = []string{".php", ".phtml"}
	}
	if c.Manifest.Shards <= 0 {
		c.Manifest.Shards = 4
	}
	for i, inc := range c.Include {
		c.Include[i] = strings.Trim(filepath.ToSlash(filepath.Clean(inc)), "/")
	}
}

// ConfigPath is the config file location. It may be a symlink.
func (p *Project) ConfigPath() string { return filepath.Join(p.Dir, "config.yaml") }

// Path returns an absolute path inside .sgp.
func (p *Project) Path(elem ...string) string {
	return filepath.Join(append([]string{p.Dir}, elem...)...)
}

// Abs maps a project-relative slash path to an absolute local path.
func (p *Project) Abs(rel string) string {
	return filepath.Join(p.Root, filepath.FromSlash(rel))
}

// Rel converts a user-supplied path (relative to cwd or absolute) into a
// project-relative slash path. "" is the project root.
func (p *Project) Rel(cwd, arg string) (string, error) {
	a := arg
	if !filepath.IsAbs(a) {
		a = filepath.Join(cwd, a)
	}
	r, err := filepath.Rel(p.Root, filepath.Clean(a))
	if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%s is outside the working copy %s", arg, p.Root)
	}
	if r == "." {
		return "", nil
	}
	return filepath.ToSlash(r), nil
}

// Matcher returns the ignore matcher with the config's mode rules.
func (p *Project) Matcher() (*ignore.Matcher, error) {
	m := ignore.New(p.Root)
	if err := m.SetRules(p.Config.Rules); err != nil {
		return nil, fmt.Errorf("%s: %w", p.ConfigPath(), err)
	}
	return m, nil
}

// Secret returns the shared secret from $SGP_SECRET or .sgp/secret (base64).
func (p *Project) Secret() ([]byte, error) {
	v := os.Getenv("SGP_SECRET")
	if v == "" {
		b, err := os.ReadFile(p.Path("secret"))
		if err != nil {
			return nil, fmt.Errorf("no secret: set $SGP_SECRET or create %s", p.Path("secret"))
		}
		v = string(b)
	}
	s, err := base64.StdEncoding.DecodeString(strings.TrimSpace(v))
	if err != nil || len(s) < 16 {
		return nil, errors.New("invalid secret (expected base64, at least 16 bytes)")
	}
	return s, nil
}

// SecretBase64 returns the secret encoded for the helper.
func (p *Project) SecretBase64() (string, error) {
	s, err := p.Secret()
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(s), nil
}

// Client returns a helper client for this project.
func (p *Project) Client() (*remote.Client, error) {
	if p.Config.Remote.URL == "" {
		return nil, fmt.Errorf("remote.url not set in %s", p.ConfigPath())
	}
	secret, err := p.Secret()
	if err != nil {
		return nil, err
	}
	timeout := 10 * time.Minute
	if p.Config.Transfer.Timeout != "" {
		if d, err := time.ParseDuration(p.Config.Transfer.Timeout); err == nil {
			timeout = d
		}
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConnsPerHost = p.Config.Transfer.Workers + 4
	return &remote.Client{
		URL: p.Config.Remote.URL, KeyID: p.Config.Remote.KeyID, Secret: secret,
		Root: p.Config.Remote.Root, Version: helper.Version,
		HTTP: &http.Client{Timeout: timeout, Transport: tr},
	}, nil
}

// WriteConfig writes cfg to the config path, following a symlink.
func (p *Project) WriteConfig(cfg *Config) error {
	b, err := yaml.Marshal(cfg)
	if err != nil {
		return err
	}
	target := p.ConfigPath()
	if t, err := filepath.EvalSymlinks(target); err == nil {
		target = t
	}
	return WriteFileAtomic(target, append([]byte(configHeader), b...), 0o644)
}

const configHeader = `# SyncGoPhant configuration. See doc/configuration.md for all options:
# https://github.com/schorsch3000/SyncGoPhant/blob/main/doc/configuration.md
# This file may be a symlink to a shared config.
`

// WriteFileAtomic writes via a temp file and rename.
func WriteFileAtomic(name string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(name), "."+filepath.Base(name)+".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), perm); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), name)
}
