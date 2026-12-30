package cli

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/schorsch3000/SyncGoPhant/internal/ftpx"
	"github.com/schorsch3000/SyncGoPhant/internal/helper"
	"github.com/schorsch3000/SyncGoPhant/internal/ignore"
	"github.com/schorsch3000/SyncGoPhant/internal/plan"
	"github.com/schorsch3000/SyncGoPhant/internal/project"
	"github.com/schorsch3000/SyncGoPhant/internal/syncer"
)

type initOpts struct {
	url, root, keyID, secretFile, helperRoot string
	allowHTTP, force                         bool
}

func (o *initOpts) flags(cmd *cobra.Command) {
	f := cmd.Flags()
	f.StringVar(&o.url, "url", "", "URL of the helper, e.g. https://example.com/sgp.php")
	f.StringVar(&o.root, "root", "", "remote subtree of this working copy, relative to the helper's jail")
	f.StringVar(&o.keyID, "key-id", defaultKeyID(), "key id; also your name in the server journal and locks")
	f.StringVar(&o.secretFile, "secret-file", "", "use an existing secret (base64) instead of generating one; $SGP_SECRET works too")
	f.StringVar(&o.helperRoot, "helper-root", "", "absolute jail path on the server (default: the helper's directory)")
	f.BoolVar(&o.allowHTTP, "allow-http", false, "let the helper accept plain HTTP (testing only)")
}

// initProject creates .sgp in dir. It returns the project.
func initProject(dir string, o *initOpts) (*project.Project, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	sgpDir := filepath.Join(dir, project.DirName)
	if _, err := os.Stat(filepath.Join(sgpDir, "config.yaml")); err == nil && !o.force {
		return nil, fmt.Errorf("%s already initialized (use --force to overwrite the config)", dir)
	}
	if err := os.MkdirAll(sgpDir, 0o755); err != nil {
		return nil, err
	}

	var secret string
	switch {
	case o.secretFile != "":
		b, err := os.ReadFile(o.secretFile)
		if err != nil {
			return nil, err
		}
		secret = strings.TrimSpace(string(b))
	case os.Getenv("SGP_SECRET") != "":
		secret = strings.TrimSpace(os.Getenv("SGP_SECRET"))
	default:
		if b, err := os.ReadFile(filepath.Join(sgpDir, "secret")); err == nil {
			secret = strings.TrimSpace(string(b))
		} else {
			raw := make([]byte, 32)
			rand.Read(raw)
			secret = base64.StdEncoding.EncodeToString(raw)
		}
	}
	if b, err := base64.StdEncoding.DecodeString(secret); err != nil || len(b) < 16 {
		return nil, fmt.Errorf("invalid secret (expected base64, at least 16 bytes)")
	}
	if err := project.WriteFileAtomic(filepath.Join(sgpDir, "secret"), []byte(secret+"\n"), 0o600); err != nil {
		return nil, err
	}

	cfg := &project.Config{}
	cfg.Remote.URL = o.url
	cfg.Remote.Root = strings.Trim(o.root, "/")
	cfg.Remote.KeyID = o.keyID
	cfg.Helper.Root = o.helperRoot
	suffix := make([]byte, 4)
	rand.Read(suffix)
	cfg.Helper.DataDir = ".sgp-data-" + hex.EncodeToString(suffix)
	cfg.Helper.AllowHTTP = o.allowHTTP
	p := &project.Project{Root: dir, Dir: sgpDir}
	if err := p.WriteConfig(cfg); err != nil {
		return nil, err
	}
	ign := filepath.Join(dir, ignore.FileName)
	if _, err := os.Stat(ign); os.IsNotExist(err) {
		os.WriteFile(ign, []byte(ignore.DefaultFile), 0o644)
	}
	return project.Load(dir)
}

func renderHelper(p *project.Project) (string, error) {
	sec, err := p.SecretBase64()
	if err != nil {
		return "", err
	}
	return syncer.RenderHelper(p, sec)
}

