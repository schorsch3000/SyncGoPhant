// Package remote talks to the PHP helper.
//
// Paths passed to and returned from Client methods are relative to the
// project's remote root (Client.Root), which itself is relative to the
// helper's jail.
package remote

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/schorsch3000/SyncGoPhant/internal/envelope"
)

// Expect values for compare-and-swap writes.
const (
	ExpectAbsent = "-" // target must not exist
	ExpectAny    = "*" // overwrite whatever is there
)

// Client is a helper client.
type Client struct {
	URL    string
	KeyID  string
	Secret []byte
	Root   string // project subtree within the helper jail, "" = whole jail
	HTTP   *http.Client
	// Multipart sends request bodies as multipart/form-data file uploads
	// (for firewalls that block application/octet-stream).
	Multipart bool
	// Version is sent with every request; the helper refuses all ops except
	// info and self_update unless it matches its own version.
	Version string
	// Check, if set, runs before every op except info and self_update and
	// can refuse it (the client-side version check).
	Check func(ctx context.Context) error
}

// StatusError is an HTTP response that did not come from the helper.
type StatusError struct {
	Status  int
	Snippet string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("unexpected response from server (HTTP %d, not from the helper; WAF or proxy?): %q", e.Status, e.Snippet)
}

// Error is an error reported by the helper.
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string { return fmt.Sprintf("helper: %s (%s)", e.Message, e.Code) }

// Info describes the server.
type Info struct {
	HelperVersion string `json:"helper_version"`
	Protocol      int    `json:"protocol"`
	// UpdateProtocols are the self_update versions the helper accepts;
	// empty for helpers before 0.4.0, which speak 1.
	UpdateProtocols []int  `json:"update_protocols"`
	PHPVersion      string `json:"php_version"`
	OS              string `json:"os"`
	Server          string `json:"server"`
	Time            int64  `json:"time"`
	Root            string `json:"root"`
	// DataDir is the helper's data dir setting (as rendered, possibly
	// relative); empty for helpers before 0.5.0.
	DataDir string `json:"data_dir"`
	Limits  struct {
		PostMaxSize       int64 `json:"post_max_size"`
		UploadMaxFilesize int64 `json:"upload_max_filesize"`
		MemoryLimit       int64 `json:"memory_limit"`
		MaxExecutionTime  int   `json:"max_execution_time"`
		MaxInputTime      int   `json:"max_input_time"`
	} `json:"limits"`
	Features struct {
		Exec         bool `json:"exec"`
		Zlib         bool `json:"zlib"`
		SetTimeLimit bool `json:"set_time_limit"`
		Lint         bool `json:"lint"`
		Symlink      bool `json:"symlink"`
	} `json:"features"`
}

// Entry is one manifest entry.
type Entry struct {
	Path  string `json:"p"`
	Type  string `json:"t"` // f, d, l (symlink), o (other), e (unreadable)
	Size  int64  `json:"s"`
	Mtime int64  `json:"m"`
	Mode  string `json:"o"`
	Hash  string `json:"h"`
	// Target is the symlink target (type l).
	Target string `json:"k,omitempty"`
	// GitHash is git's blob id, only with ManifestOptions.GitHash.
	GitHash string `json:"g,omitempty"`
}

// Result is the per-path outcome of a write operation.
type Result struct {
	Path    string `json:"path"`
	Status  string `json:"status"` // ok, conflict, missing, exists, not-empty, error
	Current string `json:"current"`
	Hash    string `json:"hash"`
	Size    int64  `json:"size"`
	Mtime   int64  `json:"mtime"`
	Mode    string `json:"mode"`
	Code    string `json:"code"`
	Error   string `json:"error"`
}

type response struct {
	header json.RawMessage
	body   io.ReadCloser
}

func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

// full maps a project path to a helper path.
func (c *Client) full(p string) string {
	if c.Root == "" {
		return p
	}
	if p == "" {
		return c.Root
	}
	return c.Root + "/" + p
}

