package syncer

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/schorsch3000/SyncGoPhant/internal/merge"
	"github.com/schorsch3000/SyncGoPhant/internal/plan"
	"github.com/schorsch3000/SyncGoPhant/internal/project"
	"github.com/schorsch3000/SyncGoPhant/internal/remote"
	"github.com/schorsch3000/SyncGoPhant/internal/scan"
	"github.com/schorsch3000/SyncGoPhant/internal/state"
)

// Extensions that are already compressed; batches of these are sent raw.
var rawExt = map[string]bool{
	".jpg": true, ".jpeg": true, ".png": true, ".gif": true, ".webp": true, ".avif": true, ".ico": true,
	".mp4": true, ".webm": true, ".mov": true, ".mp3": true, ".ogg": true, ".m4a": true,
	".zip": true, ".gz": true, ".tgz": true, ".bz2": true, ".xz": true, ".7z": true, ".rar": true,
	".pdf": true, ".woff": true, ".woff2": true, ".jar": true, ".docx": true, ".xlsx": true, ".pptx": true,
}

// Compressible reports whether p is worth gzipping in transfers.
func (s *Syncer) Compressible(p string) bool { return s.compressible(p) }

func (s *Syncer) compressible(p string) bool {
	switch s.P.Config.Transfer.Compress {
	case "never":
		return false
	case "always":
		return true
	}
	return !rawExt[strings.ToLower(path.Ext(p))]
}

type batch struct {
	actions []plan.Action
	bytes   int64
	gzip    bool
}

// batches groups actions into batches of at most limit bytes and maxFiles
// files, separately for compressible and raw content. Actions bigger than
// limit are returned in large.
func (s *Syncer) batches(list []plan.Action, limit int64, maxFiles int) (out []*batch, large []plan.Action) {
	cur := map[bool]*batch{}
	for _, a := range list {
		n := a.Size()
		if n > limit {
			large = append(large, a)
			continue
		}
		gz := s.compressible(a.Path)
		b := cur[gz]
		if b == nil || b.bytes+n > limit || len(b.actions) >= maxFiles {
			b = &batch{gzip: gz}
			cur[gz] = b
			out = append(out, b)
		}
		b.actions = append(b.actions, a)
		b.bytes += n
	}
	return out, large
}

// progress prints transfer progress with rate and ETA to stderr.
type progress struct {
	s          *Syncer
	label      string
	totalFiles int
	totalBytes int64
	files      atomic.Int64
	bytes      atomic.Int64
	start      time.Time
	mu         sync.Mutex
	last       time.Time // last redraw
}

// fileCost is the per-file overhead (request share, tar header, hashing,
// rename) expressed in bytes, so lots of small files and a few big ones get
// a comparable ETA.
const fileCost = 16 << 10

// progressRedraw limits how often the progress line is redrawn.
const progressRedraw = 200 * time.Millisecond

func (p *progress) add(files int, bytes int64) {
	f := p.files.Add(int64(files))
	b := p.bytes.Add(bytes)
	if !p.s.Progress {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	if now.Sub(p.last) < progressRedraw && int(f) < p.totalFiles {
		return
	}
	p.last = now
	fmt.Fprintf(p.s.Err, "\r%s %d/%d files, %s/%s%s\x1b[K", p.label, f, p.totalFiles,
		project.FormatSize(b), project.FormatSize(p.totalBytes), p.rate(f, b, now))
}

// rate returns ", 1.2MB/s, 3m10s left" once the estimate is meaningful.
func (p *progress) rate(files, bytes int64, now time.Time) string {
	elapsed := now.Sub(p.start)
	frac := progressFraction(files, bytes, int64(p.totalFiles), p.totalBytes)
	if elapsed < 2*time.Second || frac <= 0 {
		return ""
	}
	out := fmt.Sprintf(", %s/s", project.FormatSize(int64(float64(bytes)/elapsed.Seconds())))
	if frac < 1 {
		out += ", " + formatETA(time.Duration(float64(elapsed)*(1-frac)/frac)) + " left"
	}
	return out
}

// progressFraction is the share of the work done, counting every file as
// fileCost bytes on top of its size.
func progressFraction(files, bytes, totalFiles, totalBytes int64) float64 {
	total := totalBytes + totalFiles*fileCost
	if total <= 0 {
		return 0
	}
	return min(float64(bytes+files*fileCost)/float64(total), 1)
}

func formatETA(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds())+1)
	case d < time.Hour:
		return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
	default:
		return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
	}
}

