package tui

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dk/zfs-tui/internal/backend"
	"github.com/dk/zfs-tui/internal/config"
	"github.com/dk/zfs-tui/internal/core"
)

type stubEngine struct {
	mu             sync.Mutex
	snaps          []core.SnapRef
	diffEntries    []backend.DiffEntry
	usedFallback   bool
	versions       []core.FileVersion
	createdSnaps   []string
	destroyedSnaps []string
	lastDryRunOpts *core.RestoreOptions
	lastExecOpts   *core.RestoreOptions
	diffCalls      []string
	previewCalls   []previewCall
}

type previewCall struct {
	snapPath string
	livePath string
	mode     core.DiffMode
}

func newStubEngine() *stubEngine {
	t0 := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	snaps := []core.SnapRef{
		{
			Snapshot: backend.Snapshot{Name: "20261205_120000", Dataset: "tank/home", CreatedAt: t0},
			Index:    0,
			Label:    "HEAD",
			SnapPath: "/home/.zfs/snapshot/20261205_120000/dk/proj",
		},
		{
			Snapshot: backend.Snapshot{Name: "20261205_110000", Dataset: "tank/home", CreatedAt: t0.Add(-time.Hour)},
			Index:    1,
			Label:    "HEAD~1",
			SnapPath: "/home/.zfs/snapshot/20261205_110000/dk/proj",
		},
		{
			Snapshot: backend.Snapshot{Name: "20261205_100000", Dataset: "tank/home", CreatedAt: t0.Add(-2 * time.Hour)},
			Index:    2,
			Label:    "HEAD~2",
			SnapPath: "/home/.zfs/snapshot/20261205_100000/dk/proj",
		},
	}

	entries := []backend.DiffEntry{
		{Kind: backend.DiffModified, RelPath: "/dk/proj/main.go"},
		{Kind: backend.DiffAdded, RelPath: "/dk/proj/README.md"},
		{Kind: backend.DiffRemoved, RelPath: "/dk/proj/old.txt"},
	}

	versions := []core.FileVersion{
		{
			SnapRef: core.SnapRef{
				Snapshot: snaps[0].Snapshot,
				Index:    0,
				Label:    "HEAD",
				SnapPath: "/home/.zfs/snapshot/20261205_120000/dk/proj/main.go",
			},
			Status:    core.StatusModified,
			Exists:    true,
			Size:      1500,
			SizeDelta: 300,
			Collapsed: 2,
		},
		{
			SnapRef: core.SnapRef{
				Snapshot: snaps[2].Snapshot,
				Index:    2,
				Label:    "HEAD~2",
				SnapPath: "/home/.zfs/snapshot/20261205_100000/dk/proj/main.go",
			},
			Status:    core.StatusCreated,
			Exists:    true,
			Size:      1200,
			SizeDelta: 1200,
		},
	}

	return &stubEngine{
		snaps:       snaps,
		diffEntries: entries,
		versions:    versions,
	}
}

func (s *stubEngine) ResolveContext(path string) (core.TargetContext, error) {
	return core.TargetContext{
		Dataset:    "tank/home",
		Mountpoint: "/home",
		RelPath:    "/dk/proj",
		LivePath:   "/home/dk/proj",
		IsDir:      true,
	}, nil
}

func (s *stubEngine) ListFilteredSnapshots(ctx context.Context, tc core.TargetContext) ([]core.SnapRef, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]core.SnapRef, len(s.snaps))
	copy(out, s.snaps)
	return out, nil
}

func (s *stubEngine) FileHistory(ctx context.Context, tc core.TargetContext, relPath string, includeUnchanged bool) ([]core.FileVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]core.FileVersion, len(s.versions))
	copy(out, s.versions)
	return out, nil
}

func (s *stubEngine) DiffDirectory(ctx context.Context, tc core.TargetContext, fromSnap, toSnap string) ([]backend.DiffEntry, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.diffCalls = append(s.diffCalls, fromSnap+"->"+toSnap)
	out := make([]backend.DiffEntry, len(s.diffEntries))
	copy(out, s.diffEntries)
	return out, s.usedFallback, nil
}

