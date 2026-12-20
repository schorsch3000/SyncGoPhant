package syncer

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/schorsch3000/SyncGoPhant/internal/project"
	"github.com/schorsch3000/SyncGoPhant/internal/remote"
)

// Probe checks what works between client and helper (firewall, proxy body
// limits, throughput) and stores the result in .sgp/server.json.
func (s *Syncer) Probe(ctx context.Context, w io.Writer) error {
	try := func(multipart bool) error {
		s.C.Multipart = multipart
		_, err := s.C.Info(ctx)
		return err
	}
	rawErr := try(false)
	mpErr := try(true)
	fmt.Fprintf(w, "request mode raw        %s\n", okOr(rawErr))
	fmt.Fprintf(w, "request mode multipart  %s\n", okOr(mpErr))
	switch {
	case rawErr == nil:
		s.C.Multipart = false
	case mpErr == nil:
		s.C.Multipart = true
	default:
		return fmt.Errorf("helper not reachable: %w", rawErr)
	}
	info, err := s.FreshInfo(ctx)
	if err != nil {
		return err
	}

	phpLimit := info.Limits.PostMaxSize
	if s.C.Multipart && info.Limits.UploadMaxFilesize > 0 && (phpLimit <= 0 || info.Limits.UploadMaxFilesize < phpLimit) {
		phpLimit = info.Limits.UploadMaxFilesize
	}
	if phpLimit <= 0 {
		phpLimit = 256 << 20
	}
	var maxOK, failedAt int64
	for _, size := range []int64{64 << 10, 1 << 20, 4 << 20, 16 << 20, 64 << 20, 128 << 20} {
		if size > phpLimit*9/10 {
			break
		}
		payload := make([]byte, size)
		rand.Read(payload)
		start := time.Now()
		got, _, err := s.C.Echo(ctx, payload, 0)
		if err == nil && got != size {
			err = fmt.Errorf("helper received %d of %d bytes", got, size)
		}
		if err != nil {
			fmt.Fprintf(w, "upload %-8s       failed: %v\n", project.FormatSize(size), short(err))
			failedAt = size
			break
		}
		maxOK = size
		fmt.Fprintf(w, "upload %-8s       ok (%s/s)\n", project.FormatSize(size), rate(size, time.Since(start)))
	}
	const down = 16 << 20
	start := time.Now()
	if _, n, err := s.C.Echo(ctx, nil, down); err != nil || n != down {
		fmt.Fprintf(w, "download %-8s     failed: %v\n", project.FormatSize(down), short(err))
	} else {
		fmt.Fprintf(w, "download %-8s     ok (%s/s)\n", project.FormatSize(down), rate(down, time.Since(start)))
	}

	s.server.RequestMode = "raw"
	if s.C.Multipart {
		s.server.RequestMode = "multipart"
	}
	s.server.ProbedAt = time.Now()
	s.server.UploadLimit, s.server.LearnedAt = 0, time.Time{}
	if failedAt > 0 {
		// Something below PHP's limit rejected the request (proxy, WAF).
		s.server.UploadLimit, s.server.LearnedAt = maxOK, time.Now()
	}
	s.server.save()
	limit, _ := s.uploadLimit(ctx)
	fmt.Fprintf(w, "\nusing %s requests, upload batches up to %s\n", s.server.RequestMode, project.FormatSize(limit))
	return nil
}

func okOr(err error) string {
	if err == nil {
		return "ok"
	}
	return "failed: " + short(err)
}

func short(err error) string {
	if err == nil {
		return "incomplete"
	}
	var se *remote.StatusError
	if errors.As(err, &se) {
		return fmt.Sprintf("HTTP %d (not from the helper)", se.Status)
	}
	s := err.Error()
	if len(s) > 100 {
		s = s[:100] + "..."
	}
	return s
}

func rate(n int64, d time.Duration) string {
	if d <= 0 {
		d = time.Millisecond
	}
	return project.FormatSize(int64(float64(n) / d.Seconds()))
}