// progressWriter reports bytes as they are written.
type progressWriter struct {
	w io.Writer
	p *progress
}

func (pw progressWriter) Write(b []byte) (int, error) {
	n, err := pw.w.Write(b)
	pw.p.add(0, int64(n))
	return n, err
}

func (p *progress) done() {
	if p.s.Progress && p.totalFiles > 0 {
		fmt.Fprintf(p.s.Err, " in %s\n", time.Since(p.start).Round(100*time.Millisecond))
	}
}

func newProgress(s *Syncer, label string, list []plan.Action) *progress {
	p := &progress{s: s, label: label, totalFiles: len(list), start: time.Now()}
	for _, a := range list {
		p.totalBytes += a.Size()
	}
	return p
}

// runParallel runs fn for every item with the configured number of workers.
func (s *Syncer) runParallel(ctx context.Context, n int, fn func(i int) error) error {
	workers := s.P.Config.Transfer.Workers
	sem := make(chan struct{}, workers)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			errs[i] = fn(i)
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return errors.Join(errs...)
}

// ---------------------------------------------------------------------------
// Pull

func (s *Syncer) pull(ctx context.Context, list []plan.Action, rep *Report) error {
	list = s.pullLinks(list, rep)
	if len(list) == 0 {
		return nil
	}
	tmpDir := s.P.Path("tmp")
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return err
	}
	limit := int64(s.P.Config.Transfer.BatchBytes)
	bs, large := s.batches(list, limit, 1000)
	prog := newProgress(s, "pull", list)
	defer prog.done()
	cleanPartials(tmpDir)
	err := s.runParallel(ctx, len(large), func(i int) error {
		s.pullLarge(ctx, large[i], tmpDir, rep, prog)
		return nil
	})
	if err != nil {
		return err
	}
	return s.runParallel(ctx, len(bs), func(i int) error {
		b := bs[i]
		want := map[string]plan.Action{}
		paths := make([]string, len(b.actions))
		for j, a := range b.actions {
			want[a.Path] = a
			paths[j] = a.Path
		}
		err := s.C.Get(ctx, paths, b.gzip, func(p string, size, mode int64, r io.Reader) error {
			a, ok := want[p]
			if !ok {
				return fmt.Errorf("unexpected file %s in response", p)
			}
			delete(want, p)
			if err := s.receive(a, r, tmpDir, rep); err != nil {
				return err
			}
			prog.add(1, size)
			return nil
		})
		if err != nil {
			for _, a := range want {
				rep.problem("pull %s: %v", a.Path, err)
			}
			return nil
		}
		for _, a := range want {
			rep.problem("pull %s: vanished remotely", a.Path)
		}
		return nil
	})
}