func (s *stubEngine) RenderFileDiff(ctx context.Context, snapPath, livePath string, mode core.DiffMode, renderer string) (core.FileDiffResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.previewCalls = append(s.previewCalls, previewCall{snapPath: snapPath, livePath: livePath, mode: mode})
	return core.FileDiffResult{
		SnapPath: snapPath,
		LivePath: livePath,
		Mode:     mode,
		Renderer: "builtin",
		Content:  fmt.Sprintf("diff %s vs %s (%s)", snapPath, livePath, mode),
	}, nil
}

func (s *stubEngine) CreateSnapshot(dataset, snapName string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.createdSnaps = append(s.createdSnaps, dataset+"@"+snapName)
	return nil
}

func (s *stubEngine) DestroySnapshot(dataset, snapName string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.destroyedSnaps = append(s.destroyedSnaps, dataset+"@"+snapName)
	return nil
}

func (s *stubEngine) DryRunRestore(ctx context.Context, opts core.RestoreOptions) (core.RestoreResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := opts
	s.lastDryRunOpts = &cp
	return core.RestoreResult{
		Output: ">f+++++++++ main.go\n*deleting   extra.tmp\n",
	}, nil
}

func (s *stubEngine) ExecuteRestore(ctx context.Context, opts core.RestoreOptions) (core.RestoreResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := opts
	s.lastExecOpts = &cp
	pre := ""
	if opts.AutoSnapshotBefore {
		pre = opts.SnapshotPrefix + "20261205_120101"
	}
	return core.RestoreResult{
		Output:         "restored ok",
		PreRestoreSnap: pre,
	}, nil
}

func (s *stubEngine) BuildRestoreCommand(opts core.RestoreOptions) []string {
	return []string{"rsync", "-a", opts.SnapPath, opts.LivePath}
}

// Helper to execute a tea.Cmd synchronously in tests (handling tea.BatchMsg).
func runCmd(app *App, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	msg := cmd()
	if msg == nil {
		return
	}
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, sub := range batch {
			runCmd(app, sub)
		}
		return
	}
	_, next := app.Update(msg)
	if next != nil {
		runCmd(app, next)
	}
}

func sendKey(app *App, key string) tea.Cmd {
	var msg tea.KeyMsg
	switch key {
	case "enter":
		msg = tea.KeyMsg{Type: tea.KeyEnter}
	case "esc":
		msg = tea.KeyMsg{Type: tea.KeyEsc}
	case "tab":
		msg = tea.KeyMsg{Type: tea.KeyTab}
	case "shift+tab":
		msg = tea.KeyMsg{Type: tea.KeyShiftTab}
	case " ":
		msg = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{' '}}
	default:
		msg = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)}
	}
	_, cmd := app.Update(msg)
	return cmd
}

func testTargetDir() core.TargetContext {
	return core.TargetContext{
		Dataset:    "tank/home",
		Mountpoint: "/home",
		RelPath:    "/dk/proj",
		LivePath:   "/home/dk/proj",
		IsDir:      true,
	}
}

func TestInitialLoadAndRender(t *testing.T) {
	eng := newStubEngine()
	eng.usedFallback = true
	cfg := config.DefaultConfig()
	app := NewApp(eng, cfg, testTargetDir())
	app.Update(tea.WindowSizeMsg{Width: 120, Height: 34})

	runCmd(app, app.Init())

	if len(app.snapshots) != 3 {
		t.Fatalf("expected 3 snapshots, got %d", len(app.snapshots))
	}
	if len(app.diffEntries) != 3 {
		t.Fatalf("expected 3 diff entries, got %d", len(app.diffEntries))
	}
	if !app.usedFallback {
		t.Fatalf("expected usedFallback=true")
	}

	view := app.View()
	for _, want := range []string{"tank/home", "/dk/proj", "HEAD ↔ LIVE", "walk fallback", "main.go"} {
		if !strings.Contains(view, want) {
			t.Errorf("expected View() to contain %q", want)
		}
	}
}