// rel maps a helper path back to a project path. ok is false outside Root.
func (c *Client) rel(p string) (string, bool) {
	if c.Root == "" {
		return p, true
	}
	if p == c.Root {
		return "", true
	}
	if strings.HasPrefix(p, c.Root+"/") {
		return p[len(c.Root)+1:], true
	}
	return "", false
}

// call sends one request. payload may be nil. The returned body must be closed.
func (c *Client) call(ctx context.Context, op string, params any, gzipPayload bool, payload func(io.Writer) error) (*response, error) {
	salt := envelope.NewSalt()
	var body bytes.Buffer
	s, err := envelope.NewSealer(&body, c.Secret, c.KeyID, salt, envelope.InfoRequest)
	if err != nil {
		return nil, err
	}
	if c.Check != nil && op != "info" && op != "self_update" {
		if err := c.Check(ctx); err != nil {
			return nil, err
		}
	}
	hdr := map[string]any{"op": op, "time": time.Now().Unix(), "params": params, "v": c.Version}
	if gzipPayload {
		hdr["gzip"] = true
	}
	if err := s.WriteJSON(hdr); err != nil {
		return nil, err
	}
	w := s.Writer()
	if payload != nil {
		var pw io.Writer = w
		var gz *gzip.Writer
		if gzipPayload {
			gz, _ = gzip.NewWriterLevel(w, 2)
			pw = gz
		}
		if err := payload(pw); err != nil {
			return nil, err
		}
		if gz != nil {
			if err := gz.Close(); err != nil {
				return nil, err
			}
		}
	}
	if err := w.Close(); err != nil {
		return nil, err
	}

	contentType := "application/octet-stream"
	reqBody := body.Bytes()
	if c.Multipart {
		var mp bytes.Buffer
		mw := multipart.NewWriter(&mp)
		fw, err := mw.CreateFormFile("f", "data.bin")
		if err != nil {
			return nil, err
		}
		fw.Write(reqBody)
		mw.Close()
		reqBody, contentType = mp.Bytes(), mw.FormDataContentType()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL, bytes.NewReader(reqBody))
	if err != nil {
		return nil, err
	}
	req.ContentLength = int64(len(reqBody))
	req.Header.Set("Content-Type", contentType)
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			resp.Body.Close()
		}
	}()

	br := bufio.NewReaderSize(resp.Body, 64<<10)
	peek, _ := br.Peek(14)
	switch {
	case string(peek) == "SGP-NO-OPENSSL":
		return nil, errors.New("helper: PHP extension openssl is missing on the server")
	case resp.StatusCode == http.StatusNotFound:
		return nil, errors.New("helper rejected the request (404): wrong URL, wrong secret, or plain HTTP not allowed")
	case resp.StatusCode != http.StatusOK || !bytes.HasPrefix(peek, []byte(envelope.Magic)):
		snippet, _ := br.Peek(200)
		return nil, &StatusError{Status: resp.StatusCode, Snippet: strings.TrimSpace(string(snippet))}
	}

	keyID, rsalt, pre, err := envelope.ReadPreamble(br)
	if err != nil {
		return nil, err
	}
	if keyID != c.KeyID || !bytes.Equal(rsalt, salt) {
		return nil, errors.New("helper: response does not match request")
	}
	o, err := envelope.NewOpener(br, c.Secret, salt, pre, envelope.InfoResponse)
	if err != nil {
		return nil, err
	}
	var raw json.RawMessage
	if err := o.ReadJSON(&raw); err != nil {
		return nil, fmt.Errorf("helper response: %w", err)
	}
	var st struct {
		OK    bool   `json:"ok"`
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, err
	}
	if !st.OK {
		return nil, &Error{Code: st.Code, Message: st.Error}
	}
	ok = true
	return &response{header: raw, body: readCloser{o, resp.Body}}, nil
}

type readCloser struct {
	io.Reader
	io.Closer
}

// simple performs a call without payload whose response has no payload.
func (c *Client) simple(ctx context.Context, op string, params any, out any) error {
	r, err := c.call(ctx, op, params, false, nil)
	if err != nil {
		return err
	}
	defer r.body.Close()
	if _, err := io.Copy(io.Discard, r.body); err != nil {
		return err
	}
	if out != nil {
		return json.Unmarshal(r.header, out)
	}
	return nil
}