// receive writes one downloaded file into place. Errors returned abort the
// batch; per-file problems are only reported.
func (s *Syncer) receive(a plan.Action, r io.Reader, tmpDir string, rep *Report) error {
	tmp, err := os.CreateTemp(tmpDir, "pull-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	h := sha1.New()
	var head bytes.Buffer
	w := io.MultiWriter(tmp, h, &limitedBuffer{&head, maxBaseSize + 1})
	if _, err := io.Copy(w, r); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	got := hex.EncodeToString(h.Sum(nil))
	if got != a.Remote.Hash {
		rep.problem("pull %s: changed remotely during transfer, run again", a.Path)
		return nil
	}
	var base []byte
	if head.Len() <= maxBaseSize {
		base = head.Bytes()
	}
	s.finishPull(a, tmp.Name(), got, base, rep)
	return nil
}

// finishPull moves a verified download into place and records the state.
// base is the content for the base copy, nil if too large.
func (s *Syncer) finishPull(a plan.Action, tmpName, got string, base []byte, rep *Report) {
	if err := s.checkLocalParents(a.Path); err != nil {
		rep.problem("pull %s: %v", a.Path, err)
		return
	}
	if !s.localUnchanged(a.Path, a.Local) {
		rep.problem("pull %s: changed locally meanwhile, not overwritten", a.Path)
		return
	}
	if a.Backup {
		if err := s.backupLocal(a.Path); err != nil {
			rep.problem("pull %s: cannot keep local version: %v", a.Path, err)
			return
		}
	}
	dst := s.P.Abs(a.Path)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		rep.problem("pull %s: %v", a.Path, err)
		return
	}
	mode := os.FileMode(0o644)
	if st, err := os.Lstat(dst); err == nil && st.Mode().IsRegular() {
		mode = st.Mode().Perm()
	}
	os.Chmod(tmpName, mode)
	if err := os.Rename(tmpName, dst); err != nil {
		rep.problem("pull %s: %v", a.Path, err)
		return
	}
	st, err := os.Stat(dst)
	if err != nil {
		rep.problem("pull %s: %v", a.Path, err)
		return
	}
	stored := false
	if base != nil {
		stored = s.storeBase(a.Path, base)
	} else {
		s.removeBase(a.Path)
	}
	s.State.Set(a.Path, &state.File{
		Hash: got, Size: st.Size(), LocalMtime: st.ModTime().UnixNano(),
		RemoteMtime: a.Remote.Mtime, RemoteMode: a.Remote.Mode, BaseStored: stored,
	})
	rep.ok(plan.Pull, a.Path)
}

