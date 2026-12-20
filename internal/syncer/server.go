package syncer

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"time"

	"github.com/schorsch3000/SyncGoPhant/internal/project"
	"github.com/schorsch3000/SyncGoPhant/internal/remote"
)

const (
	infoTTL    = 10 * time.Minute
	learnedTTL = 7 * 24 * time.Hour
)

// serverCache is .sgp/server.json: cached server info and limits learned at
// runtime or by `sgp probe`.
type serverCache struct {
	Info        *remote.Info `json:"info,omitempty"`
	Fetched     time.Time    `json:"fetched,omitempty"`
	UploadLimit int64        `json:"upload_limit,omitempty"` // largest request body known to work
	LearnedAt   time.Time    `json:"learned_at,omitempty"`
	RequestMode string       `json:"request_mode,omitempty"` // raw | multipart
	ProbedAt    time.Time    `json:"probed_at,omitempty"`

	path string
}

func loadServerCache(path string) *serverCache {
	c := &serverCache{path: path}
	if b, err := os.ReadFile(path); err == nil {
		json.Unmarshal(b, c)
	}
	return c
}

func (c *serverCache) save() {
	if b, err := json.MarshalIndent(c, "", "  "); err == nil {
		project.WriteFileAtomic(c.path, b, 0o644)
	}
}

// learnedLimit returns a learned upload limit, or 0.
func (c *serverCache) learnedLimit() int64 {
	if c.UploadLimit > 0 && time.Since(c.LearnedAt) < learnedTTL {
		return c.UploadLimit
	}
	return 0
}

// learn records that requests of size n failed, so the limit is below n.
func (c *serverCache) learnFailure(n int64) {
	limit := n / 2
	if cur := c.learnedLimit(); cur == 0 || limit < cur {
		c.UploadLimit, c.LearnedAt = limit, time.Now()
		c.save()
	}
}

// sizeError reports whether err looks like the request was too big for
// something between client and helper: HTTP 413, or the connection being
// dropped while sending.
func sizeError(err error) bool {
	var se *remote.StatusError
	if errors.As(err, &se) {
		return se.Status == 413
	}
	var he *remote.Error
	if errors.As(err, &he) {
		return false
	}
	var ne net.Error
	return errors.As(err, &ne) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) ||
		errors.Is(err, net.ErrClosed)
}
