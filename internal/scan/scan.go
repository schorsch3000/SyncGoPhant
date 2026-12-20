// Package scan walks the local working copy and hashes changed files.
package scan

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/schorsch3000/SyncGoPhant/internal/ignore"
	"github.com/schorsch3000/SyncGoPhant/internal/plan"
	"github.com/schorsch3000/SyncGoPhant/internal/state"
)

// Result of a local scan.
type Result struct {
	Tree        plan.Tree
	IgnoredDirs []string // fully ignored directories (not descended)
	Errors      []error
}

// Local scans the working copy at root within scope. Files whose size and
// mtime match the state are not rehashed.
func Local(root string, m *ignore.Matcher, st *state.State, scope plan.Scope) (*Result, error) {
	res := &Result{Tree: plan.Tree{}}
	starts := []string(scope)
	if len(starts) == 0 {
		starts = []string{""}
	}
	type job struct {
		rel  string
		info fs.FileInfo
	}
	var mu sync.Mutex
	var jobs []job

	for _, start := range starts {
		if start != "" && m.Ignored(start, isDir(root, start)) {
			continue
		}
		abs := filepath.Join(root, filepath.FromSlash(start))
		if _, err := os.Lstat(abs); os.IsNotExist(err) {
			continue
		}
		err := filepath.WalkDir(abs, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				res.Errors = append(res.Errors, err)
				if d != nil && d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			r, _ := filepath.Rel(root, p)
			rel := filepath.ToSlash(r)
			if rel == "." {
				return nil
			}
			if rel == ".sgp" || strings.HasPrefix(rel, ".sgp/") {
				return fs.SkipDir
			}
			if m.Ignored(rel, d.IsDir()) {
				if d.IsDir() {
					res.IgnoredDirs = append(res.IgnoredDirs, rel)
					return fs.SkipDir
				}
				return nil
			}
			info, err := d.Info()
			if err != nil {
				res.Errors = append(res.Errors, err)
				return nil
			}
			e := plan.Entry{Mtime: info.ModTime().UnixNano(), Mode: fmt.Sprintf("%04o", info.Mode().Perm())}
			switch {
			case d.IsDir():
				e.Type = plan.Dir
			case info.Mode()&fs.ModeSymlink != 0:
				target, err := os.Readlink(p)
				if err != nil {
					res.Errors = append(res.Errors, err)
					return nil
				}
				e.Type = plan.Symlink
				e.Target = target
				e.Size = int64(len(target))
				e.Hash = plan.LinkHash(target)
			case info.Mode().IsRegular():
				e.Type = plan.File
				e.Size = info.Size()
				if b := st.Get(rel); b != nil && !b.IsDir() && b.Size == e.Size && b.LocalMtime == e.Mtime && b.Hash != "" {
					e.Hash = b.Hash
				} else {
					jobs = append(jobs, job{rel, info})
				}
			default:
				e.Type = plan.Other
			}
			res.Tree[rel] = e
			return nil
		})
		if err != nil {
			return nil, err
		}
	}

	// Hash in parallel.
	ch := make(chan job)
	var wg sync.WaitGroup
	for i := 0; i < runtime.NumCPU(); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range ch {
				h, err := HashFile(filepath.Join(root, filepath.FromSlash(j.rel)))
				mu.Lock()
				if err != nil {
					res.Errors = append(res.Errors, err)
					delete(res.Tree, j.rel)
				} else {
					e := res.Tree[j.rel]
					e.Hash = h
					res.Tree[j.rel] = e
				}
				mu.Unlock()
			}
		}()
	}
	for _, j := range jobs {
		ch <- j
	}
	close(ch)
	wg.Wait()
	sort.Strings(res.IgnoredDirs)
	return res, nil
}

func isDir(root, rel string) bool {
	st, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel)))
	return err == nil && st.IsDir()
}

// HashFile returns the hex sha1 of a file.
func HashFile(name string) (string, error) {
	f, err := os.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha1.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// HashBytes returns the hex sha1 of b.
func HashBytes(b []byte) string {
	s := sha1.Sum(b)
	return hex.EncodeToString(s[:])
}

// IsText guesses whether content is text: no NUL byte in the first 8000 bytes.
func IsText(head []byte) bool {
	if len(head) > 8000 {
		head = head[:8000]
	}
	for _, c := range head {
		if c == 0 {
			return false
		}
	}
	return true
}