// limitedBuffer keeps at most max bytes and then stops growing (but keeps
// counting via Len exceeding max to signal overflow).
type limitedBuffer struct {
	b   *bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if room := l.max - l.b.Len(); room > 0 {
		l.b.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

// ---------------------------------------------------------------------------
// Push

const minUpload = 128 << 10

// uploadLimit returns the max request body size for uploads, derived from
// the server's PHP limits and the configured upper bound.
func (s *Syncer) uploadLimit(ctx context.Context) (int64, error) {
	info, err := s.Info(ctx)
	if err != nil {
		return 0, err
	}
	limit := int64(s.P.Config.Transfer.BatchBytes)
	if pm := info.Limits.PostMaxSize; pm > 0 {
		limit = min(limit, pm*8/10-64<<10)
	}
	if um := info.Limits.UploadMaxFilesize; s.C.Multipart && um > 0 {
		limit = min(limit, um*8/10-64<<10)
	}
	if l := s.server.learnedLimit(); l > 0 {
		limit = min(limit, l*9/10)
	}
	return max(limit, minUpload), nil
}

func (s *Syncer) push(ctx context.Context, list []plan.Action, rep *Report) error {
	list = s.pushLinks(ctx, list, rep)
	if len(list) == 0 {
		return nil
	}
	limit, err := s.uploadLimit(ctx)
	if err != nil {
		return err
	}
	bs, large := s.batches(list, limit, 1000)
	prog := newProgress(s, "push", list)
	defer prog.done()
	err = s.runParallel(ctx, len(bs), func(i int) error {
		s.pushBatch(ctx, bs[i], rep, prog)
		return nil
	})
	if err != nil {
		return err
	}
	for _, a := range large {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		s.pushLarge(ctx, a, limit, rep, prog)
	}
	return nil
}

func expectFor(a plan.Action) string {
	if a.Remote != nil {
		return a.Remote.Hash
	}
	return remote.ExpectAbsent
}

type pending struct {
	action plan.Action
	data   []byte // nil for chunked uploads
	size   int64
	hash   string
	mtime  int64 // local mtime before reading, 0 if it changed while reading
}

func (s *Syncer) readForPush(a plan.Action) (*pending, error) {
	abs := s.P.Abs(a.Path)
	st1, err := os.Stat(abs)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return nil, err
	}
	st2, err := os.Stat(abs)
	if err != nil {
		return nil, err
	}
	p := &pending{action: a, data: data, size: int64(len(data)), mtime: st1.ModTime().UnixNano()}
	if !st1.ModTime().Equal(st2.ModTime()) || st1.Size() != st2.Size() {
		p.mtime = 0
	}
	sum := sha1.Sum(data)
	p.hash = hex.EncodeToString(sum[:])
	return p, nil
}

func (s *Syncer) pushBatch(ctx context.Context, b *batch, rep *Report, prog *progress) {
	var items []*pending
	var files []remote.PutFile
	for _, a := range b.actions {
		p, err := s.readForPush(a)
		if err != nil {
			rep.problem("push %s: %v", a.Path, err)
			continue
		}
		if !s.opts.ForceMarkers && merge.HasMarkers(p.data) {
			rep.problem("push %s: contains conflict markers; resolve them first (or --force-markers)", a.Path)
			continue
		}
		lint := s.lintMode(ctx, rep)
		if lint == "local" && s.needsLint(a.Path) {
			if msg := lintLocal(p.data); msg != "" {
				rep.problem("push %s: %s (not uploaded)", a.Path, msg)
				continue
			}
		}
		items = append(items, p)
		files = append(files, remote.PutFile{Path: a.Path, Data: p.data, Expect: expectFor(a), Lint: lint == "remote" && s.needsLint(a.Path)})
	}
	if len(files) == 0 {
		return
	}
	s.putItems(ctx, items, files, b.gzip, rep, prog)
}

// putItems uploads one batch. If the request is rejected as too large, the
// batch is split and retried, and the learned limit is remembered.
func (s *Syncer) putItems(ctx context.Context, items []*pending, files []remote.PutFile, gz bool, rep *Report, prog *progress) {
	res, err := s.C.Put(ctx, files, gz)
	if err != nil && ctx.Err() == nil && sizeError(err) {
		var total int64
		for _, f := range files {
			total += int64(len(f.Data))
		}
		if total > minUpload {
			s.server.learnFailure(total)
			if len(files) > 1 {
				h := len(files) / 2
				s.putItems(ctx, items[:h], files[:h], gz, rep, prog)
				s.putItems(ctx, items[h:], files[h:], gz, rep, prog)
				return
			}
			// A single file too large for one request: upload in chunks.
			p := items[0]
			s.pushLarge(ctx, p.action, max(total/2, minUpload), rep, prog)
			return
		}
	}
	if err != nil {
		for _, p := range items {
			rep.problem("push %s: %v", p.action.Path, err)
		}
		return
	}
	byPath := map[string]remote.Result{}
	for _, r := range res {
		byPath[r.Path] = r
	}
	for _, p := range items {
		r, ok := byPath[p.action.Path]
		if !ok {
			rep.problem("push %s: no result from server", p.action.Path)
			continue
		}
		s.pushResult(p, r, rep)
		prog.add(1, int64(len(p.data)))
	}
}

func (s *Syncer) pushResult(p *pending, r remote.Result, rep *Report) {
	switch r.Status {
	case "ok":
		s.State.Set(p.action.Path, &state.File{
			Hash: p.hash, Size: p.size, LocalMtime: p.mtime,
			RemoteMtime: r.Mtime, RemoteMode: r.Mode,
			BaseStored: p.data != nil && s.storeBase(p.action.Path, p.data),
		})
		if p.data == nil {
			s.removeBase(p.action.Path)
		}
		rep.ok(plan.Push, p.action.Path)
	case "conflict":
		rep.problem("push %s: changed remotely since the scan, not overwritten (run status again)", p.action.Path)
	case "lint":
		rep.problem("push %s: %s (not uploaded)", p.action.Path, r.Error)
	default:
		rep.problem("push %s: %s %s", p.action.Path, r.Code, r.Error)
	}
}

// pushLarge uploads a file in chunks of limit bytes.
func (s *Syncer) pushLarge(ctx context.Context, a plan.Action, limit int64, rep *Report, prog *progress) {
	abs := s.P.Abs(a.Path)
	f, err := os.Open(abs)
	if err != nil {
		rep.problem("push %s: %v", a.Path, err)
		return
	}
	defer f.Close()
	st1, err := f.Stat()
	if err != nil {
		rep.problem("push %s: %v", a.Path, err)
		return
	}
	idb := make([]byte, 16)
	rand.Read(idb)
	id := hex.EncodeToString(idb)
	h := sha1.New()
	buf := make([]byte, limit)
	var offset int64
	for {
		n, rerr := io.ReadFull(f, buf)
		if rerr != nil && rerr != io.ErrUnexpectedEOF && rerr != io.EOF {
			rep.problem("push %s: %v", a.Path, rerr)
			return
		}
		h.Write(buf[:n])
		// A short read means end of file. If the size is an exact multiple of
		// the chunk size, the final chunk is empty.
		final := rerr != nil
		sum := ""
		if final {
			sum = hex.EncodeToString(h.Sum(nil))
		}
		lint := final && s.needsLint(a.Path) && s.lintMode(ctx, rep) == "remote"
		res, got, err := s.C.UploadChunk(ctx, id, a.Path, offset, buf[:n], final, sum, expectFor(a), lint)
		if err != nil {
			if ctx.Err() == nil && sizeError(err) && limit > minUpload {
				s.server.learnFailure(int64(n))
				f.Close()
				s.pushLarge(ctx, a, max(limit/2, minUpload), rep, prog)
				return
			}
			rep.problem("push %s: %v", a.Path, err)
			return
		}
		offset += int64(n)
		prog.add(0, int64(n))
		if !final {
			if got != offset {
				rep.problem("push %s: server has %d bytes, expected %d", a.Path, got, offset)
				return
			}
			continue
		}
		st2, _ := os.Stat(abs)
		mtime := st1.ModTime().UnixNano()
		if st2 == nil || !st2.ModTime().Equal(st1.ModTime()) {
			mtime = 0
		}
		prog.add(1, 0)
		if res == nil {
			rep.problem("push %s: no result from server", a.Path)
			return
		}
		s.pushResult(&pending{action: a, size: offset, hash: sum, mtime: mtime}, *res, rep)
		return
	}
}

// pullLarge downloads one big file into a partial file that survives
// interruptions; the next attempt (also in a later run) resumes from its end.
func (s *Syncer) pullLarge(ctx context.Context, a plan.Action, tmpDir string, rep *Report, prog *progress) {
	id := sha1.Sum([]byte(a.Path + "\x00" + a.Remote.Hash))
	part := filepath.Join(tmpDir, "partial-"+hex.EncodeToString(id[:10]))
	for attempt := 0; ; attempt++ {
		f, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			rep.problem("pull %s: %v", a.Path, err)
			return
		}
		st, _ := f.Stat()
		offset := st.Size()
		var wrote int64
		if offset < a.Remote.Size {
			err = s.C.Read(ctx, a.Path, offset, func(size int64, r io.Reader) error {
				if size != a.Remote.Size {
					return errChanged
				}
				n, err := io.Copy(progressWriter{f, prog}, r)
				wrote = n
				return err
			})
		}
		f.Close()
		if errors.Is(err, errChanged) {
			os.Remove(part)
			rep.problem("pull %s: changed remotely during transfer, run again", a.Path)
			return
		}
		if err != nil {
			if ctx.Err() == nil && wrote > 0 && attempt < 5 {
				continue // resume
			}
			rep.problem("pull %s: %v (partial download kept, run again to resume)", a.Path, err)
			return
		}
		break
	}
	got, err := scan.HashFile(part)
	if err != nil || got != a.Remote.Hash {
		os.Remove(part)
		rep.problem("pull %s: changed remotely during transfer, run again", a.Path)
		return
	}
	var base []byte
	if a.Remote.Size <= maxBaseSize {
		base, _ = os.ReadFile(part)
	}
	s.finishPull(a, part, got, base, rep)
	os.Remove(part)
	prog.add(1, 0)
}

var errChanged = errors.New("changed")

// cleanPartials removes partial downloads older than a week.
func cleanPartials(dir string) {
	m, _ := filepath.Glob(filepath.Join(dir, "partial-*"))
	for _, p := range m {
		if st, err := os.Stat(p); err == nil && time.Since(st.ModTime()) > 7*24*time.Hour {
			os.Remove(p)
		}
	}
}
