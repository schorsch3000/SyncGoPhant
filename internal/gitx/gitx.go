// Package gitx writes commits into a bare git repository with git's own
// plumbing (fast-import), without a working tree.
package gitx

import (
	"bufio"
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Repo is a bare repository.
type Repo struct {
	Dir string
}

func (r *Repo) git(args ...string) *exec.Cmd {
	cmd := exec.Command("git", append([]string{"-C", r.Dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	return cmd
}

func (r *Repo) output(args ...string) (string, error) {
	var stderr bytes.Buffer
	cmd := r.git(args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}

// Open opens an existing bare repository.
func Open(dir string) (*Repo, error) {
	if _, err := exec.LookPath("git"); err != nil {
		return nil, errors.New("git is not installed")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if st, err := os.Stat(abs); err != nil || !st.IsDir() {
		return nil, fmt.Errorf("%s: no git repository (create it with --init)", dir)
	}
	r := &Repo{Dir: abs}
	if out, err := r.output("rev-parse", "--is-bare-repository"); err != nil || out != "true" {
		return nil, fmt.Errorf("%s: not a bare git repository", dir)
	}
	return r, nil
}

// InitBare creates a bare repository whose HEAD points to branch.
func InitBare(dir, branch string) (*Repo, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	r := &Repo{Dir: abs}
	if _, err := r.output("init", "--bare", "-q"); err != nil {
		return nil, err
	}
	if _, err := r.output("symbolic-ref", "HEAD", "refs/heads/"+branch); err != nil {
		return nil, err
	}
	return Open(dir)
}

// Head returns the commit of branch, "" if the branch doesn't exist yet.
func (r *Repo) Head(branch string) (string, error) {
	out, err := r.git("rev-parse", "--verify", "-q", "refs/heads/"+branch+"^{commit}").Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 {
			return "", nil
		}
		return "", fmt.Errorf("git rev-parse: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// TreeEntry is a file in a commit.
type TreeEntry struct {
	Mode string // 100644, 100755, 120000
	Hash string // blob id
}

// Tree lists the files of a commit ("" = empty).
func (r *Repo) Tree(commit string) (map[string]TreeEntry, error) {
	out := map[string]TreeEntry{}
	if commit == "" {
		return out, nil
	}
	cmd := r.git("ls-tree", "-r", "-z", "--full-tree", commit)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	br := bufio.NewReaderSize(stdout, 1<<16)
	for {
		rec, err := br.ReadString(0)
		if err == io.EOF {
			break
		}
		if err != nil {
			cmd.Wait()
			return nil, err
		}
		rec = strings.TrimSuffix(rec, "\x00")
		meta, path, ok := strings.Cut(rec, "\t")
		f := strings.Fields(meta)
		if !ok || len(f) != 3 || f[1] != "blob" {
			continue // submodules etc.
		}
		out[path] = TreeEntry{Mode: f[0], Hash: f[2]}
	}
	if err := cmd.Wait(); err != nil {
		return nil, fmt.Errorf("git ls-tree: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// Push pushes branch to remote.
func (r *Repo) Push(remote, branch string) error {
	_, err := r.output("push", "-q", remote, "refs/heads/"+branch+":refs/heads/"+branch)
	return err
}

// Lock takes an exclusive, non-blocking lock on the repository. It fails if
// another process holds it.
func (r *Repo) Lock(name string) (unlock func(), err error) {
	f, err := os.OpenFile(filepath.Join(r.Dir, name), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("%s is locked by another process", r.Dir)
	}
	return func() { syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
}

// BlobHash returns git's blob id for content.
func BlobHash(content []byte) string {
	h := sha1.New()
	fmt.Fprintf(h, "blob %d\x00", len(content))
	h.Write(content)
	return hex.EncodeToString(h.Sum(nil))
}

// Importer feeds one fast-import process. It is safe for concurrent use;
// each blob is written as a unit.
type Importer struct {
	mu     sync.Mutex
	cmd    *exec.Cmd
	w      *bufio.Writer
	stdin  io.WriteCloser
	stderr bytes.Buffer
	mark   int
	err    error
}

// Import starts fast-import. Refs are only updated when Close succeeds, and
// never in a non-fast-forward way.
func (r *Repo) Import() (*Importer, error) {
	im := &Importer{cmd: r.git("fast-import", "--quiet", "--done")}
	im.cmd.Stderr = &im.stderr
	stdin, err := im.cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := im.cmd.Start(); err != nil {
		return nil, err
	}
	im.stdin, im.w = stdin, bufio.NewWriterSize(stdin, 1<<20)
	return im, nil
}

// Blob stores size bytes from rd as a blob and returns its mark and git's
// blob id. If rd yields fewer bytes, the import is broken and an error is
// returned.
func (im *Importer) Blob(size int64, rd io.Reader) (mark int, id string, err error) {
	im.mu.Lock()
	defer im.mu.Unlock()
	if im.err != nil {
		return 0, "", im.err
	}
	im.mark++
	h := sha1.New()
	fmt.Fprintf(h, "blob %d\x00", size)
	fmt.Fprintf(im.w, "blob\nmark :%d\ndata %d\n", im.mark, size)
	n, err := io.Copy(io.MultiWriter(im.w, h), io.LimitReader(rd, size))
	if err == nil && n != size {
		err = io.ErrUnexpectedEOF
	}
	if err != nil {
		im.err = fmt.Errorf("blob: %w", err)
		return 0, "", im.err
	}
	im.w.WriteString("\n")
	return im.mark, hex.EncodeToString(h.Sum(nil)), nil
}

// Change is one path of a commit: a deletion, or a file with its content
// from a mark, an existing blob id or inline data.
type Change struct {
	Path   string
	Delete bool
	Mode   string
	Mark   int
	Hash   string
	Inline []byte
}

// Commit describes a commit to write.
type Commit struct {
	Branch  string
	Parent  string // "" for the first commit
	Name    string
	Email   string
	When    time.Time
	Message string
	Changes []Change
}

// Commit writes c (after all blobs it references).
func (im *Importer) Commit(c Commit) error {
	im.mu.Lock()
	defer im.mu.Unlock()
	if im.err != nil {
		return im.err
	}
	w := im.w
	ident := fmt.Sprintf("%s <%s> %d %s", c.Name, c.Email, c.When.Unix(), c.When.Format("-0700"))
	fmt.Fprintf(w, "commit refs/heads/%s\nauthor %s\ncommitter %s\ndata %d\n%s\n", c.Branch, ident, ident, len(c.Message), c.Message)
	if c.Parent != "" {
		fmt.Fprintf(w, "from %s\n", c.Parent)
	}
	for _, ch := range c.Changes {
		p := quote(ch.Path)
		switch {
		case ch.Delete:
			fmt.Fprintf(w, "D %s\n", p)
		case ch.Mark > 0:
			fmt.Fprintf(w, "M %s :%d %s\n", ch.Mode, ch.Mark, p)
		case ch.Hash != "":
			fmt.Fprintf(w, "M %s %s %s\n", ch.Mode, ch.Hash, p)
		default:
			fmt.Fprintf(w, "M %s inline %s\ndata %d\n", ch.Mode, p, len(ch.Inline))
			w.Write(ch.Inline)
			w.WriteString("\n")
		}
	}
	w.WriteString("\n")
	return nil
}

// Close finishes the import and updates the refs. abort discards everything.
func (im *Importer) Close(abort bool) error {
	im.mu.Lock()
	defer im.mu.Unlock()
	if abort || im.err != nil {
		im.stdin.Close()
		im.cmd.Process.Kill()
		im.cmd.Wait()
		return im.err
	}
	im.w.WriteString("done\n")
	if err := im.w.Flush(); err != nil {
		im.stdin.Close()
		im.cmd.Wait()
		return fmt.Errorf("git fast-import: %w: %s", err, strings.TrimSpace(im.stderr.String()))
	}
	im.stdin.Close()
	if err := im.cmd.Wait(); err != nil {
		return fmt.Errorf("git fast-import: %w: %s", err, strings.TrimSpace(im.stderr.String()))
	}
	return nil
}

// quote C-quotes a path for fast-import if needed (octal escapes, as git
// itself does).
func quote(p string) string {
	if !strings.ContainsAny(p, "\"\\\n") && !strings.HasPrefix(p, "\"") {
		return p
	}
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(p); i++ {
		switch c := p[i]; {
		case c == '"' || c == '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		case c == '\n':
			b.WriteString(`\n`)
		case c < 0x20 || c == 0x7f:
			fmt.Fprintf(&b, `\%03o`, c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}
