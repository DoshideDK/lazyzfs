package backend

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestMockBackendLifecycleAndHardlinkCOW(t *testing.T) {
	dir := t.TempDir()
	mb, err := SeedDemo(dir)
	if err != nil {
		t.Fatalf("SeedDemo failed: %v", err)
	}

	// ResolveDataset from both live and snapshot paths.
	ds, mp, err := mb.ResolveDataset(filepath.Join(dir, "src", "main.go"))
	if err != nil || ds != "tank/demo" || mp != dir {
		t.Fatalf("ResolveDataset live got (%q, %q, %v)", ds, mp, err)
	}
	ds2, mp2, err := mb.ResolveDataset(filepath.Join(dir, ".zfs", "snapshot", "20261205_100000_init", "src"))
	if err != nil || ds2 != "tank/demo" || mp2 != dir {
		t.Fatalf("ResolveDataset snap got (%q, %q, %v)", ds2, mp2, err)
	}

	// ListSnapshots newest-first.
	snaps, err := mb.ListSnapshots(ds)
	if err != nil {
		t.Fatalf("ListSnapshots failed: %v", err)
	}
	if len(snaps) != 3 {
		t.Fatalf("expected 3 snapshots, got %d", len(snaps))
	}
	if snaps[0].Name != "20261205_180000_cleanup" || snaps[2].Name != "20261205_100000_init" {
		t.Fatalf("unexpected snapshot order: %+v", snaps)
	}

	// Verify hardlink COW emulation: README.md was untouched between snap 1 and snap 2 -> SameFile must be true!
	r1, err := os.Lstat(filepath.Join(dir, ".zfs", "snapshot", "20261205_100000_init", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	r2, err := os.Lstat(filepath.Join(dir, ".zfs", "snapshot", "20261205_140000_feat_a", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(r1, r2) {
		t.Fatalf("expected README.md to share inode between snap1 and snap2 (COW emulation)")
	}

	// Verify DiffSnapshots (HEAD -> LIVE) detects modified main.go and added notes.md.
	diffs, err := mb.DiffSnapshots(ds, snaps[0].Name, "")
	if err != nil {
		t.Fatalf("DiffSnapshots failed: %v", err)
	}
	foundMain, foundNotes := false, false
	for _, d := range diffs {
		if d.RelPath == "/src/main.go" && d.Kind == DiffModified {
			foundMain = true
		}
		if d.RelPath == "/notes.md" && d.Kind == DiffAdded {
			foundNotes = true
		}
	}
	if !foundMain || !foundNotes {
		t.Fatalf("expected /src/main.go(M) and /notes.md(A), got %+v", diffs)
	}

	// Verify DisableDiff returns ErrDiffUnavailable.
	mb.DisableDiff = true
	if _, err := mb.DiffSnapshots(ds, snaps[0].Name, ""); !errors.Is(err, ErrDiffUnavailable) {
		t.Fatalf("expected ErrDiffUnavailable, got %v", err)
	}
	mb.DisableDiff = false

	// Create and destroy snapshot.
	if err := mb.CreateSnapshot(ds, "manual_test"); err != nil {
		t.Fatalf("CreateSnapshot failed: %v", err)
	}
	if err := mb.CreateSnapshot(ds, "manual_test"); !errors.Is(err, ErrSnapExists) {
		t.Fatalf("expected ErrSnapExists on duplicate, got %v", err)
	}
	if err := mb.DestroySnapshot(ds, "manual_test"); err != nil {
		t.Fatalf("DestroySnapshot failed: %v", err)
	}
	if err := mb.DestroySnapshot(ds, "manual_test"); !errors.Is(err, ErrSnapNotFound) {
		t.Fatalf("expected ErrSnapNotFound after destroy, got %v", err)
	}
}
