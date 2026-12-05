package tui

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dk/zfs-tui/internal/backend"
	"github.com/dk/zfs-tui/internal/config"
	"github.com/dk/zfs-tui/internal/core"
	"github.com/dk/zfs-tui/internal/timemachine"
)

func TestTimelineNavigationEmitsYaziCDAndSuppressesEcho(t *testing.T) {
	dir := t.TempDir()
	mb, err := backend.SeedDemo(dir)
	if err != nil {
		t.Fatal(err)
	}
	svc := core.NewService(mb)
	cfg := config.DefaultConfig()

	app := NewTimelineApp(svc, cfg, filepath.Join(dir, "src"), 123456)

	var emitted []string
	app.emitCDFn = func(ctx context.Context, clientID uint64, targetPath string) error {
		emitted = append(emitted, targetPath)
		return nil
	}

	// Initial load snapshots.
	msg := app.loadSnapshotsCmd(app.tc, "")()
	app.Update(msg)

	if app.outOfZFS {
		t.Fatalf("expected inside ZFS dataset")
	}
	if len(app.snaps) != 3 {
		t.Fatalf("expected 3 snapshots, got %d", len(app.snaps))
	}
	if app.cursor != 0 {
		t.Fatalf("expected initial cursor at LIVE (0), got %d", app.cursor)
	}

	// Press j (nav.down) -> moves to HEAD (cursor 1) and schedules emit.
	app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	if app.cursor != 1 {
		t.Fatalf("expected cursor 1 after j, got %d", app.cursor)
	}

	// Fire debounce tick -> should emit snapshot path for HEAD/src.
	_, cmd := app.Update(timelineEmitTickMsg{seq: app.emitSeq})
	if cmd == nil {
		t.Fatalf("expected emit cmd after debounce tick")
	}
	cmd()

	wantPath := filepath.Join(dir, ".zfs", "snapshot", "20261205_180000_cleanup", "src")
	if len(emitted) != 1 || emitted[0] != wantPath {
		t.Fatalf("expected emit %q, got %v", wantPath, emitted)
	}

	// Simulate Yazi echoing back the same path -> must be suppressed without changing cursor.
	app.Update(timelineYaziCDMsg{ev: timemachine.CDEvent{SenderID: 123456, URL: wantPath}})
	if app.cursor != 1 {
		t.Fatalf("expected cursor to remain 1 on echo, got %d", app.cursor)
	}
}

func TestTimelineAdaptsWhenYaziLeavesAndReentersZFS(t *testing.T) {
	dir := t.TempDir()
	mb, err := backend.SeedDemo(dir)
	if err != nil {
		t.Fatal(err)
	}
	svc := core.NewService(mb)
	cfg := config.DefaultConfig()

	app := NewTimelineApp(svc, cfg, dir, 99999)
	app.emitCDFn = func(ctx context.Context, clientID uint64, targetPath string) error { return nil }

	// Load initial ZFS dataset.
	app.Update(app.loadSnapshotsCmd(app.tc, "")())
	if app.outOfZFS || len(app.snaps) != 3 {
		t.Fatalf("expected 3 snapshots initially, got outOfZFS=%v len=%d", app.outOfZFS, len(app.snaps))
	}

	// Yazi navigates outside ZFS (e.g. /tmp).
	app.Update(timelineYaziCDMsg{ev: timemachine.CDEvent{SenderID: 99999, URL: "/tmp"}})
	if !app.outOfZFS || app.outOfZFSPath != "/tmp" {
		t.Fatalf("expected outOfZFS=true for /tmp, got outOfZFS=%v path=%q", app.outOfZFS, app.outOfZFSPath)
	}
	if !strings.Contains(app.View(), "Not on a ZFS dataset") {
		t.Fatalf("expected outside-ZFS view notice, got:\n%s", app.View())
	}

	// Yazi navigates back into ZFS dataset (src subdir).
	_, cmd := app.Update(timelineYaziCDMsg{ev: timemachine.CDEvent{SenderID: 99999, URL: filepath.Join(dir, "src")}})
	if app.outOfZFS {
		t.Fatalf("expected outOfZFS=false after re-entering ZFS")
	}
	if cmd == nil {
		t.Fatalf("expected snapshot reload cmd upon re-entering ZFS")
	}
	// Run the reload cmd and feed result.
	app.Update(cmd())
	if len(app.snaps) != 3 || app.tc.RelPath != "/src" {
		t.Fatalf("expected 3 snapshots for /src, got len=%d rel=%q", len(app.snaps), app.tc.RelPath)
	}
}
