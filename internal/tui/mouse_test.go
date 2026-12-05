package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/DoshideDK/lazyzfs/internal/backend"
	"github.com/DoshideDK/lazyzfs/internal/config"
	"github.com/DoshideDK/lazyzfs/internal/core"
)

func sendMouse(app *App, x, y int, btn tea.MouseButton) tea.Cmd {
	_, cmd := app.Update(tea.MouseMsg{
		X:      x,
		Y:      y,
		Button: btn,
		Action: tea.MouseActionPress,
	})
	return cmd
}

func TestMouseDisabledInConfig(t *testing.T) {
	eng := newStubEngine()
	cfg := config.DefaultConfig()
	cfg.UI.Mouse = false
	app := NewApp(eng, cfg, testTargetDir())
	app.debounceDelay = 0
	app.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	runCmd(app, app.Init())

	layout := app.computeLayout()
	sendMouse(app, layout.preview.x+2, layout.preview.y+2, tea.MouseButtonLeft)
	if app.focus != paneSnapshots {
		t.Fatalf("expected mouse click ignored when ui.mouse=false, got focus=%v", app.focus)
	}
}

func TestMouseWorkspaceFocusAndRowSelect(t *testing.T) {
	eng := newStubEngine()
	app := NewApp(eng, config.DefaultConfig(), testTargetDir())
	app.debounceDelay = 0
	app.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	runCmd(app, app.Init())
	// Show all 3 snapshots.
	runCmd(app, sendKey(app, "f"))

	layout := app.computeLayout()

	// Click 2nd snapshot row (index 1).
	runCmd(app, sendMouse(app, layout.snapshots.x+2, layout.snapshots.y+1+1, tea.MouseButtonLeft))
	if app.focus != paneSnapshots {
		t.Fatalf("expected focus=paneSnapshots, got %v", app.focus)
	}
	if app.snapCursor != 1 {
		t.Fatalf("expected snapCursor=1, got %d", app.snapCursor)
	}

	// Click 3rd file row (index 2).
	runCmd(app, sendMouse(app, layout.files.x+2, layout.files.y+1+2, tea.MouseButtonLeft))
	if app.focus != paneFiles {
		t.Fatalf("expected focus=paneFiles, got %v", app.focus)
	}
	if app.fileCursor != 2 {
		t.Fatalf("expected fileCursor=2, got %d", app.fileCursor)
	}

	// Click inside preview pane -> focuses preview.
	sendMouse(app, layout.preview.x+3, layout.preview.y+3, tea.MouseButtonLeft)
	if app.focus != panePreview {
		t.Fatalf("expected focus=panePreview, got %v", app.focus)
	}

	// Double-click preview top border -> toggles fullscreen zoom.
	sendMouse(app, layout.preview.x+5, layout.preview.y, tea.MouseButtonLeft)
	sendMouse(app, layout.preview.x+5, layout.preview.y, tea.MouseButtonLeft)
	if !app.fullscreenPreview {
		t.Fatalf("expected fullscreenPreview=true after double-click on preview border")
	}

	// Double-click again -> exits fullscreen zoom.
	fsLayout := app.computeLayout()
	sendMouse(app, fsLayout.preview.x+5, fsLayout.preview.y, tea.MouseButtonLeft)
	sendMouse(app, fsLayout.preview.x+5, fsLayout.preview.y, tea.MouseButtonLeft)
	if app.fullscreenPreview {
		t.Fatalf("expected fullscreenPreview=false after second double-click")
	}
}

