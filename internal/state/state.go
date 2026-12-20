// Package state stores what was synced last: per path the content hash both
// sides agreed on, plus metadata used as a fast path.
package state

import (
	"encoding/json"
	"os"
	"sync"
	"time"

	"github.com/schorsch3000/SyncGoPhant/internal/project"
)

// File is the last-synced state of one path.
type File struct {
	Type        string `json:"type,omitempty"` // "" = file, "dir"
	Hash        string `json:"hash,omitempty"`
	Size        int64  `json:"size,omitempty"`
	LocalMtime  int64  `json:"local_mtime,omitempty"` // ns, fast path for local scans
	RemoteMtime int64  `json:"remote_mtime,omitempty"`
	RemoteMode  string `json:"remote_mode,omitempty"`
	BaseStored  bool   `json:"base_stored,omitempty"` // content copy in .sgp/base
}

// IsDir reports whether the entry is a directory.
func (f *File) IsDir() bool { return f.Type == "dir" }

// State is .sgp/state.json.
type State struct {
	Version    int              `json:"version"`
	RemoteRoot string           `json:"remote_root"`
	LastSync   time.Time        `json:"last_sync"`
	Files      map[string]*File `json:"files"`

	mu   sync.Mutex
	path string
}

// Load reads the state file; a missing file yields an empty state.
func Load(path string) (*State, error) {
	s := &State{Version: 1, Files: map[string]*File{}, path: path}
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, s); err != nil {
		return nil, err
	}
	if s.Files == nil {
		s.Files = map[string]*File{}
	}
	return s, nil
}

// Get returns a copy of the entry for path, or nil.
func (s *State) Get(path string) *File {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f, ok := s.Files[path]; ok {
		c := *f
		return &c
	}
	return nil
}

// RacyWindow: a file modified this recently may change again without its
// mtime changing (timestamp granularity), so its mtime can't be trusted.
const RacyWindow = 2 * time.Second

// Racy reports whether a local mtime (ns) is too recent to be trusted.
func Racy(mtime int64) bool { return mtime > time.Now().Add(-RacyWindow).UnixNano() }

// Set stores the entry for path. A racy local mtime is dropped, so the next
// scan rehashes the file.
func (s *State) Set(path string, f *File) {
	if Racy(f.LocalMtime) {
		f.LocalMtime = 0
	}
	s.mu.Lock()
	s.Files[path] = f
	s.mu.Unlock()
}

// Delete removes path.
func (s *State) Delete(path string) {
	s.mu.Lock()
	delete(s.Files, path)
	s.mu.Unlock()
}

// Snapshot returns a copy of all entries.
func (s *State) Snapshot() map[string]*File {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]*File, len(s.Files))
	for k, v := range s.Files {
		c := *v
		out[k] = &c
	}
	return out
}

// Save writes the state atomically.
func (s *State) Save() error {
	s.mu.Lock()
	b, err := json.Marshal(s)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	return project.WriteFileAtomic(s.path, b, 0o644)
}
