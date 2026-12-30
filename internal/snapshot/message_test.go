package snapshot

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestMessageAligned(t *testing.T) {
	when := time.Date(2026, 12, 30, 14, 5, 0, 0, time.UTC)
	subject, body := Message(when, []Line{
		{changed, "foobar", ""},
		{added, "foo", ""},
		{deleted, "bar", ""},
		{added, "x/.gitkeep", "(FROM THE REMOTE, not a placeholder)"},
		{added, "newdir/", ""},
	}, 1000)
	if subject != "remote update 2026-12-30 14:05:00: 3 added, 1 changed, 1 deleted" {
		t.Fatalf("subject: %q", subject)
	}
	want := []string{
		"deleted bar",
		"added   foo",
		"changed foobar",
		"added   newdir/",
		"added   x/.gitkeep (FROM THE REMOTE, not a placeholder)",
	}
	if strings.Join(body, "\n") != strings.Join(want, "\n") {
		t.Fatalf("body:\n%s", strings.Join(body, "\n"))
	}
}

func TestMessageSummarizes(t *testing.T) {
	var lines []Line
	for i := 0; i < 600; i++ {
		lines = append(lines, Line{added, fmt.Sprintf("vendor/big/f%03d", i), ""})
	}
	for i := 0; i < 300; i++ {
		lines = append(lines, Line{changed, fmt.Sprintf("vendor/small/f%03d", i), ""})
	}
	for i := 0; i < 200; i++ {
		lines = append(lines, Line{deleted, fmt.Sprintf("src/f%03d", i), ""})
	}
	lines = append(lines, Line{added, "index.php", ""})
	_, body := Message(time.Now(), lines, 1000)
	if len(body) > 1000 {
		t.Fatalf("%d lines", len(body))
	}
	joined := strings.Join(body, "\n")
	if !strings.Contains(joined, "summarize vendor/big/ (600 added)") {
		t.Fatalf("largest folder not summarized:\n%s", joined[:200])
	}
	if strings.Contains(joined, "summarize vendor/small/") || !strings.Contains(joined, "changed   vendor/small/f000") {
		t.Fatal("summarized more than needed")
	}
	if !strings.HasPrefix(body[0], "added     index.php") {
		t.Fatalf("alignment: %q", body[0])
	}

	// Very small limit: folders fold up to the root.
	_, body = Message(time.Now(), lines, 2)
	if len(body) > 2 {
		t.Fatalf("limit 2: %v", body)
	}
	_, body = Message(time.Now(), lines, 1)
	if len(body) != 1 || body[0] != "summarize / (601 added, 300 changed, 200 deleted)" {
		t.Fatalf("limit 1: %v", body)
	}
}
