package core

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/DoshideDK/lazyzfs/internal/backend"
)

func TestDiffDirectory_FastAndFallback(t *testing.T) {
	dir := t.TempDir()
	mb, err := backend.SeedDemo(dir)
	if err != nil {
		t.Fatalf("SeedDemo: %v", err)
	}

	ctx := context.Background()
	rootTC := TargetContext{
		Dataset:    mb.Dataset,
		Mountpoint: mb.RootDir,
		RelPath:    "",
		LivePath:   mb.RootDir,
		IsDir:      true,
	}

	// Fast path: init -> live
	fastEntries, usedFallback, err := DiffDirectory(ctx, mb, rootTC, "20261205_100000_init", "")
	if err != nil {
		t.Fatalf("DiffDirectory fast path: %v", err)
	}
	if usedFallback {
		t.Fatalf("expected usedFallback=false on fast path")
	}

	expected := []backend.DiffEntry{
		{Kind: backend.DiffModified, RelPath: "/README.md"},
		{Kind: backend.DiffRemoved, RelPath: "/config/legacy.conf"},
		{Kind: backend.DiffAdded, RelPath: "/notes.md"},
		{Kind: backend.DiffModified, RelPath: "/src/main.go"},
	}
	if !reflect.DeepEqual(fastEntries, expected) {
		t.Fatalf("fast path entries mismatch:\ngot:  %#v\nwant: %#v", fastEntries, expected)
	}

	// Subtree filtering on fast path: /src
	srcTC := TargetContext{
		Dataset:    mb.Dataset,
		Mountpoint: mb.RootDir,
		RelPath:    "/src",
		LivePath:   filepath.Join(mb.RootDir, "src"),
		IsDir:      true,
	}
	srcFast, usedFallback, err := DiffDirectory(ctx, mb, srcTC, "20261205_100000_init", "")
	if err != nil {
		t.Fatalf("DiffDirectory subtree fast path: %v", err)
	}
	if usedFallback {
		t.Fatalf("expected usedFallback=false on subtree fast path")
	}
	wantSrc := []backend.DiffEntry{
		{Kind: backend.DiffModified, RelPath: "/src/main.go"},
	}
	if !reflect.DeepEqual(srcFast, wantSrc) {
		t.Fatalf("subtree fast entries mismatch:\ngot:  %#v\nwant: %#v", srcFast, wantSrc)
	}

	// Fallback path: DisableDiff = true should match fast path exactly.
	mb.DisableDiff = true

	fallbackEntries, usedFallback, err := DiffDirectory(ctx, mb, rootTC, "20261205_100000_init", "")
	if err != nil {
		t.Fatalf("DiffDirectory fallback path: %v", err)
	}
	if !usedFallback {
		t.Fatalf("expected usedFallback=true when DisableDiff=true")
	}
	if !reflect.DeepEqual(fallbackEntries, fastEntries) {
		t.Fatalf("fallback entries mismatch fast path:\ngot:  %#v\nwant: %#v", fallbackEntries, fastEntries)
	}

	// Subtree fallback path: /src
	srcFallback, usedFallback, err := DiffDirectory(ctx, mb, srcTC, "20261205_100000_init", "")
	if err != nil {
		t.Fatalf("DiffDirectory subtree fallback: %v", err)
	}
	if !usedFallback {
		t.Fatalf("expected usedFallback=true on subtree fallback")
	}
	if !reflect.DeepEqual(srcFallback, srcFast) {
		t.Fatalf("subtree fallback mismatch:\ngot:  %#v\nwant: %#v", srcFallback, srcFast)
	}

	// Snapshot-to-snapshot fallback: init -> cleanup
	snapToSnap, usedFallback, err := DiffDirectory(ctx, mb, rootTC, "20261205_100000_init", "20261205_180000_cleanup")
	if err != nil {
		t.Fatalf("DiffDirectory snap-to-snap fallback: %v", err)
	}
	if !usedFallback {
		t.Fatalf("expected usedFallback=true")
	}
	wantSnapToSnap := []backend.DiffEntry{
		{Kind: backend.DiffModified, RelPath: "/README.md"},
		{Kind: backend.DiffRemoved, RelPath: "/config/legacy.conf"},
		{Kind: backend.DiffModified, RelPath: "/src/main.go"},
	}
	if !reflect.DeepEqual(snapToSnap, wantSnapToSnap) {
		t.Fatalf("snap-to-snap entries mismatch:\ngot:  %#v\nwant: %#v", snapToSnap, wantSnapToSnap)
	}
}

