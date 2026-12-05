package core

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/DoshideDK/lazyzfs/internal/backend"
)

func TestFileHistoryDeduplication(t *testing.T) {
	root := t.TempDir()
	mb, err := backend.SeedDemo(root)
	if err != nil {
		t.Fatalf("SeedDemo: %v", err)
	}

	rootCtx, err := ResolveContext(mb, root)
	if err != nil {
		t.Fatalf("ResolveContext(root): %v", err)
	}

	t.Run("README.md deduplicates untouched hardlinked snap2", func(t *testing.T) {
		versions, err := FileHistory(context.Background(), mb, rootCtx, "/README.md", false)
		if err != nil {
			t.Fatalf("FileHistory(README.md): %v", err)
		}
		if len(versions) != 2 {
			t.Fatalf("got %d versions, want 2 (snap2 should be folded into snap1): %+v", len(versions), versions)
		}

		// Newest first: cleanup (modified) -> init (created, collapsed=1)
		if versions[0].SnapRef.Snapshot.Name != "20261205_180000_cleanup" {
			t.Errorf("versions[0].Snap = %q, want 20261205_180000_cleanup", versions[0].SnapRef.Snapshot.Name)
		}
		if versions[0].Status != StatusModified || !versions[0].Exists || versions[0].SizeDelta <= 0 {
			t.Errorf("versions[0] = %+v, want StatusModified with positive SizeDelta", versions[0])
		}
		if versions[0].Collapsed != 0 {
			t.Errorf("versions[0].Collapsed = %d, want 0", versions[0].Collapsed)
		}

		if versions[1].SnapRef.Snapshot.Name != "20261205_100000_init" {
			t.Errorf("versions[1].Snap = %q, want 20261205_100000_init", versions[1].SnapRef.Snapshot.Name)
		}
		if versions[1].Status != StatusCreated || !versions[1].Exists || versions[1].Collapsed != 1 {
			t.Errorf("versions[1] = %+v, want StatusCreated with Collapsed=1", versions[1])
		}

		// includeUnchanged == true should return all 3 snapshots.
		allVersions, err := FileHistory(context.Background(), mb, rootCtx, "/README.md", true)
		if err != nil {
			t.Fatalf("FileHistory(README.md, includeUnchanged=true): %v", err)
		}
		if len(allVersions) != 3 {
			t.Fatalf("got %d versions with includeUnchanged=true, want 3", len(allVersions))
		}
		if allVersions[1].Status != StatusUnchanged {
			t.Errorf("middle snapshot status = %q, want %q", allVersions[1].Status, StatusUnchanged)
		}
	})

	t.Run("src/main.go tracks all modifications with SizeDelta", func(t *testing.T) {
		mainCtx, err := ResolveContext(mb, filepath.Join(root, "src", "main.go"))
		if err != nil {
			t.Fatalf("ResolveContext(src/main.go): %v", err)
		}

		// Empty relPath should default to tc.RelPath.
		versions, err := FileHistory(context.Background(), mb, mainCtx, "", false)
		if err != nil {
			t.Fatalf("FileHistory(src/main.go): %v", err)
		}
		if len(versions) != 2 {
			t.Fatalf("got %d versions, want 2: %+v", len(versions), versions)
		}

		if versions[0].SnapRef.Snapshot.Name != "20261205_140000_feat_a" || versions[0].Status != StatusModified {
			t.Errorf("versions[0] = %+v, want 20261205_140000_feat_a StatusModified", versions[0])
		}
		if versions[0].SizeDelta <= 0 {
			t.Errorf("versions[0].SizeDelta = %d, want > 0", versions[0].SizeDelta)
		}
		if versions[0].Collapsed != 1 {
			t.Errorf("versions[0].Collapsed = %d, want 1 (cleanup snap folded)", versions[0].Collapsed)
		}
		if versions[1].SnapRef.Snapshot.Name != "20261205_100000_init" || versions[1].Status != StatusCreated {
			t.Errorf("versions[1] = %+v, want 20261205_100000_init StatusCreated", versions[1])
		}

		// Snapshot the live v3 modification and verify all 3 changes appear.
		snap4Time := time.Date(2026, 12, 5, 22, 0, 0, 0, time.UTC)
		if err := mb.CreateSnapshotAt("tank/demo", "20261205_220000_live_v3", snap4Time); err != nil {
			t.Fatalf("CreateSnapshotAt: %v", err)
		}
		versionsAfter, err := FileHistory(context.Background(), mb, mainCtx, "", false)
		if err != nil {
			t.Fatalf("FileHistory after snap4: %v", err)
		}
		if len(versionsAfter) != 3 {
			t.Fatalf("got %d versions after snap4, want 3: %+v", len(versionsAfter), versionsAfter)
		}
		if versionsAfter[0].SnapRef.Snapshot.Name != "20261205_220000_live_v3" ||
			versionsAfter[0].Status != StatusModified || versionsAfter[0].SizeDelta <= 0 {
			t.Errorf("versionsAfter[0] = %+v, want live_v3 StatusModified with positive SizeDelta", versionsAfter[0])
		}
	})

	t.Run("config/legacy.conf shows creation and deletion", func(t *testing.T) {
		versions, err := FileHistory(context.Background(), mb, rootCtx, "/config/legacy.conf", false)
		if err != nil {
			t.Fatalf("FileHistory(config/legacy.conf): %v", err)
		}
		if len(versions) != 2 {
			t.Fatalf("got %d versions, want 2: %+v", len(versions), versions)
		}
		if versions[0].SnapRef.Snapshot.Name != "20261205_180000_cleanup" ||
			versions[0].Status != StatusDeleted || versions[0].Exists {
			t.Errorf("versions[0] = %+v, want StatusDeleted Exists=false", versions[0])
		}
		if versions[0].SizeDelta >= 0 {
			t.Errorf("versions[0].SizeDelta = %d, want negative size delta on deletion", versions[0].SizeDelta)
		}
		// Snap4 (added in previous subtest) also doesn't have legacy.conf, so it's folded into deletion.
		if versions[1].SnapRef.Snapshot.Name != "20261205_100000_init" ||
			versions[1].Status != StatusCreated || !versions[1].Exists || versions[1].Collapsed != 1 {
			t.Errorf("versions[1] = %+v, want init StatusCreated Collapsed=1", versions[1])
		}
	})

	t.Run("cancelled context returns context.Canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := FileHistory(ctx, mb, rootCtx, "/README.md", false); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	})
}


func TestFileHistoryRecursiveDirectoryDedup(t *testing.T) {
	dir := t.TempDir()
	mb, err := backend.SeedDemo(dir)
	if err != nil {
		t.Fatal(err)
	}

	// In SeedDemo:
	// snap1 (init):    README.md, src/main.go (v1), config/legacy.conf
	// snap2 (feat_a):  src/main.go modified (v2); README.md & config/ untouched
	// snap3 (cleanup): README.md modified, config/legacy.conf deleted; src/ untouched
	//
	// Therefore:
	// - For /src:     only snap2 (modified) and snap1 (created) have changes; snap3 is folded!
	// - For /config:  only snap3 (legacy.conf removed) and snap1 (created) have changes; snap2 is folded!
	tc, err := ResolveContext(mb, filepath.Join(dir, "src"))
	if err != nil {
		t.Fatal(err)
	}
	srcVers, err := FileHistory(context.Background(), mb, tc, "/src", false)
	if err != nil {
		t.Fatalf("FileHistory(/src) failed: %v", err)
	}
	if len(srcVers) != 2 {
		t.Fatalf("expected 2 deduplicated snapshots for /src (feat_a + init), got %d: %+v", len(srcVers), srcVers)
	}
	if srcVers[0].SnapRef.Snapshot.Name != "20261205_140000_feat_a" || srcVers[0].Collapsed != 1 {
		t.Fatalf("expected feat_a with 1 collapsed (cleanup), got %+v", srcVers[0])
	}
	if srcVers[1].SnapRef.Snapshot.Name != "20261205_100000_init" {
		t.Fatalf("expected init as oldest for /src, got %+v", srcVers[1])
	}

	// Switching directory to /config must yield a different deduplicated snapshot set!
	cfgVers, err := FileHistory(context.Background(), mb, tc, "/config", false)
	if err != nil {
		t.Fatalf("FileHistory(/config) failed: %v", err)
	}
	if len(cfgVers) != 2 {
		t.Fatalf("expected 2 deduplicated snapshots for /config (cleanup + init), got %d: %+v", len(cfgVers), cfgVers)
	}
	if cfgVers[0].SnapRef.Snapshot.Name != "20261205_180000_cleanup" {
		t.Fatalf("expected cleanup as newest change for /config, got %+v", cfgVers[0])
	}
	if cfgVers[1].SnapRef.Snapshot.Name != "20261205_100000_init" || cfgVers[1].Collapsed != 1 {
		t.Fatalf("expected init with 1 collapsed (feat_a) for /config, got %+v", cfgVers[1])
	}
}