// Info returns server information.
func (c *Client) Info(ctx context.Context) (*Info, error) {
	var info Info
	if err := c.simple(ctx, "info", map[string]any{}, &info); err != nil {
		return nil, err
	}
	return &info, nil
}

// ManifestOptions select a part of the remote tree.
type ManifestOptions struct {
	Prefix   string   // project-relative; "" = whole project
	Prefixes []string // several prefixes instead of Prefix
	Exclude  []string // project-relative directories to skip entirely
	Shard    int
	Shards   int
	GitHash  bool // also report git blob ids (Entry.GitHash) for files
}

// Manifest lists remote entries. fn is called for every entry with a
// project-relative path; the project root itself is not reported.
func (c *Client) Manifest(ctx context.Context, opts ManifestOptions, fn func(Entry) error) error {
	excl := make([]string, len(opts.Exclude))
	for i, e := range opts.Exclude {
		excl[i] = c.full(e)
	}
	params := map[string]any{
		"prefix": c.full(opts.Prefix), "exclude": excl,
		"shard": opts.Shard, "shards": max(opts.Shards, 1), "gzip": true, "githash": opts.GitHash,
	}
	if len(opts.Prefixes) > 0 {
		pre := make([]string, len(opts.Prefixes))
		for i, p := range opts.Prefixes {
			pre[i] = c.full(p)
		}
		params["prefixes"] = pre
	}
	r, err := c.call(ctx, "manifest", params, false, nil)
	if err != nil {
		return err
	}
	defer r.body.Close()
	gz, err := gzip.NewReader(r.body)
	if err != nil {
		return fmt.Errorf("manifest: %w", err)
	}
	sc := bufio.NewScanner(gz)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	for sc.Scan() {
		var e Entry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			return fmt.Errorf("manifest: %w", err)
		}
		p, ok := c.rel(e.Path)
		if !ok || p == "" {
			continue
		}
		e.Path = p
		if err := fn(e); err != nil {
			return err
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("manifest: %w", err)
	}
	return nil
}

// Get downloads files. fn is called for every file that still exists, with
// its content. Files that vanished are silently missing.
func (c *Client) Get(ctx context.Context, paths []string, compress bool, fn func(path string, size int64, mode int64, r io.Reader) error) error {
	full := make([]string, len(paths))
	for i, p := range paths {
		full[i] = c.full(p)
	}
	r, err := c.call(ctx, "get", map[string]any{"paths": full, "gzip": compress}, false, nil)
	if err != nil {
		return err
	}
	defer r.body.Close()
	var src io.Reader = r.body
	if compress {
		gz, err := gzip.NewReader(r.body)
		if err != nil {
			return fmt.Errorf("get: %w", err)
		}
		src = gz
	}
	tr := tar.NewReader(src)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("get: %w", err)
		}
		p, ok := c.rel(h.Name)
		if !ok {
			return fmt.Errorf("get: unexpected path %q", h.Name)
		}
		if err := fn(p, h.Size, h.Mode, tr); err != nil {
			return err
		}
	}
}

// PutFile is one file to upload.
type PutFile struct {
	Path   string
	Data   []byte
	Expect string // hash, ExpectAbsent or ExpectAny
	Lint   bool   // check PHP syntax on the server before replacing
	Link   string // if set, create a symlink with this target instead (Data is ignored)
}