func TestRenderFileDiff(t *testing.T) {
	dir := t.TempDir()
	mb, err := backend.SeedDemo(dir)
	if err != nil {
		t.Fatalf("SeedDemo: %v", err)
	}

	ctx := context.Background()
	snapInit := filepath.Join(mb.RootDir, ".zfs", "snapshot", "20261205_100000_init")
	snapCleanup := filepath.Join(mb.RootDir, ".zfs", "snapshot", "20261205_180000_cleanup")

	t.Run("unified diff with added and deleted lines", func(t *testing.T) {
		snapFile := filepath.Join(snapInit, "src", "main.go")
		liveFile := filepath.Join(mb.RootDir, "src", "main.go")

		res, err := RenderFileDiff(ctx, snapFile, liveFile, DiffModeUnified, "builtin")
		if err != nil {
			t.Fatalf("RenderFileDiff: %v", err)
		}
		if res.Identical {
			t.Fatalf("expected Identical=false")
		}
		if res.IsBinary {
			t.Fatalf("expected IsBinary=false")
		}
		if res.Renderer != "builtin" {
			t.Fatalf("expected renderer builtin, got %q", res.Renderer)
		}
		// v1 had 1 println line; v3 live replaces it with 3 println lines -> +3, -1
		if res.LinesAdded != 3 || res.LinesDel != 1 {
			t.Fatalf("unexpected line counts: +%d -%d (want +3 -1)\ncontent:\n%s", res.LinesAdded, res.LinesDel, res.Content)
		}
		if !strings.Contains(res.Content, ansiGreen+"+") || !strings.Contains(res.Content, ansiRed+"-") {
			t.Fatalf("expected ANSI green/red escapes in output:\n%s", res.Content)
		}
	})

	t.Run("identical files", func(t *testing.T) {
		snapFile := filepath.Join(snapCleanup, "README.md")
		liveFile := filepath.Join(mb.RootDir, "README.md")

		res, err := RenderFileDiff(ctx, snapFile, liveFile, DiffModeUnified, "builtin")
		if err != nil {
			t.Fatalf("RenderFileDiff identical: %v", err)
		}
		if !res.Identical {
			t.Fatalf("expected Identical=true")
		}
		if res.LinesAdded != 0 || res.LinesDel != 0 {
			t.Fatalf("expected 0 lines changed, got +%d -%d", res.LinesAdded, res.LinesDel)
		}
	})

	t.Run("deleted file (live missing)", func(t *testing.T) {
		snapFile := filepath.Join(snapInit, "config", "legacy.conf")
		liveFile := filepath.Join(mb.RootDir, "config", "legacy.conf")

		res, err := RenderFileDiff(ctx, snapFile, liveFile, DiffModeUnified, "builtin")
		if err != nil {
			t.Fatalf("RenderFileDiff deleted: %v", err)
		}
		if res.Identical {
			t.Fatalf("expected Identical=false for deleted file")
		}
		if res.LinesDel != 2 || res.LinesAdded != 0 {
			t.Fatalf("expected +0 -2 for deleted legacy.conf, got +%d -%d", res.LinesAdded, res.LinesDel)
		}
	})

	t.Run("new file (snap missing)", func(t *testing.T) {
		snapFile := filepath.Join(snapInit, "notes.md")
		liveFile := filepath.Join(mb.RootDir, "notes.md")

		res, err := RenderFileDiff(ctx, snapFile, liveFile, DiffModeUnified, "builtin")
		if err != nil {
			t.Fatalf("RenderFileDiff new: %v", err)
		}
		if res.Identical {
			t.Fatalf("expected Identical=false for new file")
		}
		if res.LinesAdded != 1 || res.LinesDel != 0 {
			t.Fatalf("expected +1 -0 for new notes.md, got +%d -%d", res.LinesAdded, res.LinesDel)
		}
	})

	t.Run("binary file detection", func(t *testing.T) {
		binSnap := filepath.Join(t.TempDir(), "snap.bin")
		binLive := filepath.Join(t.TempDir(), "live.bin")
		if err := os.WriteFile(binSnap, []byte{0x00, 0x01, 0x02, 0xFF}, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(binLive, []byte{0x00, 0x01, 0x03, 0xFF, 0xAA}, 0o644); err != nil {
			t.Fatal(err)
		}

		res, err := RenderFileDiff(ctx, binSnap, binLive, DiffModeUnified, "builtin")
		if err != nil {
			t.Fatalf("RenderFileDiff binary: %v", err)
		}
		if !res.IsBinary {
			t.Fatalf("expected IsBinary=true")
		}
		if res.Identical {
			t.Fatalf("expected Identical=false for different binaries")
		}
	})

	t.Run("directory summary", func(t *testing.T) {
		snapDir := filepath.Join(snapInit, "src")
		liveDir := filepath.Join(mb.RootDir, "src")

		res, err := RenderFileDiff(ctx, snapDir, liveDir, DiffModeUnified, "builtin")
		if err != nil {
			t.Fatalf("RenderFileDiff dir: %v", err)
		}
		if !strings.Contains(res.Content, "directory") {
			t.Fatalf("expected directory summary, got %q", res.Content)
		}
	})

	t.Run("raw mode", func(t *testing.T) {
		snapFile := filepath.Join(snapInit, "config", "legacy.conf")
		liveFile := filepath.Join(mb.RootDir, "config", "legacy.conf")

		res, err := RenderFileDiff(ctx, snapFile, liveFile, DiffModeRaw, "auto")
		if err != nil {
			t.Fatalf("RenderFileDiff raw: %v", err)
		}
		if res.Renderer != "raw" {
			t.Fatalf("expected renderer=raw, got %q", res.Renderer)
		}
		want := "mode=legacy\nretries=3\n"
		if res.Content != want {
			t.Fatalf("raw content mismatch:\ngot:  %q\nwant: %q", res.Content, want)
		}
	})
}


func TestFilterDiffEntriesExcludesModifiedCWDNoise(t *testing.T) {
	raw := []backend.DiffEntry{
		{Kind: backend.DiffModified, RelPath: "/"},
		{Kind: backend.DiffModified, RelPath: "/test"},
		{Kind: backend.DiffAdded, RelPath: "/test/new.txt"},
		{Kind: backend.DiffModified, RelPath: "/test/sub/a.go"},
		{Kind: backend.DiffModified, RelPath: "/other/b.go"},
	}

	gotSub := filterDiffEntries(raw, "/test", true)
	if len(gotSub) != 2 {
		t.Fatalf("expected 2 entries under /test (excluding M /test), got %+v", gotSub)
	}
	if gotSub[0].RelPath != "/test/new.txt" || gotSub[1].RelPath != "/test/sub/a.go" {
		t.Fatalf("unexpected entries: %+v", gotSub)
	}

	gotRoot := filterDiffEntries(raw, "", true)
	for _, e := range gotRoot {
		if e.RelPath == "/" && e.Kind == backend.DiffModified {
			t.Fatalf("expected M / root noise to be excluded, got %+v", gotRoot)
		}
	}
}


func TestCoalesceDiffEntriesMergesADAndDropsParentDirNoise(t *testing.T) {
	raw := []backend.DiffEntry{
		{Kind: backend.DiffModified, RelPath: "/test"},
		{Kind: backend.DiffModified, RelPath: "/test/sub"},
		{Kind: backend.DiffRemoved, RelPath: "/test/sub/edited.txt"},
		{Kind: backend.DiffAdded, RelPath: "/test/sub/edited.txt"},
		{Kind: backend.DiffAdded, RelPath: "/test/brand_new.txt"},
	}

	got := filterDiffEntries(raw, "/test", true)
	if len(got) != 2 {
		t.Fatalf("expected 2 clean entries (brand_new.txt A + sub/edited.txt M), got %+v", got)
	}
	if got[0].Kind != backend.DiffAdded || got[0].RelPath != "/test/brand_new.txt" {
		t.Fatalf("unexpected entry[0]: %+v", got[0])
	}
	if got[1].Kind != backend.DiffModified || got[1].RelPath != "/test/sub/edited.txt" {
		t.Fatalf("expected A+D coalesced to M for edited.txt, got %+v", got[1])
	}
}

func TestWalkFallbackSkipsByteReadAcrossDifferentInodesWithSameMetadata(t *testing.T) {
	dir := t.TempDir()
	snapDir := filepath.Join(dir, ".zfs", "snapshot", "s1")
	if err := os.MkdirAll(snapDir, 0o755); err != nil {
		t.Fatal(err)
	}

	snapFile := filepath.Join(snapDir, "same.dat")
	liveFile := filepath.Join(dir, "same.dat")
	// Separate inodes (simulating cross-mount st_dev difference on ZFS), identical size/mtime/mode.
	if err := os.WriteFile(snapFile, []byte("aaaa"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(liveFile, []byte("aaaa"), 0o644); err != nil {
		t.Fatal(err)
	}
	ts := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	if err := os.Chtimes(snapFile, ts, ts); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(liveFile, ts, ts); err != nil {
		t.Fatal(err)
	}

	tc := TargetContext{
		Dataset:    "tank/test",
		Mountpoint: dir,
		RelPath:    "",
		LivePath:   dir,
		IsDir:      true,
	}

	entries, usedFallback, err := DiffDirectory(context.Background(), nil, tc, "s1", "")
	if err != nil {
		t.Fatalf("DiffDirectory walk fallback: %v", err)
	}
	if !usedFallback {
		t.Fatalf("expected usedFallback=true")
	}
	if len(entries) != 0 {
		t.Fatalf("expected 0 diff entries for identical metadata files, got %+v", entries)
	}

	hasChanges, err := dirHasChanges(context.Background(), nil, tc, "s1", "")
	if err != nil {
		t.Fatalf("dirHasChanges: %v", err)
	}
	if hasChanges {
		t.Fatalf("expected dirHasChanges=false")
	}

	// Modify live file size/mtime -> dirHasChanges should immediately detect change.
	if err := os.WriteFile(liveFile, []byte("aaaa-modified"), 0o644); err != nil {
		t.Fatal(err)
	}
	hasChanges, err = dirHasChanges(context.Background(), nil, tc, "s1", "")
	if err != nil {
		t.Fatalf("dirHasChanges after edit: %v", err)
	}
	if !hasChanges {
		t.Fatalf("expected dirHasChanges=true after edit")
	}
}

func TestRenderFileDiffLargeTextFast(t *testing.T) {
	dir := t.TempDir()
	var b1, b2 strings.Builder
	for i := 0; i < 15000; i++ {
		line := fmt.Sprintf("line-%06d: some payload text for diff benchmark\n", i)
		b1.WriteString(line)
		if i == 7500 {
			b2.WriteString("line-007500: MODIFIED payload text\n")
		} else {
			b2.WriteString(line)
		}
	}
	f1 := filepath.Join(dir, "a.txt")
	f2 := filepath.Join(dir, "b.txt")
	if err := os.WriteFile(f1, []byte(b1.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f2, []byte(b2.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	res, err := RenderFileDiff(context.Background(), f1, f2, DiffModeUnified, "builtin")
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("RenderFileDiff large text: %v", err)
	}
	if res.LinesAdded != 1 || res.LinesDel != 1 {
		t.Fatalf("expected +1 -1, got +%d -%d", res.LinesAdded, res.LinesDel)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("large 15k-line diff took too long: %v", elapsed)
	}
}