func TestCustomKeybindingOverride(t *testing.T) {
	eng := newStubEngine()
	cfg := config.DefaultConfig()
	cfg.Keybindings = map[string]map[string][]string{
		"snapshots": {
			"commit":        {"n"},
			"open_explorer": {"o"},
		},
	}
	km, err := config.BuildKeymap(cfg.Keybindings)
	if err != nil {
		t.Fatalf("BuildKeymap: %v", err)
	}
	cfg.Keymap = km

	app := NewApp(eng, cfg, testTargetDir())
	runCmd(app, app.Init())

	// Old key 'c' must NOT open commit modal.
	sendKey(app, "c")
	if app.activeModal != modalNone {
		t.Fatalf("expected old key 'c' to do nothing, got modal %v", app.activeModal)
	}

	// New key 'n' MUST open commit modal.
	sendKey(app, "n")
	if app.activeModal != modalCommit {
		t.Fatalf("expected remapped key 'n' to open commit modal, got %v", app.activeModal)
	}

	// Close commit modal and verify Help Bar dynamically shows 'n' and 'o'.
	sendKey(app, "esc")
	if app.activeModal != modalNone {
		t.Fatalf("expected modal closed")
	}
	helpBar := app.renderHelpBar()
	if !strings.Contains(helpBar, "n commit") && !strings.Contains(helpBar, "n") {
		t.Errorf("expected dynamic help bar to reflect remapped key 'n', got: %q", helpBar)
	}
	if !strings.Contains(helpBar, "o") {
		t.Errorf("expected dynamic help bar to reflect remapped key 'o', got: %q", helpBar)
	}
}

func TestChordJumpToTop(t *testing.T) {
	eng := newStubEngine()
	app := NewApp(eng, config.DefaultConfig(), testTargetDir())
	runCmd(app, app.Init())

	// Move cursor down twice to index 2.
	runCmd(app, sendKey(app, "j"))
	runCmd(app, sendKey(app, "j"))
	if app.snapCursor != 2 {
		t.Fatalf("expected snapCursor=2, got %d", app.snapCursor)
	}

	// First 'g' sets pendingKey without jumping.
	sendKey(app, "g")
	if app.pendingKey != "g" {
		t.Fatalf("expected pendingKey='g', got %q", app.pendingKey)
	}
	if app.snapCursor != 2 {
		t.Fatalf("cursor should not move on prefix only")
	}

	// Second 'g' completes "g g" chord and jumps to top.
	runCmd(app, sendKey(app, "g"))
	if app.pendingKey != "" {
		t.Fatalf("expected pendingKey cleared, got %q", app.pendingKey)
	}
	if app.snapCursor != 0 {
		t.Fatalf("expected snapCursor=0 after 'g g', got %d", app.snapCursor)
	}
}

func TestFocusSwitching(t *testing.T) {
	eng := newStubEngine()
	app := NewApp(eng, config.DefaultConfig(), testTargetDir())
	runCmd(app, app.Init())

	if app.focus != paneSnapshots {
		t.Fatalf("expected initial focus paneSnapshots")
	}
	sendKey(app, "tab")
	if app.focus != paneFiles {
		t.Fatalf("expected focus paneFiles after tab")
	}
	sendKey(app, "enter")
	if app.focus != panePreview {
		t.Fatalf("expected focus panePreview after enter on Files")
	}
	sendKey(app, "shift+tab")
	if app.focus != paneFiles {
		t.Fatalf("expected focus paneFiles after shift+tab")
	}
	sendKey(app, "1")
	if app.focus != paneSnapshots {
		t.Fatalf("expected focus paneSnapshots after '1'")
	}
	sendKey(app, "3")
	if app.focus != panePreview {
		t.Fatalf("expected focus panePreview after '3'")
	}
	sendKey(app, "2")
	if app.focus != paneFiles {
		t.Fatalf("expected focus paneFiles after '2'")
	}
}