func newInitCmd() *cobra.Command {
	o := &initOpts{}
	cmd := &cobra.Command{
		Use:   "init [dir]",
		Short: "Create a working copy: config, secret and a rendered helper",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, err := cwd()
			if err != nil {
				return err
			}
			if len(args) == 1 {
				dir = args[0]
			}
			p, err := initProject(dir, o)
			if err != nil {
				return err
			}
			src, err := renderHelper(p)
			if err != nil {
				return err
			}
			out := p.Path("sgp.php")
			if err := project.WriteFileAtomic(out, []byte(src), 0o600); err != nil {
				return err
			}
			fmt.Printf("Initialized working copy in %s\n\n", p.Root)
			fmt.Printf("Next steps:\n")
			fmt.Printf("  1. Upload %s to the webspace", out)
			if o.url != "" {
				fmt.Printf(" so that it answers at %s", o.url)
			}
			fmt.Printf(".\n     Its directory is the jail (unless --helper-root was given); --root %q is relative to that.\n", p.Config.Remote.Root)
			fmt.Printf("     The file contains the secret: don't commit or share it.\n")
			if o.url == "" {
				fmt.Printf("  2. Set remote.url in %s\n", p.ConfigPath())
			}
			fmt.Printf("  %d. sgp info      check the connection\n", map[bool]int{true: 2, false: 3}[o.url != ""])
			fmt.Printf("  %d. sgp status    see what differs; sgp pull to fetch\n", map[bool]int{true: 3, false: 4}[o.url != ""])
			return nil
		},
	}
	o.flags(cmd)
	cmd.Flags().BoolVar(&o.force, "force", false, "overwrite an existing config")
	return cmd
}

func newCloneCmd() *cobra.Command {
	o := &initOpts{}
	var yes bool
	cmd := &cobra.Command{
		Use:   "clone <url> [dir]",
		Short: "Create a working copy for an already deployed helper and pull everything",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			o.url = args[0]
			dir, err := cwd()
			if err != nil {
				return err
			}
			if len(args) == 2 {
				dir = args[1]
			}
			if o.secretFile == "" && os.Getenv("SGP_SECRET") == "" {
				return fmt.Errorf("clone needs the helper's secret: --secret-file or $SGP_SECRET")
			}
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err
			}
			p, err := initProject(dir, o)
			if err != nil {
				return err
			}
			s, err := syncer.Open(p)
			if err != nil {
				return err
			}
			// Take the helper's data dir, so a helper update from this copy
			// keeps keys, journal and locks.
			if info, err := s.FreshInfo(cmd.Context()); err == nil && info.DataDir != "" {
				p.Config.Helper.DataDir = info.DataDir
				if err := p.WriteConfig(p.Config); err != nil {
					return err
				}
			}
			s.TTY = isTerminal(os.Stdin)
			s.Progress = isTerminal(os.Stderr)
			s.Verbose = g.verbose
			s.Quiet = g.quiet
			return runSync(cmd, s, nil, plan.Down, syncer.Options{Yes: yes})
		},
	}
	o.flags(cmd)
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "confirm all deletes")
	return cmd
}

func newInfoCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "info",
		Short: "Show the server's PHP version, limits and features",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := openSyncer()
			if err != nil {
				return err
			}
			i, err := s.FreshInfo(cmd.Context())
			if err != nil {
				return err
			}
			fmt.Printf("helper     %s (protocol %d, local %s)\n", i.HelperVersion, i.Protocol, helper.Version)
			fmt.Printf("php        %s on %s, %s\n", i.PHPVersion, i.OS, i.Server)
			fmt.Printf("jail       %s\n", i.Root)
			if i.DataDir != "" {
				fmt.Printf("data dir   %s\n", i.DataDir)
			}
			fmt.Printf("root       %s\n", orDash(s.P.Config.Remote.Root))
			fmt.Printf("limits     post_max_size %s, upload_max_filesize %s, memory_limit %s, max_execution_time %ds\n",
				limit(i.Limits.PostMaxSize), limit(i.Limits.UploadMaxFilesize),
				limit(i.Limits.MemoryLimit), i.Limits.MaxExecutionTime)
			fmt.Printf("features   lint %v, zlib %v, exec %v, set_time_limit %v, symlink %v\n", i.Features.Lint, i.Features.Zlib, i.Features.Exec, i.Features.SetTimeLimit, i.Features.Symlink)
			if i.HelperVersion != helper.Version {
				return &syncer.VersionError{Helper: i.HelperVersion, Sgp: helper.Version}
			}
			return nil
		},
	}
}