func TestMouseFilesDoubleClickTreeAndChanged(t *testing.T) {
	tmp := t.TempDir()
	snapName := "20261205_120000"
	snapProjDir := filepath.Join(tmp, ".zfs", "snapshot", snapName, "proj")
	subDir := filepath.Join(snapProjDir, "sub")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(subDir, "nested.txt"), []byte("hi\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	eng := newStubEngine()
	eng.snaps = []core.SnapRef{{
		Snapshot: backend.Snapshot{Name: snapName, Dataset: "tank/home", CreatedAt: time.Now()},
		Index:    0,
		Label:    "HEAD",
		SnapPath: snapProjDir,
	}}
	tc := core.TargetContext{
		Dataset:    "tank/home",
		Mountpoint: tmp,
		RelPath:    "/proj",
		LivePath:   filepath.Join(tmp, "proj"),
		IsDir:      true,
	}

	app := NewApp(eng, config.DefaultConfig(), tc)
	app.debounceDelay = 0
	app.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	runCmd(app, app.Init())

	layout := app.computeLayout()

	// Double-click first file in Changed mode -> focuses preview.
	runCmd(app, sendMouse(app, layout.files.x+2, layout.files.y+1, tea.MouseButtonLeft))
	runCmd(app, sendMouse(app, layout.files.x+2, layout.files.y+1, tea.MouseButtonLeft))
	if app.focus != panePreview {
		t.Fatalf("expected double-click on changed file to focus panePreview, got %v", app.focus)
	}

	// Switch to Tree mode and double-click 'sub/' (row 0) -> descends into /proj/sub.
	sendKey(app, "2")
	runCmd(app, sendKey(app, "t"))
	runCmd(app, sendMouse(app, layout.files.x+2, layout.files.y+1, tea.MouseButtonLeft))
	runCmd(app, sendMouse(app, layout.files.x+2, layout.files.y+1, tea.MouseButtonLeft))
	if app.treeRelPath != "/proj/sub" {
		t.Fatalf("expected treeRelPath='/proj/sub' after double-click on dir, got %q", app.treeRelPath)
	}

	// Double-click '..' (row 0) -> returns to /proj.
	runCmd(app, sendMouse(app, layout.files.x+2, layout.files.y+1, tea.MouseButtonLeft))
	runCmd(app, sendMouse(app, layout.files.x+2, layout.files.y+1, tea.MouseButtonLeft))
	if app.treeRelPath != "/proj" {
		t.Fatalf("expected treeRelPath='/proj' after double-click on '..', got %q", app.treeRelPath)
	}
}

func TestMouseHoverWheelScroll(t *testing.T) {
	eng := newStubEngine()
	app := NewApp(eng, config.DefaultConfig(), testTargetDir())
	app.debounceDelay = 0
	app.Update(tea.WindowSizeMsg{Width: 120, Height: 24})
	runCmd(app, app.Init())
	runCmd(app, sendKey(app, "f"))

	// Populate tall preview content so viewport can scroll.
	var sb strings.Builder
	for i := 0; i < 60; i++ {
		sb.WriteString("line content with enough text to test scrolling in the viewport\n")
	}
	app.previewVP.SetContent(sb.String())
	app.previewVP.GotoTop()

	layout := app.computeLayout()

	// Focus is paneSnapshots; wheel down while hovering over Preview scrolls Preview without changing focus.
	sendMouse(app, layout.preview.x+4, layout.preview.y+4, tea.MouseButtonWheelDown)
	if app.focus != paneSnapshots {
		t.Fatalf("expected focus to stay paneSnapshots on hover scroll, got %v", app.focus)
	}
	if app.previewVP.YOffset == 0 {
		t.Fatalf("expected preview viewport to scroll down on wheel down")
	}
	sendMouse(app, layout.preview.x+4, layout.preview.y+4, tea.MouseButtonWheelUp)
	if app.previewVP.YOffset != 0 {
		t.Fatalf("expected preview viewport to scroll back to top, got YOffset=%d", app.previewVP.YOffset)
	}

	// Hover wheel down on Snapshots moves snapCursor.
	runCmd(app, sendMouse(app, layout.snapshots.x+2, layout.snapshots.y+2, tea.MouseButtonWheelDown))
	if app.snapCursor != 1 {
		t.Fatalf("expected snapCursor=1 after wheel down, got %d", app.snapCursor)
	}

	// Hover wheel down on Files moves fileCursor.
	runCmd(app, sendMouse(app, layout.files.x+2, layout.files.y+2, tea.MouseButtonWheelDown))
	if app.fileCursor != 1 {
		t.Fatalf("expected fileCursor=1 after wheel down, got %d", app.fileCursor)
	}
}

func TestMouseHistoryView(t *testing.T) {
	eng := newStubEngine()
	app := NewApp(eng, config.DefaultConfig(), testTargetDir())
	app.debounceDelay = 0
	app.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	runCmd(app, app.Init())

	sendKey(app, "2")
	runCmd(app, sendKey(app, "H"))
	if app.view != viewHistory {
		t.Fatalf("expected viewHistory")
	}

	layout := app.computeLayout()
	// Click 2nd version row (index 1).
	runCmd(app, sendMouse(app, layout.history.x+2, layout.history.y+1+1, tea.MouseButtonLeft))
	if app.historyCursor != 1 {
		t.Fatalf("expected historyCursor=1 after click, got %d", app.historyCursor)
	}

	// Wheel up returns to index 0.
	runCmd(app, sendMouse(app, layout.history.x+2, layout.history.y+2, tea.MouseButtonWheelUp))
	if app.historyCursor != 0 {
		t.Fatalf("expected historyCursor=0 after wheel up, got %d", app.historyCursor)
	}
}

func TestMouseTMSidebar(t *testing.T) {
	eng := newStubEngine()
	app := NewApp(eng, config.DefaultConfig(), testTargetDir())
	app.debounceDelay = 0
	app.SetTMSidebar("42", "test-sock")

	var emitted []string
	focusedRight := 0
	app.tmEmitFn = func(ctx context.Context, clientID, targetDir string) error {
		emitted = append(emitted, targetDir)
		return nil
	}
	app.tmFocusRightFn = func(tmuxSocket string) error {
		focusedRight++
		return nil
	}

	app.Update(tea.WindowSizeMsg{Width: 36, Height: 24})
	runCmd(app, app.loadSnapshotsCmd())
	// Show all snapshots (0=LIVE, 1=HEAD, 2=HEAD~1, 3=HEAD~2).
	runCmd(app, sendKey(app, "f"))

	layout := app.computeLayout()

	// Click row 2 (HEAD~1).
	runCmd(app, sendMouse(app, layout.tmTimeline.x+2, layout.tmTimeline.y+1+2, tea.MouseButtonLeft))
	if app.tmCursor != 2 {
		t.Fatalf("expected tmCursor=2, got %d", app.tmCursor)
	}
	if len(emitted) == 0 {
		t.Fatalf("expected tmEmitFn to be called on click")
	}

	// Second quick click on same row (double-click) focuses right Yazi pane.
	runCmd(app, sendMouse(app, layout.tmTimeline.x+2, layout.tmTimeline.y+1+2, tea.MouseButtonLeft))
	if focusedRight != 1 {
		t.Fatalf("expected tmFocusRightFn called once on double-click, got %d", focusedRight)
	}

	// Wheel up moves to index 1.
	runCmd(app, sendMouse(app, layout.tmTimeline.x+2, layout.tmTimeline.y+2, tea.MouseButtonWheelUp))
	if app.tmCursor != 1 {
		t.Fatalf("expected tmCursor=1 after wheel up, got %d", app.tmCursor)
	}
}

func TestMouseTMFollowCWDToggleButton(t *testing.T) {
	tmp := t.TempDir()
	liveProj := filepath.Join(tmp, "proj")
	snap1Proj := filepath.Join(tmp, ".zfs", "snapshot", "20261205_120000", "proj")
	for _, d := range []string{liveProj, snap1Proj} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	eng := newStubEngine()
	eng.snaps[0].SnapPath = snap1Proj
	tc := core.TargetContext{
		Dataset:    "tank/home",
		Mountpoint: tmp,
		RelPath:    "/proj",
		LivePath:   liveProj,
		IsDir:      true,
	}

	cwdFile := filepath.Join(tmp, "cwd.out")
	app := NewApp(eng, config.DefaultConfig(), tc)
	app.debounceDelay = 0
	app.SetCWDFile(cwdFile)
	app.SetTMSidebar("42", "test-sock")
	app.tmEmitFn = func(ctx context.Context, clientID, targetDir string) error { return nil }
	app.Update(tea.WindowSizeMsg{Width: 36, Height: 24})
	runCmd(app, app.loadSnapshotsCmd())

	// Default: [cd:off], cwdFile stays empty even after moving to HEAD and quitting.
	if app.tmFollowCWD {
		t.Fatalf("expected tmFollowCWD=false by default")
	}
	if !strings.Contains(app.View(), "[cd:off]") {
		t.Fatalf("expected [cd:off] button in TM header, got:\n%s", app.View())
	}
	runCmd(app, sendKey(app, "j"))
	data, _ := os.ReadFile(cwdFile)
	if len(data) != 0 {
		t.Fatalf("expected cwdFile empty when cd:off, got %q", string(data))
	}

	// Click [cd:off] button in header row (Y=0) -> switches to [cd:on] and writes snap1Proj.
	sendMouse(app, app.tmCDButtonStartX()+1, 0, tea.MouseButtonLeft)
	if !app.tmFollowCWD {
		t.Fatalf("expected tmFollowCWD=true after clicking button")
	}
	if !strings.Contains(app.View(), "[cd:on]") {
		t.Fatalf("expected [cd:on] button in TM header, got:\n%s", app.View())
	}
	data, err := os.ReadFile(cwdFile)
	if err != nil || string(data) != snap1Proj {
		t.Fatalf("expected cwdFile=%q when cd:on, got %q (err=%v)", snap1Proj, string(data), err)
	}

	// Click [cd:on] button again -> switches back to [cd:off] and clears cwdFile.
	sendMouse(app, app.tmCDButtonStartX()+1, 0, tea.MouseButtonLeft)
	if app.tmFollowCWD {
		t.Fatalf("expected tmFollowCWD=false after second click")
	}
	data, _ = os.ReadFile(cwdFile)
	if len(data) != 0 {
		t.Fatalf("expected cwdFile cleared when toggled back to cd:off, got %q", string(data))
	}
}

func TestMouseModals(t *testing.T) {
	eng := newStubEngine()
	app := NewApp(eng, config.DefaultConfig(), testTargetDir())
	app.debounceDelay = 0
	app.Update(tea.WindowSizeMsg{Width: 120, Height: 36})
	runCmd(app, app.Init())

	// 1. Help modal: wheel scroll & click outside closes.
	sendKey(app, "?")
	if app.activeModal != modalHelp {
		t.Fatalf("expected modalHelp")
	}
	sendMouse(app, 60, 18, tea.MouseButtonWheelDown)
	if app.helpModal.vp.YOffset == 0 {
		t.Fatalf("expected help modal viewport to scroll down on wheel")
	}
	sendMouse(app, 0, 0, tea.MouseButtonLeft)
	if app.activeModal != modalNone {
		t.Fatalf("expected help modal closed on outside click")
	}

	// 2. Commit modal: click outside closes.
	sendKey(app, "c")
	if app.activeModal != modalCommit {
		t.Fatalf("expected modalCommit")
	}
	sendMouse(app, 0, 0, tea.MouseButtonLeft)
	if app.activeModal != modalNone {
		t.Fatalf("expected commit modal closed on outside click")
	}

	// 3. Drop modal: click Cancel closes; reopen and click Destroy Snapshot destroys.
	sendKey(app, "D")
	if app.activeModal != modalDrop {
		t.Fatalf("expected modalDrop")
	}
	dropBox := app.renderDropModal()
	dbr := app.modalBoxRect(dropBox)
	btnY := dbr.y + 2 + 6 // snapLabel != "" -> offset 6
	sendMouse(app, dbr.x+4, btnY+1, tea.MouseButtonLeft)
	if app.activeModal != modalNone || len(eng.destroyedSnaps) != 0 {
		t.Fatalf("expected Cancel button click to close drop modal safely")
	}

	sendKey(app, "D")
	dropBox = app.renderDropModal()
	dbr = app.modalBoxRect(dropBox)
	cancelW := lipgloss.Width(modalButtonStyle.Render("Cancel"))
	confirmX := dbr.x + 3 + cancelW + 2 + 2
	runCmd(app, sendMouse(app, confirmX, btnY+1, tea.MouseButtonLeft))
	if app.activeModal != modalNone || len(eng.destroyedSnaps) != 1 {
		t.Fatalf("expected Destroy Snapshot button click to destroy snapshot, got modal=%v destroyed=%v", app.activeModal, eng.destroyedSnaps)
	}

	// 4. Restore modal: click Mode, Auto-snapshot, Use sudo, Dry-Run, Cancel.
	sendKey(app, "r")
	if app.activeModal != modalRestore {
		t.Fatalf("expected modalRestore")
	}
	rBox := app.renderRestoreModal()
	rbr := app.modalBoxRect(rBox)
	contentX := rbr.x + 3
	contentY := rbr.y + 2

	// Toggle Mode (Soft -> Hard).
	sendMouse(app, contentX+2, contentY+4, tea.MouseButtonLeft)
	if app.restoreModal.opts.Mode != core.RestoreHard {
		t.Fatalf("expected RestoreHard after clicking Mode row")
	}
	// Toggle Auto-snapshot (On -> Off).
	sendMouse(app, contentX+2, contentY+5, tea.MouseButtonLeft)
	if app.restoreModal.opts.AutoSnapshotBefore {
		t.Fatalf("expected AutoSnapshotBefore=false after clicking Auto-snapshot row")
	}
	// Toggle Use sudo (Off -> On).
	sendMouse(app, contentX+2, contentY+6, tea.MouseButtonLeft)
	if !app.restoreModal.opts.UseSudo {
		t.Fatalf("expected UseSudo=true after clicking Use sudo row")
	}
	// Click Dry-Run Preview button.
	runCmd(app, sendMouse(app, contentX+2, contentY+9, tea.MouseButtonLeft))
	if eng.lastDryRunOpts == nil || !eng.lastDryRunOpts.DryRun {
		t.Fatalf("expected DryRunRestore to run after clicking Dry-Run button")
	}
	// Click outside closes modal.
	sendMouse(app, 0, 0, tea.MouseButtonLeft)
	if app.activeModal != modalNone {
		t.Fatalf("expected restore modal closed on outside click")
	}
}