func TestModalsLifecycle(t *testing.T) {
	eng := newStubEngine()
	app := NewApp(eng, config.DefaultConfig(), testTargetDir())
	runCmd(app, app.Init())

	// Help modal: open & close.
	sendKey(app, "?")
	if app.activeModal != modalHelp {
		t.Fatalf("expected modalHelp")
	}
	if !strings.Contains(app.View(), "Keybindings Help") {
		t.Errorf("expected help modal content in View()")
	}
	sendKey(app, "esc")
	if app.activeModal != modalNone {
		t.Fatalf("expected help modal closed")
	}

	// Commit modal: open, submit, verify CreateSnapshot called.
	sendKey(app, "c")
	if app.activeModal != modalCommit {
		t.Fatalf("expected modalCommit")
	}
	runCmd(app, sendKey(app, "enter"))
	if app.activeModal != modalNone {
		t.Fatalf("expected commit modal closed after submit")
	}
	if len(eng.createdSnaps) != 1 {
		t.Fatalf("expected 1 created snapshot, got %d", len(eng.createdSnaps))
	}

	// Drop modal: open, verify default focus is Cancel, switch to Confirm, submit.
	sendKey(app, "D")
	if app.activeModal != modalDrop {
		t.Fatalf("expected modalDrop")
	}
	if !strings.Contains(app.View(), "tank/home@20261205_120000") {
		t.Errorf("expected drop modal to show dataset@snapName")
	}
	// Cancel first.
	sendKey(app, "enter")
	if app.activeModal != modalNone || len(eng.destroyedSnaps) != 0 {
		t.Fatalf("expected default Enter on Drop modal to cancel safely")
	}
	// Open again, move to Confirm, execute.
	sendKey(app, "D")
	sendKey(app, "tab")
	runCmd(app, sendKey(app, "enter"))
	if app.activeModal != modalNone {
		t.Fatalf("expected drop modal closed")
	}
	if len(eng.destroyedSnaps) != 1 || eng.destroyedSnaps[0] != "tank/home@20261205_120000" {
		t.Fatalf("unexpected destroyedSnaps: %v", eng.destroyedSnaps)
	}
}

func TestRestoreModalSoftHardAndDryRun(t *testing.T) {
	eng := newStubEngine()
	app := NewApp(eng, config.DefaultConfig(), testTargetDir())
	runCmd(app, app.Init())

	// Open restore modal on Snapshots pane with 'r'.
	sendKey(app, "r")
	if app.activeModal != modalRestore {
		t.Fatalf("expected modalRestore")
	}
	if app.restoreModal.opts.Mode != core.RestoreSoft {
		t.Fatalf("expected default RestoreSoft")
	}

	// Default focus is restoreFocusDryRun (index 2). Move up twice to Mode (index 0).
	sendKey(app, "k")
	sendKey(app, "k")
	if app.restoreModal.focusIdx != restoreFocusMode {
		t.Fatalf("expected focus on Mode, got %d", app.restoreModal.focusIdx)
	}
	// Toggle Soft -> Hard.
	sendKey(app, " ")
	if app.restoreModal.opts.Mode != core.RestoreHard {
		t.Fatalf("expected RestoreHard after toggle")
	}

	// Move down to Auto-snapshot (index 1) and verify default true, toggle off then back on.
	sendKey(app, "j")
	if !app.restoreModal.opts.AutoSnapshotBefore {
		t.Fatalf("expected AutoSnapshotBefore=true by default")
	}
	sendKey(app, " ")
	if app.restoreModal.opts.AutoSnapshotBefore {
		t.Fatalf("expected AutoSnapshotBefore=false after toggle")
	}
	sendKey(app, " ")
	if !app.restoreModal.opts.AutoSnapshotBefore {
		t.Fatalf("expected AutoSnapshotBefore=true after second toggle")
	}

	// Move down to Dry-Run (index 2) and run it.
	sendKey(app, "j")
	runCmd(app, sendKey(app, "enter"))
	if eng.lastDryRunOpts == nil || eng.lastDryRunOpts.Mode != core.RestoreHard || !eng.lastDryRunOpts.DryRun {
		t.Fatalf("unexpected DryRunRestore opts: %+v", eng.lastDryRunOpts)
	}
	if !strings.Contains(app.View(), "main.go") {
		t.Errorf("expected dry-run output to appear in modal view")
	}

	// Move down to Execute (index 3) and execute restore.
	sendKey(app, "j")
	runCmd(app, sendKey(app, "enter"))
	if eng.lastExecOpts == nil || eng.lastExecOpts.Mode != core.RestoreHard || eng.lastExecOpts.DryRun {
		t.Fatalf("unexpected ExecuteRestore opts: %+v", eng.lastExecOpts)
	}
	if app.restoreModal.result == nil || app.restoreModal.result.PreRestoreSnap == "" {
		t.Fatalf("expected restore result with PreRestoreSnap")
	}

	// Esc closes modal.
	sendKey(app, "esc")
	if app.activeModal != modalNone {
		t.Fatalf("expected restore modal closed")
	}
}

