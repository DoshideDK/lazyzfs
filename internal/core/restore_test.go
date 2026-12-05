package core

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/DoshideDK/lazyzfs/internal/backend"
)

func requireRsync(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("rsync"); err != nil {
		t.Skip("rsync not found in PATH")
	}
}

func TestBuildRestoreCommand(t *testing.T) {
	t.Run("soft file restore", func(t *testing.T) {
		got := BuildRestoreCommand(RestoreOptions{
			SnapPath: "/tank/.zfs/snapshot/s1/a.txt",
			LivePath: "/tank/a.txt",
			IsDir:    false,
			Mode:     RestoreSoft,
		})
		want := []string{"rsync", "-a", "--itemize-changes", "/tank/.zfs/snapshot/s1/a.txt", "/tank/a.txt"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("hard dir restore with sudo and dry-run", func(t *testing.T) {
		got := BuildRestoreCommand(RestoreOptions{
			SnapPath: "/tank/.zfs/snapshot/s1/dir///",
			LivePath: "/tank/dir",
			IsDir:    true,
			Mode:     RestoreHard,
			DryRun:   true,
			UseSudo:  true,
		})
		want := []string{"sudo", "rsync", "-a", "--itemize-changes", "--exclude=.zfs", "--delete", "--dry-run", "/tank/.zfs/snapshot/s1/dir/", "/tank/dir/"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})
}

func TestExecuteRestore_SingleFile(t *testing.T) {
	requireRsync(t)

	dir := t.TempDir()
	mb, err := backend.SeedDemo(dir)
	if err != nil {
		t.Fatalf("SeedDemo: %v", err)
	}

	snapFile := filepath.Join(mb.RootDir, ".zfs", "snapshot", "20261205_100000_init", "src", "main.go")
	liveFile := filepath.Join(mb.RootDir, "src", "main.go")

	res, err := ExecuteRestore(context.Background(), mb, RestoreOptions{
		Dataset:  mb.Dataset,
		SnapName: "20261205_100000_init",
		SnapPath: snapFile,
		LivePath: liveFile,
		IsDir:    false,
		Mode:     RestoreSoft,
	})
	if err != nil {
		t.Fatalf("ExecuteRestore single file: %v", err)
	}
	if len(res.Command) == 0 {
		t.Fatalf("expected non-empty Command")
	}

	gotBytes, err := os.ReadFile(liveFile)
	if err != nil {
		t.Fatalf("read restored file: %v", err)
	}
	wantBytes, err := os.ReadFile(snapFile)
	if err != nil {
		t.Fatalf("read snap file: %v", err)
	}
	if string(gotBytes) != string(wantBytes) {
		t.Fatalf("restored file mismatch:\ngot:\n%s\nwant:\n%s", gotBytes, wantBytes)
	}
}

func TestExecuteRestore_SoftDirectoryKeepsExtraFiles(t *testing.T) {
	requireRsync(t)

	dir := t.TempDir()
	mb, err := backend.SeedDemo(dir)
	if err != nil {
		t.Fatalf("SeedDemo: %v", err)
	}

	snapRoot := filepath.Join(mb.RootDir, ".zfs", "snapshot", "20261205_100000_init")

	_, err = ExecuteRestore(context.Background(), mb, RestoreOptions{
		Dataset:  mb.Dataset,
		SnapName: "20261205_100000_init",
		SnapPath: snapRoot,
		LivePath: mb.RootDir,
		IsDir:    true,
		Mode:     RestoreSoft,
	})
	if err != nil {
		t.Fatalf("ExecuteRestore soft dir: %v", err)
	}

	// Extra live-only file notes.md must be preserved in Soft mode.
	if _, err := os.Stat(filepath.Join(mb.RootDir, "notes.md")); err != nil {
		t.Fatalf("expected notes.md to remain after soft restore: %v", err)
	}

	// Deleted file config/legacy.conf must be restored.
	legacy, err := os.ReadFile(filepath.Join(mb.RootDir, "config", "legacy.conf"))
	if err != nil {
		t.Fatalf("expected config/legacy.conf to be restored: %v", err)
	}
	if !strings.Contains(string(legacy), "mode=legacy") {
		t.Fatalf("unexpected legacy.conf content: %q", string(legacy))
	}

	// src/main.go must match v1.
	mainGo, err := os.ReadFile(filepath.Join(mb.RootDir, "src", "main.go"))
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	if !strings.Contains(string(mainGo), "hello v1") {
		t.Fatalf("expected hello v1 in main.go, got:\n%s", string(mainGo))
	}
}

func TestExecuteRestore_HardDirectoryDeletesExtraFiles(t *testing.T) {
	requireRsync(t)

	dir := t.TempDir()
	mb, err := backend.SeedDemo(dir)
	if err != nil {
		t.Fatalf("SeedDemo: %v", err)
	}

	snapRoot := filepath.Join(mb.RootDir, ".zfs", "snapshot", "20261205_100000_init")

	_, err = ExecuteRestore(context.Background(), mb, RestoreOptions{
		Dataset:  mb.Dataset,
		SnapName: "20261205_100000_init",
		SnapPath: snapRoot,
		LivePath: mb.RootDir,
		IsDir:    true,
		Mode:     RestoreHard,
	})
	if err != nil {
		t.Fatalf("ExecuteRestore hard dir: %v", err)
	}

	// notes.md must be deleted in Hard mode.
	if _, err := os.Stat(filepath.Join(mb.RootDir, "notes.md")); !os.IsNotExist(err) {
		t.Fatalf("expected notes.md to be deleted in hard restore, err=%v", err)
	}

	// config/legacy.conf must be restored.
	if _, err := os.Stat(filepath.Join(mb.RootDir, "config", "legacy.conf")); err != nil {
		t.Fatalf("expected config/legacy.conf to be restored: %v", err)
	}

	// .zfs snapshot directory must be preserved.
	if _, err := os.Stat(snapRoot); err != nil {
		t.Fatalf("expected .zfs snapshot dir to be preserved: %v", err)
	}
}

func TestExecuteRestore_AutoSnapshotBefore(t *testing.T) {
	requireRsync(t)

	dir := t.TempDir()
	mb, err := backend.SeedDemo(dir)
	if err != nil {
		t.Fatalf("SeedDemo: %v", err)
	}

	snapFile := filepath.Join(mb.RootDir, ".zfs", "snapshot", "20261205_100000_init", "src", "main.go")
	liveFile := filepath.Join(mb.RootDir, "src", "main.go")

	res, err := ExecuteRestore(context.Background(), mb, RestoreOptions{
		Dataset:            mb.Dataset,
		SnapName:           "20261205_100000_init",
		SnapPath:           snapFile,
		LivePath:           liveFile,
		IsDir:              false,
		Mode:               RestoreSoft,
		AutoSnapshotBefore: true,
	})
	if err != nil {
		t.Fatalf("ExecuteRestore with AutoSnapshotBefore: %v", err)
	}
	if !strings.HasPrefix(res.PreRestoreSnap, "pre-restore_") {
		t.Fatalf("expected PreRestoreSnap with prefix pre-restore_, got %q", res.PreRestoreSnap)
	}

	snaps, err := mb.ListSnapshots(mb.Dataset)
	if err != nil {
		t.Fatalf("ListSnapshots: %v", err)
	}
	found := false
	for _, s := range snaps {
		if s.Name == res.PreRestoreSnap {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("pre-restore snapshot %q not found in MockBackend snapshots: %+v", res.PreRestoreSnap, snaps)
	}

	// Verify the pre-restore snapshot captured the v3 live version before restore overwrote it.
	preSnapMain, err := os.ReadFile(filepath.Join(mb.RootDir, ".zfs", "snapshot", res.PreRestoreSnap, "src", "main.go"))
	if err != nil {
		t.Fatalf("read pre-restore snapshot main.go: %v", err)
	}
	if !strings.Contains(string(preSnapMain), "hello v3 live") {
		t.Fatalf("expected pre-restore snapshot to contain v3 live content, got:\n%s", string(preSnapMain))
	}
}

func TestDryRunRestore_DoesNotModifyLive(t *testing.T) {
	requireRsync(t)

	dir := t.TempDir()
	mb, err := backend.SeedDemo(dir)
	if err != nil {
		t.Fatalf("SeedDemo: %v", err)
	}

	snapFile := filepath.Join(mb.RootDir, ".zfs", "snapshot", "20261205_100000_init", "src", "main.go")
	liveFile := filepath.Join(mb.RootDir, "src", "main.go")

	beforeBytes, err := os.ReadFile(liveFile)
	if err != nil {
		t.Fatalf("read live before dry-run: %v", err)
	}

	res, err := DryRunRestore(context.Background(), RestoreOptions{
		Dataset:  mb.Dataset,
		SnapName: "20261205_100000_init",
		SnapPath: snapFile,
		LivePath: liveFile,
		IsDir:    false,
		Mode:     RestoreSoft,
	})
	if err != nil {
		t.Fatalf("DryRunRestore: %v", err)
	}

	if res.Output == "" {
		t.Fatalf("expected itemized change output from dry-run")
	}
	if !strings.Contains(res.Output, "main.go") {
		t.Fatalf("expected main.go in dry-run output, got:\n%s", res.Output)
	}

	afterBytes, err := os.ReadFile(liveFile)
	if err != nil {
		t.Fatalf("read live after dry-run: %v", err)
	}
	if string(beforeBytes) != string(afterBytes) {
		t.Fatalf("DryRunRestore modified live file!")
	}
}
