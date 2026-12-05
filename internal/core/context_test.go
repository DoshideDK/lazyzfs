package core

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/DoshideDK/lazyzfs/internal/backend"
)

func TestCleanRelPath(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"/", ""},
		{".", ""},
		{"src/main.go", "/src/main.go"},
		{"/src/main.go/", "/src/main.go"},
		{"/src//sub/../main.go", "/src/main.go"},
		{`src\main.go`, "/src/main.go"},
	}
	for _, tc := range tests {
		if got := CleanRelPath(tc.in); got != tc.want {
			t.Errorf("CleanRelPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSnapshotTargetPath(t *testing.T) {
	got := SnapshotTargetPath("/mnt/tank/demo", "snap1", "/src/main.go")
	want := filepath.Join("/mnt/tank/demo", ".zfs", "snapshot", "snap1", "src", "main.go")
	if got != want {
		t.Fatalf("SnapshotTargetPath = %q, want %q", got, want)
	}

	rootGot := SnapshotTargetPath("/mnt/tank/demo", "snap1", "")
	rootWant := filepath.Join("/mnt/tank/demo", ".zfs", "snapshot", "snap1")
	if rootGot != rootWant {
		t.Fatalf("SnapshotTargetPath(root) = %q, want %q", rootGot, rootWant)
	}
}

func TestResolveContextAndListFilteredSnapshots(t *testing.T) {
	root := t.TempDir()
	mb, err := backend.SeedDemo(root)
	if err != nil {
		t.Fatalf("SeedDemo: %v", err)
	}

	t.Run("live root directory", func(t *testing.T) {
		tc, err := ResolveContext(mb, root)
		if err != nil {
			t.Fatalf("ResolveContext(root): %v", err)
		}
		if tc.Dataset != "tank/demo" || tc.RelPath != "" || !tc.IsDir || tc.InitialSnap != "" {
			t.Fatalf("unexpected root TargetContext: %+v", tc)
		}

		snaps, err := ListFilteredSnapshots(context.Background(), mb, tc)
		if err != nil {
			t.Fatalf("ListFilteredSnapshots: %v", err)
		}
		if len(snaps) != 3 {
			t.Fatalf("got %d snaps, want 3", len(snaps))
		}
		if snaps[0].Label != "HEAD" || snaps[0].Snapshot.Name != "20261205_180000_cleanup" {
			t.Errorf("snaps[0] = %+v", snaps[0])
		}
		if snaps[1].Label != "HEAD~1" || snaps[1].Snapshot.Name != "20261205_140000_feat_a" {
			t.Errorf("snaps[1] = %+v", snaps[1])
		}
		if snaps[2].Label != "HEAD~2" || snaps[2].Snapshot.Name != "20261205_100000_init" {
			t.Errorf("snaps[2] = %+v", snaps[2])
		}
	})

	t.Run("snapshot path resolves to live context with InitialSnap", func(t *testing.T) {
		snapFile := filepath.Join(root, ".zfs", "snapshot", "20261205_140000_feat_a", "src", "main.go")
		tc, err := ResolveContext(mb, snapFile)
		if err != nil {
			t.Fatalf("ResolveContext(snapFile): %v", err)
		}
		if tc.InitialSnap != "20261205_140000_feat_a" {
			t.Errorf("InitialSnap = %q, want 20261205_140000_feat_a", tc.InitialSnap)
		}
		if tc.RelPath != "/src/main.go" {
			t.Errorf("RelPath = %q, want /src/main.go", tc.RelPath)
		}
		if tc.LivePath != filepath.Join(root, "src", "main.go") {
			t.Errorf("LivePath = %q, want %q", tc.LivePath, filepath.Join(root, "src", "main.go"))
		}
		if tc.IsDir {
			t.Errorf("expected IsDir=false for src/main.go")
		}
	})

	t.Run("deleted file filters out snapshots where file is absent", func(t *testing.T) {
		legacyLive := filepath.Join(root, "config", "legacy.conf")
		tc, err := ResolveContext(mb, legacyLive)
		if err != nil {
			t.Fatalf("ResolveContext(legacy): %v", err)
		}
		snaps, err := ListFilteredSnapshots(context.Background(), mb, tc)
		if err != nil {
			t.Fatalf("ListFilteredSnapshots(legacy): %v", err)
		}
		if len(snaps) != 2 {
			t.Fatalf("got %d filtered snaps for legacy.conf, want 2", len(snaps))
		}
		if snaps[0].Label != "HEAD" || snaps[0].Snapshot.Name != "20261205_140000_feat_a" {
			t.Errorf("snaps[0] = %+v, want HEAD -> 20261205_140000_feat_a", snaps[0])
		}
		if snaps[1].Label != "HEAD~1" || snaps[1].Snapshot.Name != "20261205_100000_init" {
			t.Errorf("snaps[1] = %+v, want HEAD~1 -> 20261205_100000_init", snaps[1])
		}
	})

	t.Run("outside dataset returns ErrNotZFS", func(t *testing.T) {
		other := t.TempDir()
		if _, err := ResolveContext(mb, other); !errors.Is(err, backend.ErrNotZFS) {
			t.Fatalf("expected ErrNotZFS, got %v", err)
		}
	})

	t.Run("cancelled context returns context.Canceled", func(t *testing.T) {
		tc, _ := ResolveContext(mb, filepath.Join(root, "README.md"))
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := ListFilteredSnapshots(ctx, mb, tc); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	})
}

func TestResolveHeadRef(t *testing.T) {
	snaps := []SnapRef{
		{Snapshot: backend.Snapshot{Name: "s3"}, Index: 0, Label: "HEAD"},
		{Snapshot: backend.Snapshot{Name: "s2"}, Index: 1, Label: "HEAD~1"},
		{Snapshot: backend.Snapshot{Name: "s1"}, Index: 2, Label: "HEAD~2"},
	}

	got, err := ResolveHeadRef(snaps, "HEAD")
	if err != nil || got.Snapshot.Name != "s3" {
		t.Fatalf("HEAD -> (%+v, %v), want s3", got, err)
	}

	got, err = ResolveHeadRef(snaps, "HEAD~2")
	if err != nil || got.Snapshot.Name != "s1" {
		t.Fatalf("HEAD~2 -> (%+v, %v), want s1", got, err)
	}

	got, err = ResolveHeadRef(snaps, "s2")
	if err != nil || got.Index != 1 {
		t.Fatalf("exact name s2 -> (%+v, %v), want index 1", got, err)
	}

	if _, err := ResolveHeadRef(snaps, "HEAD~5"); !errors.Is(err, backend.ErrSnapNotFound) {
		t.Fatalf("HEAD~5 expected ErrSnapNotFound, got %v", err)
	}
	if _, err := ResolveHeadRef(snaps, "nope"); !errors.Is(err, backend.ErrSnapNotFound) {
		t.Fatalf("nope expected ErrSnapNotFound, got %v", err)
	}
}
