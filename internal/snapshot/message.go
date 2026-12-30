package snapshot

import (
	"fmt"
	"path"
	"sort"
	"strings"
	"time"
)

// Line is one change for the commit message: added, changed or deleted.
type Line struct {
	Action string // added, changed, deleted
	Path   string // directories end in "/"
	Note   string // e.g. a remote file that is named like the placeholder
}

const (
	added   = "added"
	changed = "changed"
	deleted = "deleted"
)

type counts struct{ added, changed, deleted int }

func (c *counts) add(action string, n int) {
	switch action {
	case added:
		c.added += n
	case changed:
		c.changed += n
	case deleted:
		c.deleted += n
	}
}

func (c counts) String() string {
	var parts []string
	for _, p := range []struct {
		n     int
		label string
	}{{c.added, added}, {c.changed, changed}, {c.deleted, deleted}} {
		if p.n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", p.n, p.label))
		}
	}
	return strings.Join(parts, ", ")
}

// Message builds the commit message: a subject with a timestamp and the
// counts, and one aligned line per path. Above maxLines, the folder with the
// most lines directly in it is folded into one "summarize" line, until the
// body fits.
func Message(when time.Time, lines []Line, maxLines int) (subject string, body []string) {
	var total counts
	for _, l := range lines {
		total.add(l.Action, 1)
	}
	subject = "remote update " + when.Format("2006-01-02 15:04:05") + ": " + total.String()

	type mline struct {
		label, path, note string
		counts            counts
		parent            string // folder the line belongs to; "\x00" = none (the root summary)
	}
	ms := make([]mline, 0, len(lines))
	for _, l := range lines {
		m := mline{label: l.Action, path: l.Path, note: l.Note, parent: parentOf(l.Path)}
		m.counts.add(l.Action, 1)
		ms = append(ms, m)
	}
	sort.SliceStable(ms, func(i, j int) bool { return ms[i].path < ms[j].path })

	for maxLines > 0 && len(ms) > maxLines {
		groups := map[string][]int{}
		for i, m := range ms {
			if m.parent != "\x00" {
				groups[m.parent] = append(groups[m.parent], i)
			}
		}
		best, bestN := "", 0
		for dir, idx := range groups {
			if len(idx) > bestN || (len(idx) == bestN && len(dir) > len(best)) || (len(idx) == bestN && len(dir) == len(best) && dir < best) {
				best, bestN = dir, len(idx)
			}
		}
		if bestN < 2 {
			break
		}
		sum := mline{label: "summarize", path: best + "/", parent: parentOf(best)}
		if best == "" {
			sum.path, sum.parent = "/", "\x00"
		}
		folded := map[int]bool{}
		for _, i := range groups[best] {
			folded[i] = true
			sum.counts.added += ms[i].counts.added
			sum.counts.changed += ms[i].counts.changed
			sum.counts.deleted += ms[i].counts.deleted
		}
		sum.note = "(" + sum.counts.String() + ")"
		next := make([]mline, 0, len(ms)-bestN+1)
		for i, m := range ms {
			if !folded[i] {
				next = append(next, m)
			}
		}
		ms = append(next, sum)
		sort.SliceStable(ms, func(i, j int) bool { return ms[i].path < ms[j].path })
	}

	width := 0
	for _, m := range ms {
		width = max(width, len(m.label))
	}
	for _, m := range ms {
		s := fmt.Sprintf("%-*s %s", width, m.label, m.path)
		if m.note != "" {
			s += " " + m.note
		}
		body = append(body, s)
	}
	return subject, body
}

// parentOf returns the folder of a path ("" = root); "a/b/" belongs to "a".
func parentOf(p string) string {
	d := path.Dir(strings.TrimSuffix(p, "/"))
	if d == "." || d == "/" {
		return ""
	}
	return d
}
