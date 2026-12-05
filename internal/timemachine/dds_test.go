package timemachine

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestParseYaSubLine(t *testing.T) {
	ev, ok := ParseYaSubLine(`cd,0,77712345,{"tab":1,"url":"/mnt/zpool/home/dk"}`)
	if !ok {
		t.Fatalf("expected valid cd event")
	}
	if ev.SenderID != 77712345 || ev.Tab != 1 || ev.URL != "/mnt/zpool/home/dk" {
		t.Fatalf("unexpected parsed event: %+v", ev)
	}

	// Path containing commas and spaces inside JSON.
	ev2, ok := ParseYaSubLine(`cd,0,42,{"tab":2,"url":"/tmp/a, b/dir"}`)
	if !ok || ev2.SenderID != 42 || ev2.URL != "/tmp/a, b/dir" {
		t.Fatalf("failed to parse path with comma/space: %+v (ok=%v)", ev2, ok)
	}

	// Non-cd or malformed lines ignored.
	if _, ok := ParseYaSubLine(`hover,0,42,{"url":"/tmp/a"}`); ok {
		t.Fatalf("expected non-cd event to be ignored")
	}
	if _, ok := ParseYaSubLine(`invalid`); ok {
		t.Fatalf("expected malformed line to be ignored")
	}
}

func TestEchoFilter(t *testing.T) {
	f := NewEchoFilter(200 * time.Millisecond)
	f.RecordEmitted("/mnt/zpool/home/.zfs/snapshot/s1/dk/")
	if !f.IsEcho("/mnt/zpool/home/.zfs/snapshot/s1/dk") {
		t.Fatalf("expected clean path match to be treated as echo")
	}
	if f.IsEcho("/mnt/zpool/home/.zfs/snapshot/s2/dk") {
		t.Fatalf("expected different path not to be echo")
	}
	time.Sleep(220 * time.Millisecond)
	if f.IsEcho("/mnt/zpool/home/.zfs/snapshot/s1/dk") {
		t.Fatalf("expected echo to expire after window")
	}
}

func TestResolveSnapshotDirFallback(t *testing.T) {
	root := t.TempDir()
	snap := "s1"
	snapRoot := filepath.Join(root, ".zfs", "snapshot", snap)
	if err := os.MkdirAll(filepath.Join(snapRoot, "a", "b"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Exact directory exists.
	got, fb := ResolveSnapshotDir(root, snap, "/a/b")
	if fb || got != filepath.Join(snapRoot, "a", "b") {
		t.Fatalf("expected exact match without fallback, got (%q, %v)", got, fb)
	}

	// Deeper directory missing -> falls back to nearest existing parent /a/b.
	got, fb = ResolveSnapshotDir(root, snap, "/a/b/c/d")
	if !fb || got != filepath.Join(snapRoot, "a", "b") {
		t.Fatalf("expected fallback to /a/b, got (%q, %v)", got, fb)
	}

	// Completely missing subtree -> falls back to snapshot root.
	got, fb = ResolveSnapshotDir(root, snap, "/nonexistent/path")
	if !fb || got != snapRoot {
		t.Fatalf("expected fallback to snapRoot, got (%q, %v)", got, fb)
	}
}