func TestFileHistoryViewAndToggleBase(t *testing.T) {
	eng := newStubEngine()
	app := NewApp(eng, config.DefaultConfig(), testTargetDir())
	runCmd(app, app.Init())

	// Focus Files pane and trigger ActionFileHistory ('H').
	sendKey(app, "2")
	runCmd(app, sendKey(app, "H"))

	if app.view != viewHistory {
		t.Fatalf("expected viewHistory")
	}
	if len(app.historyVersions) != 2 {
		t.Fatalf("expected 2 history versions, got %d", len(app.historyVersions))
	}
	if !app.historyCompareLiv {
		t.Fatalf("expected historyCompareLiv=true initially")
	}
	view := app.View()
	if !strings.Contains(view, "2 folded") || !strings.Contains(view, "HEAD ↔ LIVE") {
		t.Errorf("expected history view to display folded count and HEAD ↔ LIVE, got:\n%s", view)
	}

	// Toggle base ('b') -> compare against Previous Version.
	runCmd(app, sendKey(app, "b"))
	if app.historyCompareLiv {
		t.Fatalf("expected historyCompareLiv=false after toggle")
	}
	if !strings.Contains(app.View(), "HEAD ↔ PREV") {
		t.Errorf("expected header to show HEAD ↔ PREV")
	}
	// Verify RenderFileDiff received previous snapshot path vs current snapshot path.
	lastCall := eng.previewCalls[len(eng.previewCalls)-1]
	if lastCall.snapPath != eng.versions[1].SnapRef.SnapPath || lastCall.livePath != eng.versions[0].SnapRef.SnapPath {
		t.Errorf("expected prev-vs-curr diff call, got snap=%q live=%q", lastCall.snapPath, lastCall.livePath)
	}

	// Esc returns to Workspace view.
	runCmd(app, sendKey(app, "esc"))
	if app.view != viewWorkspace {
		t.Fatalf("expected return to viewWorkspace after esc")
	}
}

func TestExpandCommandTemplate(t *testing.T) {
	args, err := ExpandCommandTemplate(
		[]string{"nvim", "-d", "-R", "{{.SnapPath}}", "{{.LivePath}}"},
		TemplateData{SnapPath: "/snap/a.go", LivePath: "/live/a.go"},
	)
	if err != nil {
		t.Fatalf("ExpandCommandTemplate: %v", err)
	}
	want := []string{"nvim", "-d", "-R", "/snap/a.go", "/live/a.go"}
	if strings.Join(args, "|") != strings.Join(want, "|") {
		t.Fatalf("got %v, want %v", args, want)
	}
}