// Put uploads files in one request. Every file is checked against Expect on
// the server right before it is replaced.
func (c *Client) Put(ctx context.Context, files []PutFile, compress bool) ([]Result, error) {
	r, err := c.call(ctx, "put", map[string]any{}, compress, func(w io.Writer) error {
		tw := tar.NewWriter(w)
		now := time.Now().Truncate(time.Second)
		for _, f := range files {
			sum := sha1.Sum(f.Data)
			h := &tar.Header{
				Typeflag: tar.TypeReg, Name: c.full(f.Path), Size: int64(len(f.Data)),
				Mode: 0o644, ModTime: now, Format: tar.FormatPAX,
				PAXRecords: map[string]string{"SGP.expect": f.Expect, "SGP.sha1": hex.EncodeToString(sum[:])},
			}
			if f.Link != "" {
				h.Typeflag, h.Linkname, h.Size, h.Mode = tar.TypeSymlink, f.Link, 0, 0o777
				ls := sha1.Sum([]byte(f.Link))
				h.PAXRecords["SGP.sha1"] = "l:" + hex.EncodeToString(ls[:]) // plan.LinkHash
			}
			if f.Lint {
				h.PAXRecords["SGP.lint"] = "1"
			}
			if err := tw.WriteHeader(h); err != nil {
				return err
			}
			if f.Link != "" {
				continue
			}
			if _, err := tw.Write(f.Data); err != nil {
				return err
			}
		}
		return tw.Close()
	})
	if err != nil {
		return nil, err
	}
	defer r.body.Close()
	io.Copy(io.Discard, r.body)
	return c.results(r.header)
}