// limit formats a PHP ini size where 0 or -1 mean unlimited.
func limit(n int64) string {
	if n <= 0 {
		return "unlimited"
	}
	return project.FormatSize(n)
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func newHelperCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "helper", Short: "Manage the PHP helper"}
	var out string
	render := &cobra.Command{
		Use:   "render",
		Short: "Write the helper with this working copy's config and secret",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := loadProject()
			if err != nil {
				return err
			}
			src, err := renderHelper(p)
			if err != nil {
				return err
			}
			if out == "-" {
				fmt.Print(src)
				return nil
			}
			if out == "" {
				out = p.Path("sgp.php")
			}
			if err := project.WriteFileAtomic(out, []byte(src), 0o600); err != nil {
				return err
			}
			fmt.Printf("wrote %s (contains the secret)\n", out)
			return nil
		},
	}
	render.Flags().StringVarP(&out, "output", "o", "", "output file, - for stdout (default .sgp/sgp.php)")
	var downgrade bool
	update := &cobra.Command{
		Use:   "update",
		Short: "Replace the server's helper with this sgp's version (staged, self-tested, old one kept as .bak)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := openSyncer()
			if err != nil {
				return err
			}
			if err := s.UpdateHelper(cmd.Context(), downgrade); err != nil {
				return err
			}
			fmt.Printf("helper updated to %s\n", helper.Version)
			return nil
		},
	}
	update.Flags().BoolVar(&downgrade, "downgrade", false, "replace a newer helper with this older version")
	rotate := &cobra.Command{
		Use:   "rotate-key",
		Short: "Replace your secret on the server and locally",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := openSyncer()
			if err != nil {
				return err
			}
			if err := s.RotateKey(cmd.Context()); err != nil {
				return err
			}
			fmt.Println("key rotated; .sgp/secret and .sgp/sgp.php contain the new secret")
			return nil
		},
	}
	install := &cobra.Command{
		Use:   "install",
		Short: "Upload the helper via FTP (first install or repair); needs the ftp section in the config",
		Long: `Upload the rendered helper via FTP and check that it answers.

This is for the first install and for repairs when the helper is missing or
broken. For upgrades of a working helper, use sgp helper update.

The password comes from $SGP_FTP_PASSWORD or is asked for.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := loadProject()
			if err != nil {
				return err
			}
			if p.Config.FTP == nil || p.Config.FTP.Host == "" {
				return fmt.Errorf("no ftp section in %s; upload %s by hand instead", p.ConfigPath(), p.Path("sgp.php"))
			}
			src, err := renderHelper(p)
			if err != nil {
				return err
			}
			pw, err := ftpPassword(p.Config.FTP.User, p.Config.FTP.Host)
			if err != nil {
				return err
			}
			name := helperFileName(p.Config.Remote.URL)
			if err := ftpx.Upload(cmd.Context(), *p.Config.FTP, pw, name, []byte(src)); err != nil {
				return err
			}
			fmt.Printf("uploaded %s via FTP\n", name)
			s, err := syncer.Open(p)
			if err != nil {
				return err
			}
			info, err := s.FreshInfo(cmd.Context())
			if err != nil {
				return fmt.Errorf("uploaded, but the helper does not answer at %s: %w", p.Config.Remote.URL, err)
			}
			fmt.Printf("helper %s answers (PHP %s)\n", info.HelperVersion, info.PHPVersion)
			return nil
		},
	}
	cmd.AddCommand(render, update, rotate, install)
	return cmd
}

// helperFileName is the file name part of the helper URL.
func helperFileName(u string) string {
	if pu, err := url.Parse(u); err == nil && pu.Path != "" && !strings.HasSuffix(pu.Path, "/") {
		return path.Base(pu.Path)
	}
	return "sgp.php"
}

func ftpPassword(user, host string) (string, error) {
	if pw := os.Getenv("SGP_FTP_PASSWORD"); pw != "" {
		return pw, nil
	}
	if !isTerminal(os.Stdin) {
		return "", fmt.Errorf("set $SGP_FTP_PASSWORD")
	}
	fmt.Fprintf(os.Stderr, "FTP password for %s@%s: ", user, host)
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	return string(b), err
}

func defaultKeyID() string {
	if u := os.Getenv("USER"); u != "" {
		return u
	}
	return "k1"
}