func (c *Client) results(raw json.RawMessage) ([]Result, error) {
	var out struct {
		Results []Result `json:"results"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	for i := range out.Results {
		if p, ok := c.rel(out.Results[i].Path); ok {
			out.Results[i].Path = p
		}
	}
	return out.Results, nil
}

// UploadChunk sends one chunk of a large file. On the final chunk the file is
// committed with compare-and-swap and the result is returned.
func (c *Client) UploadChunk(ctx context.Context, id, p string, offset int64, data []byte, final bool, sha1hex, expect string, lint bool) (*Result, int64, error) {
	params := map[string]any{"id": id, "path": c.full(p), "offset": offset, "final": final, "sha1": sha1hex, "expect": expect, "lint": lint}
	r, err := c.call(ctx, "upload", params, false, func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	})
	if err != nil {
		return nil, 0, err
	}
	defer r.body.Close()
	io.Copy(io.Discard, r.body)
	var out struct {
		Offset int64   `json:"offset"`
		Result *Result `json:"result"`
	}
	if err := json.Unmarshal(r.header, &out); err != nil {
		return nil, 0, err
	}
	if out.Result != nil {
		out.Result.Path = p
	}
	return out.Result, out.Offset, nil
}

// DeleteItem is one path to delete. Files need Expect; directories are only
// removed when empty.
type DeleteItem struct {
	Path   string
	Dir    bool
	Expect string
}

// Delete removes files and empty directories.
func (c *Client) Delete(ctx context.Context, items []DeleteItem) ([]Result, error) {
	list := make([]map[string]string, len(items))
	for i, it := range items {
		t := "f"
		if it.Dir {
			t = "d"
		}
		list[i] = map[string]string{"path": c.full(it.Path), "type": t, "expect": it.Expect}
	}
	var raw json.RawMessage
	if err := c.simple(ctx, "delete", map[string]any{"items": list}, &raw); err != nil {
		return nil, err
	}
	return c.results(raw)
}

// Mkdir creates directories including parents.
func (c *Client) Mkdir(ctx context.Context, paths []string) ([]Result, error) {
	full := make([]string, len(paths))
	for i, p := range paths {
		full[i] = c.full(path.Clean(p))
	}
	var raw json.RawMessage
	if err := c.simple(ctx, "mkdir", map[string]any{"paths": full}, &raw); err != nil {
		return nil, err
	}
	return c.results(raw)
}

// TrashEntry is a file version kept in the helper's trash.
type TrashEntry struct {
	ID   string `json:"id"` // trash batch, named by UTC time: YYYYMMDD-HHMMSS-xxxxxx
	Path string `json:"p"`
	Size int64  `json:"s"`
}

// TrashList lists trash entries under prefix (project-relative).
func (c *Client) TrashList(ctx context.Context, prefix string, fn func(TrashEntry) error) error {
	r, err := c.call(ctx, "trash_list", map[string]any{"prefix": c.full(prefix)}, false, nil)
	if err != nil {
		return err
	}
	defer r.body.Close()
	sc := bufio.NewScanner(r.body)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	for sc.Scan() {
		var e TrashEntry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			return fmt.Errorf("trash list: %w", err)
		}
		p, ok := c.rel(e.Path)
		if !ok || p == "" {
			continue
		}
		e.Path = p
		if err := fn(e); err != nil {
			return err
		}
	}
	return sc.Err()
}

// TrashGet returns the content of a trash entry.
func (c *Client) TrashGet(ctx context.Context, id, p string) ([]byte, error) {
	r, err := c.call(ctx, "trash_get", map[string]any{"id": id, "path": c.full(p)}, false, nil)
	if err != nil {
		return nil, err
	}
	defer r.body.Close()
	return io.ReadAll(r.body)
}

// Read streams one file starting at offset. fn gets the total file size.
func (c *Client) Read(ctx context.Context, p string, offset int64, fn func(size int64, r io.Reader) error) error {
	r, err := c.call(ctx, "read", map[string]any{"path": c.full(p), "offset": offset}, false, nil)
	if err != nil {
		return err
	}
	defer r.body.Close()
	var h struct {
		Size int64 `json:"size"`
	}
	if err := json.Unmarshal(r.header, &h); err != nil {
		return err
	}
	return fn(h.Size, r.body)
}

// Echo sends payload bytes and receives back bytes (sgp probe).
func (c *Client) Echo(ctx context.Context, payload []byte, back int64) (received int64, got int64, err error) {
	r, err := c.call(ctx, "echo", map[string]any{"back": back}, false, func(w io.Writer) error {
		_, err := w.Write(payload)
		return err
	})
	if err != nil {
		return 0, 0, err
	}
	defer r.body.Close()
	var h struct {
		Received int64 `json:"received"`
	}
	json.Unmarshal(r.header, &h)
	n, err := io.Copy(io.Discard, r.body)
	return h.Received, n, err
}

// JournalEntry is one write recorded by the helper.
type JournalEntry struct {
	Time int64  `json:"t"`
	User string `json:"u"`
	Op   string `json:"op"` // put, delete, mkdir, rmdir, helper-update
	Path string `json:"p"`
	Old  string `json:"o"`
	New  string `json:"n"`
}

// JournalLatest returns the latest journal entry for each of paths.
func (c *Client) JournalLatest(ctx context.Context, paths []string) (map[string]JournalEntry, error) {
	full := make([]string, len(paths))
	for i, p := range paths {
		full[i] = c.full(p)
	}
	out := map[string]JournalEntry{}
	err := c.journal(ctx, map[string]any{"paths": full}, func(e JournalEntry) { out[e.Path] = e })
	return out, err
}

// Journal returns entries since a unix time under prefix, newest last.
func (c *Client) Journal(ctx context.Context, since int64, prefix string, limit int) ([]JournalEntry, error) {
	var out []JournalEntry
	err := c.journal(ctx, map[string]any{"since": since, "prefix": c.full(prefix), "limit": limit},
		func(e JournalEntry) { out = append(out, e) })
	return out, err
}

func (c *Client) journal(ctx context.Context, params map[string]any, fn func(JournalEntry)) error {
	r, err := c.call(ctx, "journal", params, false, nil)
	if err != nil {
		return err
	}
	defer r.body.Close()
	sc := bufio.NewScanner(r.body)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	for sc.Scan() {
		var e JournalEntry
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			continue
		}
		if p, ok := c.rel(e.Path); ok {
			e.Path = p
			fn(e)
		}
	}
	return sc.Err()
}

// Lock is an advisory lock.
type Lock struct {
	User    string `json:"u"`
	Time    int64  `json:"t"`
	Message string `json:"m"`
}

// Locks returns all locks within Root and the helper's name for the caller.
func (c *Client) Locks(ctx context.Context) (map[string]Lock, string, error) {
	var out struct {
		Locks map[string]Lock `json:"locks"`
		User  string          `json:"user"`
	}
	if err := c.simple(ctx, "locks", map[string]any{}, &out); err != nil {
		return nil, "", err
	}
	locks := map[string]Lock{}
	for p, l := range out.Locks {
		if rp, ok := c.rel(p); ok {
			locks[rp] = l
		}
	}
	return locks, out.User, nil
}

// SetLocks locks (or unlocks) paths.
func (c *Client) SetLocks(ctx context.Context, paths []string, unlock, force bool, message string) ([]Result, error) {
	full := make([]string, len(paths))
	for i, p := range paths {
		full[i] = c.full(p)
	}
	var raw json.RawMessage
	err := c.simple(ctx, "lock", map[string]any{"paths": full, "unlock": unlock, "force": force, "message": message}, &raw)
	if err != nil {
		return nil, err
	}
	return c.results(raw)
}

// Keys describes the helper's keys.
type Keys struct {
	Builtin []string `json:"builtin"` // in the helper file
	Added   []string `json:"added"`   // added with KeyAdd (data dir)
	User    string   `json:"user"`    // key id of this client
}

// Key manages keys: action is list, add or remove.
func (c *Client) Key(ctx context.Context, action, id, secret string, replace bool) (*Keys, error) {
	var k Keys
	err := c.simple(ctx, "key", map[string]any{"action": action, "id": id, "secret": secret, "replace": replace}, &k)
	return &k, err
}

// SelfStage uploads a new helper next to the current one and returns its
// file name. Test it via WithURL(StagedURL(name)) before committing.
// selfParams builds self_update parameters in the given update protocol
// version. Every version a released sgp ever spoke stays here, so old
// helpers can still be replaced.
func (c *Client) selfParams(proto int, params map[string]any) (map[string]any, error) {
	switch proto {
	case 1:
		// Helpers before 0.4.0 ignore update_protocol, version and downgrade.
		params["update_protocol"] = 1
		params["version"] = c.Version
		return params, nil
	}
	return nil, fmt.Errorf("helper update protocol %d not implemented", proto)
}

// SelfStage uploads a new helper next to the current one (update protocol
// proto). A helper refuses to be replaced by an older version unless
// downgrade is set.
func (c *Client) SelfStage(ctx context.Context, proto int, src []byte, downgrade bool) (string, error) {
	sum := sha1.Sum(src)
	params, err := c.selfParams(proto, map[string]any{"action": "stage", "sha1": hex.EncodeToString(sum[:]), "downgrade": downgrade})
	if err != nil {
		return "", err
	}
	r, err := c.call(ctx, "self_update", params, false,
		func(w io.Writer) error { _, err := w.Write(src); return err })
	if err != nil {
		return "", err
	}
	defer r.body.Close()
	io.Copy(io.Discard, r.body)
	var out struct {
		Name string `json:"name"`
	}
	err = json.Unmarshal(r.header, &out)
	return out.Name, err
}

// SelfCommit replaces the helper with a staged one; SelfAbort removes it.
func (c *Client) SelfCommit(ctx context.Context, proto int, name string) error {
	params, err := c.selfParams(proto, map[string]any{"action": "commit", "name": name})
	if err != nil {
		return err
	}
	return c.simple(ctx, "self_update", params, nil)
}

func (c *Client) SelfAbort(ctx context.Context, proto int, name string) error {
	params, err := c.selfParams(proto, map[string]any{"action": "abort", "name": name})
	if err != nil {
		return err
	}
	return c.simple(ctx, "self_update", params, nil)
}

// StagedURL is the URL of a staged helper file.
func (c *Client) StagedURL(name string) string {
	i := strings.LastIndex(c.URL, "/")
	q := ""
	if j := strings.IndexAny(c.URL, "?#"); j >= 0 {
		q = c.URL[j:]
	}
	return c.URL[:i+1] + name + q
}

// With returns a copy of the client with another URL and/or secret.
func (c *Client) With(url string, keyID string, secret []byte) *Client {
	cp := *c
	if url != "" {
		cp.URL = url
	}
	if keyID != "" {
		cp.KeyID = keyID
	}
	if secret != nil {
		cp.Secret = secret
	}
	return &cp
}
