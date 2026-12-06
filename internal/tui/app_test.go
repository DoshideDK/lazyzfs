package tui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/DoshideDK/lazyzfs/internal/backend"
	"github.com/DoshideDK/lazyzfs/internal/config"
	"github.com/DoshideDK/lazyzfs/internal/core"
	"github.com/DoshideDK/lazyzfs/internal/tm"
)

type stubEngine struct {
	mu             sync.Mutex
	snaps          []core.SnapRef
	diffEntries    []backend.DiffEntry
	usedFallback   bool
	versions       []core.FileVersion
	createdSnaps   []string
	destroyedSnaps []string
	createErr      error
	destroyErr     error
	lastDryRunOpts *core.RestoreOptions
	lastExecOpts   *core.RestoreOptions
	diffCalls      []string
	previewCalls   []previewCall
	resolveFn      func(path string) (core.TargetContext, error)
	listSnapsFn    func(tc core.TargetContext) ([]core.SnapRef, error)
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
	if s.resolveFn != nil {
		return s.resolveFn(path)
	}
	return core.TargetContext{
		Dataset:    "tank/home",
		Mountpoint: "/home",
		RelPath:    "/dk/proj",
		LivePath:   "/home/dk/proj",
		IsDir:      true,
	}, nil
}

func (s *stubEngine) ListFilteredSnapshots(ctx context.Context, tc core.TargetContext) ([]core.SnapRef, error) {
	if s.listSnapsFn != nil {
		return s.listSnapsFn(tc)
	}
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
	if s.createErr != nil {
		return s.createErr
	}
	s.createdSnaps = append(s.createdSnaps, dataset+"@"+snapName)
	return nil
}

func (s *stubEngine) DestroySnapshot(dataset, snapName string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.destroyErr != nil {
		return s.destroyErr
	}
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
	return core.BuildRestoreCommand(opts)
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

	// Toggle off default changed-only dedup so all 3 stub snapshots are visible.
	runCmd(app, sendKey(app, "f"))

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

	// Default focus is restoreFocusDryRun (index 3). Move up three times to Mode (index 0).
	sendKey(app, "k")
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

	// Move down past UseSudo (index 2) to Dry-Run (index 3) and run it.
	sendKey(app, "j")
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

func TestFileTreeModeBrowsing(t *testing.T) {
	tmp := t.TempDir()
	snapName := "20261205_120000"
	snapProjDir := filepath.Join(tmp, ".zfs", "snapshot", snapName, "proj")
	subDir := filepath.Join(snapProjDir, "sub")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatalf("mkdir snap subdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(snapProjDir, "b.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("write b.go: %v", err)
	}
	if err := os.WriteFile(filepath.Join(snapProjDir, "a.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatalf("write a.txt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(subDir, "nested.txt"), []byte("nested\n"), 0o644); err != nil {
		t.Fatalf("write nested.txt: %v", err)
	}

	eng := newStubEngine()
	eng.snaps = []core.SnapRef{
		{
			Snapshot: backend.Snapshot{Name: snapName, Dataset: "tank/home", CreatedAt: time.Now()},
			Index:    0,
			Label:    "HEAD",
			SnapPath: snapProjDir,
		},
	}
	tc := core.TargetContext{
		Dataset:    "tank/home",
		Mountpoint: tmp,
		RelPath:    "/proj",
		LivePath:   filepath.Join(tmp, "proj"),
		IsDir:      true,
	}

	app := NewApp(eng, config.DefaultConfig(), tc)
	app.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	runCmd(app, app.Init())

	// Initially in Changed mode.
	if app.fileTreeMode {
		t.Fatalf("expected fileTreeMode=false initially")
	}
	if !strings.Contains(app.View(), "Files [Changed]") {
		t.Errorf("expected Files [Changed] header in initial view")
	}

	// Focus Files pane and toggle Tree mode ('t').
	sendKey(app, "2")
	runCmd(app, sendKey(app, "t"))

	if !app.fileTreeMode {
		t.Fatalf("expected fileTreeMode=true after 't'")
	}
	if !strings.Contains(app.View(), "Files [Tree: /proj]") {
		t.Errorf("expected Files [Tree: /proj] header, got:\n%s", app.View())
	}

	// Verify dirs first, then files alphabetically: sub/, a.txt, b.go (no '..' at tc.RelPath).
	entries := app.visibleTreeEntries()
	if len(entries) != 3 {
		t.Fatalf("expected 3 tree entries, got %d: %+v", len(entries), entries)
	}
	if !entries[0].IsDir || entries[0].Name != "sub" {
		t.Fatalf("expected first entry to be dir 'sub', got %+v", entries[0])
	}
	if entries[1].IsDir || entries[1].Name != "a.txt" {
		t.Fatalf("expected second entry to be file 'a.txt', got %+v", entries[1])
	}
	if entries[2].IsDir || entries[2].Name != "b.go" {
		t.Fatalf("expected third entry to be file 'b.go', got %+v", entries[2])
	}

	// Move cursor onto file 'a.txt' and verify preview loads for it.
	prevCallsBefore := len(eng.previewCalls)
	runCmd(app, sendKey(app, "j"))
	if len(eng.previewCalls) <= prevCallsBefore {
		t.Fatalf("expected RenderFileDiff to be called when moving onto a file in Tree mode")
	}
	lastPreview := eng.previewCalls[len(eng.previewCalls)-1]
	if lastPreview.snapPath != filepath.Join(snapProjDir, "a.txt") {
		t.Errorf("unexpected preview snapPath: %q", lastPreview.snapPath)
	}

	// Move back up to 'sub' and press Enter to descend.
	runCmd(app, sendKey(app, "k"))
	runCmd(app, sendKey(app, "enter"))
	if app.treeRelPath != "/proj/sub" {
		t.Fatalf("expected treeRelPath='/proj/sub', got %q", app.treeRelPath)
	}
	if app.focus != paneFiles {
		t.Fatalf("expected focus to stay on paneFiles when descending into dir")
	}
	if !strings.Contains(app.View(), "Files [Tree: /proj/sub]") {
		t.Errorf("expected header Files [Tree: /proj/sub]")
	}

	subEntries := app.visibleTreeEntries()
	if len(subEntries) != 2 || !subEntries[0].IsParent || subEntries[0].Name != ".." || subEntries[1].Name != "nested.txt" {
		t.Fatalf("unexpected subdir entries: %+v", subEntries)
	}

	// Select nested.txt and test Restore modal opens for it, then Enter focuses Preview.
	runCmd(app, sendKey(app, "j"))
	sendKey(app, "r")
	if app.activeModal != modalRestore || app.restoreModal.targetLabel != "/proj/sub/nested.txt" {
		t.Fatalf("expected restore modal for /proj/sub/nested.txt, got modal=%v target=%q", app.activeModal, app.restoreModal.targetLabel)
	}
	sendKey(app, "esc")
	sendKey(app, "enter")
	if app.focus != panePreview {
		t.Fatalf("expected Enter on file in Tree mode to focus panePreview")
	}

	// Return to Files pane, select '..', and press Enter to go back up.
	sendKey(app, "2")
	runCmd(app, sendKey(app, "k"))
	runCmd(app, sendKey(app, "enter"))
	if app.treeRelPath != "/proj" {
		t.Fatalf("expected treeRelPath='/proj' after '..', got %q", app.treeRelPath)
	}

	// Toggle back to Changed mode.
	runCmd(app, sendKey(app, "t"))
	if app.fileTreeMode {
		t.Fatalf("expected fileTreeMode=false after second 't'")
	}
	if !strings.Contains(app.View(), "Files [Changed]") {
		t.Errorf("expected Files [Changed] header after toggling back")
	}
}

func TestRestoreModalUseSudo(t *testing.T) {
	eng := newStubEngine()
	app := NewApp(eng, config.DefaultConfig(), testTargetDir())
	runCmd(app, app.Init())

	sendKey(app, "r")
	if app.activeModal != modalRestore {
		t.Fatalf("expected modalRestore")
	}
	if app.restoreModal.opts.UseSudo {
		t.Fatalf("expected UseSudo=false by default")
	}

	// Toggle UseSudo via 'u' shortcut.
	sendKey(app, "u")
	if !app.restoreModal.opts.UseSudo {
		t.Fatalf("expected UseSudo=true after pressing 'u'")
	}
	if !strings.Contains(app.View(), "interactive sudo TTY") {
		t.Errorf("expected modal view to show sudo enabled state")
	}

	cmdArgs := eng.BuildRestoreCommand(app.restoreModal.opts)
	if len(cmdArgs) == 0 || cmdArgs[0] != "sudo" {
		t.Fatalf("expected BuildRestoreCommand to start with 'sudo', got %v", cmdArgs)
	}

	// Toggle back off via 'u'.
	sendKey(app, "u")
	if app.restoreModal.opts.UseSudo {
		t.Fatalf("expected UseSudo=false after second 'u'")
	}
	cmdArgsNoSudo := eng.BuildRestoreCommand(app.restoreModal.opts)
	if len(cmdArgsNoSudo) == 0 || cmdArgsNoSudo[0] != "rsync" {
		t.Fatalf("expected BuildRestoreCommand to start with 'rsync' without sudo, got %v", cmdArgsNoSudo)
	}
}

func TestCommitAndDropPermissionDeniedSudoPrompt(t *testing.T) {
	eng := newStubEngine()
	eng.createErr = fmt.Errorf("cannot create snapshot: permission denied")
	eng.destroyErr = fmt.Errorf("cannot destroy snapshot: operation not permitted")

	app := NewApp(eng, config.DefaultConfig(), testTargetDir())
	runCmd(app, app.Init())

	// Commit permission denied -> pendingSudo populated and zfs allow hint shown.
	sendKey(app, "c")
	runCmd(app, sendKey(app, "enter"))
	if app.activeModal != modalCommit {
		t.Fatalf("expected commit modal to stay open on permission error")
	}
	if app.commitModal.pendingSudo == nil {
		t.Fatalf("expected commitModal.pendingSudo to be set")
	}
	if !strings.HasPrefix(app.commitModal.pendingSudo.description, "sudo zfs snapshot tank/home@") {
		t.Errorf("unexpected pendingSudo description: %q", app.commitModal.pendingSudo.description)
	}
	commitView := app.View()
	if !strings.Contains(commitView, "zfs allow") || !strings.Contains(commitView, "press [s]") {
		t.Errorf("expected commit modal to show sudo retry prompt and zfs allow hint, got:\n%s", commitView)
	}
	sendKey(app, "esc")

	// Drop permission denied -> pendingSudo populated and zfs allow hint shown.
	sendKey(app, "D")
	sendKey(app, "tab")
	runCmd(app, sendKey(app, "enter"))
	if app.activeModal != modalDrop {
		t.Fatalf("expected drop modal to stay open on permission error")
	}
	if app.dropModal.pendingSudo == nil {
		t.Fatalf("expected dropModal.pendingSudo to be set")
	}
	if app.dropModal.pendingSudo.description != "sudo zfs destroy tank/home@20261205_120000" {
		t.Errorf("unexpected drop pendingSudo description: %q", app.dropModal.pendingSudo.description)
	}
	dropView := app.View()
	if !strings.Contains(dropView, "zfs allow") || !strings.Contains(dropView, "press [s]") {
		t.Errorf("expected drop modal to show sudo retry prompt and zfs allow hint, got:\n%s", dropView)
	}
}

func TestSetCWDFileOnQuit(t *testing.T) {
	eng := newStubEngine()
	app := NewApp(eng, config.DefaultConfig(), testTargetDir())
	cwdFile := filepath.Join(t.TempDir(), "cwd.out")
	app.SetCWDFile(cwdFile)
	runCmd(app, app.Init())

	// Quit cleanly via 'q' (ActionQuit).
	sendKey(app, "q")

	data, err := os.ReadFile(cwdFile)
	if err != nil {
		t.Fatalf("expected cwdFile to be written on quit: %v", err)
	}
	want := "/home/.zfs/snapshot/20261205_120000/dk/proj"
	if string(data) != want {
		t.Fatalf("cwdFile content = %q, want %q", string(data), want)
	}

	// Fallback to tc.LivePath when no snapshots exist.
	engEmpty := newStubEngine()
	engEmpty.snaps = nil
	appEmpty := NewApp(engEmpty, config.DefaultConfig(), testTargetDir())
	cwdFile2 := filepath.Join(t.TempDir(), "cwd_empty.out")
	appEmpty.SetCWDFile(cwdFile2)
	runCmd(appEmpty, appEmpty.Init())

	sendKey(appEmpty, "q")
	data2, err := os.ReadFile(cwdFile2)
	if err != nil {
		t.Fatalf("expected cwdFile2 to be written on quit: %v", err)
	}
	if string(data2) != "/home/dk/proj" {
		t.Fatalf("cwdFile2 content = %q, want %q", string(data2), "/home/dk/proj")
	}
}

func TestNonBlockingChangedOnlyAndDiffCache(t *testing.T) {
	eng := newStubEngine()
	app := NewApp(eng, config.DefaultConfig(), testTargetDir())
	app.debounceDelay = 0

	// Step 1: Load snapshots only (do not run background changed-only cmd yet).
	snapsMsg := app.Init()()
	_, nextCmd := app.Update(snapsMsg)

	// Non-blocking: all 3 snapshots should already be visible while changedLoading is true!
	if !app.changedLoading {
		t.Fatalf("expected changedLoading=true while background filter is pending")
	}
	if got := len(app.visibleSnapshots()); got != 3 {
		t.Fatalf("expected all 3 snapshots visible immediately before filter completes, got %d", got)
	}
	if !strings.Contains(app.View(), "filtering") {
		t.Errorf("expected Snapshots pane title to indicate filtering in progress")
	}

	// Step 2: Finish initial batch (both HEAD diff and changed-only filter).
	runCmd(app, nextCmd)
	if app.changedLoading {
		t.Fatalf("expected changedLoading=false after batch completes")
	}
	if got := len(app.visibleSnapshots()); got != 2 {
		t.Fatalf("expected 2 changed snapshots after filter completes, got %d", got)
	}
	if len(eng.diffCalls) != 1 {
		t.Fatalf("expected exactly 1 DiffDirectory call on initial load (preserved HEAD selection), got %d: %v", len(eng.diffCalls), eng.diffCalls)
	}

	// Step 3: Move down to HEAD~2 (1 new diff call), then move back up to HEAD (must hit cache -> 0 new diff calls).
	runCmd(app, sendKey(app, "j"))
	if len(eng.diffCalls) != 2 {
		t.Fatalf("expected 2 diffCalls after moving to HEAD~2, got %d", len(eng.diffCalls))
	}
	runCmd(app, sendKey(app, "k"))
	if len(eng.diffCalls) != 2 {
		t.Fatalf("expected cache hit on returning to HEAD (still 2 diffCalls), got %d", len(eng.diffCalls))
	}

	// Step 4: Refresh ('R') clears caches and triggers a fresh DiffDirectory call.
	runCmd(app, sendKey(app, "R"))
	if len(eng.diffCalls) != 3 {
		t.Fatalf("expected cache cleared on refresh (3 diffCalls), got %d", len(eng.diffCalls))
	}
}

func TestTMSidebarBidirectionalSyncAndFocus(t *testing.T) {
	tmp := t.TempDir()
	liveProj := filepath.Join(tmp, "proj")
	snap1Proj := filepath.Join(tmp, ".zfs", "snapshot", "20261205_120000", "proj")
	snap2Proj := filepath.Join(tmp, ".zfs", "snapshot", "20261205_100000", "proj")
	for _, d := range []string{liveProj, snap1Proj, snap2Proj} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	eng := newStubEngine()
	eng.snaps[0].SnapPath = snap1Proj
	eng.snaps[2].SnapPath = snap2Proj

	tc := core.TargetContext{
		Dataset:    "tank/home",
		Mountpoint: tmp,
		RelPath:    "/proj",
		LivePath:   liveProj,
		IsDir:      true,
	}

	app := NewApp(eng, config.DefaultConfig(), tc)
	app.debounceDelay = 0
	app.SetTMSidebar("9999", "lazyzfs-tm-test")

	var emitted []string
	var focusedRight int
	app.tmEmitFn = func(ctx context.Context, clientID, targetDir string) error {
		emitted = append(emitted, clientID+":"+targetDir)
		return nil
	}
	app.tmFocusRightFn = func(tmuxSocket, tmuxPane string) error {
		if tmuxSocket == "lazyzfs-tm-test" {
			focusedRight++
		}
		return nil
	}

	// Load snapshots (avoid spawning real `ya sub` watcher in unit test).
	runCmd(app, app.loadSnapshotsCmd())
	if app.tmCursor != 0 {
		t.Fatalf("expected initial tmCursor=0 (LIVE), got %d", app.tmCursor)
	}
	if len(eng.diffCalls) != 0 {
		t.Fatalf("expected TM sidebar not to run unnecessary DiffDirectory calls, got %d", len(eng.diffCalls))
	}
	if !strings.Contains(app.View(), "LIVE (current)") || !strings.Contains(app.View(), "F6/Tab") {
		t.Errorf("expected TM sidebar view to render LIVE item and F6/Tab hint, got:\n%s", app.View())
	}

	// Move down to HEAD -> should emit Yazi cd to snap1Proj.
	runCmd(app, sendKey(app, "j"))
	if app.tmCursor != 1 {
		t.Fatalf("expected tmCursor=1, got %d", app.tmCursor)
	}
	if len(emitted) != 1 || emitted[0] != "9999:"+snap1Proj {
		t.Fatalf("expected emit to snap1Proj, got %v", emitted)
	}

	// Echo from our own cd must be ignored (no loop / no cursor reset).
	_, echoCmd := app.Update(tmYaziCDMsg{dir: snap1Proj})
	runCmd(app, echoCmd)
	if app.tmCursor != 1 {
		t.Fatalf("expected echo cd to keep tmCursor=1, got %d", app.tmCursor)
	}

	// Press Tab -> focuses right Yazi pane via tmux socket.
	runCmd(app, sendKey(app, "tab"))
	if focusedRight != 1 {
		t.Fatalf("expected Tab to focus right Yazi pane once, got %d", focusedRight)
	}
}

func TestTMSidebarPreservesHoveredFileAcrossSnapshots(t *testing.T) {
	tmp := t.TempDir()
	liveProj := filepath.Join(tmp, "proj")
	snap1Proj := filepath.Join(tmp, ".zfs", "snapshot", "20261205_120000", "proj")
	snap2Proj := filepath.Join(tmp, ".zfs", "snapshot", "20261205_100000", "proj")
	for _, d := range []string{liveProj, snap1Proj, snap2Proj} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// target.go exists in LIVE and HEAD, but NOT in HEAD~2 (where only a.txt and b.txt exist).
	for _, f := range []string{
		filepath.Join(liveProj, "a.txt"),
		filepath.Join(liveProj, "target.go"),
		filepath.Join(snap1Proj, "a.txt"),
		filepath.Join(snap1Proj, "target.go"),
		filepath.Join(snap2Proj, "a.txt"),
		filepath.Join(snap2Proj, "b.txt"),
	} {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	eng := newStubEngine()
	eng.snaps[0].SnapPath = snap1Proj
	eng.snaps[2].SnapPath = snap2Proj

	tc := core.TargetContext{
		Dataset:    "tank/home",
		Mountpoint: tmp,
		RelPath:    "/proj",
		LivePath:   liveProj,
		IsDir:      true,
	}

	app := NewApp(eng, config.DefaultConfig(), tc)
	app.debounceDelay = 0
	app.SetTMSidebar("7777", "lazyzfs-tm-test")

	var actions []string
	app.tmEmitFn = func(ctx context.Context, clientID, targetDir string) error {
		actions = append(actions, "cd:"+targetDir)
		return nil
	}
	app.tmRevealFn = func(ctx context.Context, clientID, targetPath string) error {
		actions = append(actions, "reveal:"+targetPath)
		return nil
	}

	runCmd(app, app.loadSnapshotsCmd())

	// 1. User hovers target.go in LIVE.
	_, _ = app.Update(tmYaziEventMsg{ev: tm.YaziEvent{Kind: tm.YaziEventHover, URL: filepath.Join(liveProj, "target.go")}})
	if app.tmHoveredName != "target.go" {
		t.Fatalf("expected tmHoveredName=target.go, got %q", app.tmHoveredName)
	}

	// 2. Step down to HEAD -> target.go exists, must emit reveal!
	runCmd(app, sendKey(app, "j"))
	wantReveal1 := "reveal:" + filepath.Join(snap1Proj, "target.go")
	if len(actions) != 1 || actions[0] != wantReveal1 {
		t.Fatalf("expected %q, got %v", wantReveal1, actions)
	}

	// 3. Step down to HEAD~2 -> target.go missing, must fallback to cd and preserve tmHoveredName.
	runCmd(app, sendKey(app, "j"))
	wantCD2 := "cd:" + snap2Proj
	if len(actions) != 2 || actions[1] != wantCD2 {
		t.Fatalf("expected %q, got %v", wantCD2, actions)
	}

	// Simulate Yazi auto-hovering first entry (a.txt) twice after fallback cd -> must NOT overwrite target.go.
	_, _ = app.Update(tmYaziEventMsg{ev: tm.YaziEvent{Kind: tm.YaziEventHover, URL: filepath.Join(snap2Proj, "a.txt")}})
	_, _ = app.Update(tmYaziEventMsg{ev: tm.YaziEvent{Kind: tm.YaziEventHover, URL: filepath.Join(snap2Proj, "a.txt")}})
	if app.tmHoveredName != "target.go" {
		t.Fatalf("auto-hover in fallback dir must preserve target.go, got %q", app.tmHoveredName)
	}

	// 4. Step back up to HEAD -> must reveal target.go again!
	runCmd(app, sendKey(app, "k"))
	if len(actions) != 3 || actions[2] != wantReveal1 {
		t.Fatalf("expected reveal restored on HEAD (%q), got %v", wantReveal1, actions)
	}

	// 5. Step to HEAD~2 again, simulate auto-hover a.txt, then user manually moves to b.txt -> updates tmHoveredName.
	runCmd(app, sendKey(app, "j"))
	_, _ = app.Update(tmYaziEventMsg{ev: tm.YaziEvent{Kind: tm.YaziEventHover, URL: filepath.Join(snap2Proj, "a.txt")}})
	_, _ = app.Update(tmYaziEventMsg{ev: tm.YaziEvent{Kind: tm.YaziEventHover, URL: filepath.Join(snap2Proj, "b.txt")}})
	if app.tmHoveredName != "b.txt" {
		t.Fatalf("expected manual cursor move in fallback dir to update tmHoveredName=b.txt, got %q", app.tmHoveredName)
	}
}

func TestTMSidebarInitialFileTarget(t *testing.T) {
	eng := newStubEngine()
	tc := core.TargetContext{
		Dataset:    "tank/home",
		Mountpoint: "/home",
		RelPath:    "/dk/proj/main.go",
		LivePath:   "/home/dk/proj/main.go",
		IsDir:      false,
	}
	app := NewApp(eng, config.DefaultConfig(), tc)
	app.SetTMSidebar("8888", "sock")
	if !app.tc.IsDir || app.tc.RelPath != "/dk/proj" || app.tc.LivePath != "/home/dk/proj" {
		t.Fatalf("expected file target normalized to parent dir, got %+v", app.tc)
	}
	if app.tmHoveredName != "main.go" {
		t.Fatalf("expected initial tmHoveredName=main.go, got %q", app.tmHoveredName)
	}
}

func TestTMSidebarQuitVsQuitCD(t *testing.T) {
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

	// 1. Pressing 'q' in TM sidebar leaves CWDFile unwritten.
	cwdFile1 := filepath.Join(tmp, "cwd1.out")
	app1 := NewApp(eng, config.DefaultConfig(), tc)
	app1.debounceDelay = 0
	app1.SetCWDFile(cwdFile1)
	app1.SetTMSidebar("42", "sock")
	app1.tmEmitFn = func(ctx context.Context, clientID, targetDir string) error { return nil }
	runCmd(app1, app1.loadSnapshotsCmd())
	runCmd(app1, sendKey(app1, "j"))
	sendKey(app1, "q")
	if _, err := os.Stat(cwdFile1); !os.IsNotExist(err) {
		t.Fatalf("expected 'q' in TM sidebar not to write cwdFile, stat err=%v", err)
	}

	// 2. Pressing 'Q' in TM sidebar writes active snapshot directory to CWDFile.
	cwdFile2 := filepath.Join(tmp, "cwd2.out")
	app2 := NewApp(eng, config.DefaultConfig(), tc)
	app2.debounceDelay = 0
	app2.SetCWDFile(cwdFile2)
	app2.SetTMSidebar("42", "sock")
	app2.tmEmitFn = func(ctx context.Context, clientID, targetDir string) error { return nil }
	runCmd(app2, app2.loadSnapshotsCmd())
	runCmd(app2, sendKey(app2, "j"))
	sendKey(app2, "Q")
	data, err := os.ReadFile(cwdFile2)
	if err != nil {
		t.Fatalf("expected 'Q' in TM sidebar to write cwdFile: %v", err)
	}
	if string(data) != snap1Proj {
		t.Fatalf("cwdFile = %q, want %q", string(data), snap1Proj)
	}
}

func TestTMSidebarCrossDatasetNonZFSAndChildYazi(t *testing.T) {
	tmp := t.TempDir()
	ds1 := filepath.Join(tmp, "ds1")
	ds2 := filepath.Join(tmp, "ds2")
	ds2Sub := filepath.Join(ds2, "media")
	nonZFS := filepath.Join(tmp, "nonzfs")
	ds2SnapSub := filepath.Join(ds2, ".zfs", "snapshot", "ds2_snap1", "media")
	for _, d := range []string{ds1, ds2Sub, nonZFS, ds2SnapSub} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	eng := newStubEngine()
	eng.resolveFn = func(p string) (core.TargetContext, error) {
		clean := filepath.Clean(p)
		switch {
		case clean == ds1 || strings.HasPrefix(clean, ds1+string(os.PathSeparator)):
			return core.TargetContext{Dataset: "tank/ds1", Mountpoint: ds1, RelPath: "", LivePath: ds1, IsDir: true}, nil
		case clean == ds2 || strings.HasPrefix(clean, ds2+string(os.PathSeparator)):
			rel := ""
			if clean == ds2Sub {
				rel = "/media"
			}
			return core.TargetContext{Dataset: "tank/ds2", Mountpoint: ds2, RelPath: rel, LivePath: filepath.Join(ds2, strings.TrimPrefix(rel, "/")), IsDir: true}, nil
		default:
			return core.TargetContext{}, os.ErrNotExist
		}
	}
	eng.listSnapsFn = func(tc core.TargetContext) ([]core.SnapRef, error) {
		if tc.Dataset == "tank/ds2" {
			return []core.SnapRef{
				{Snapshot: backend.Snapshot{Dataset: "tank/ds2", Name: "ds2_snap1"}, Index: 0, Label: "HEAD", SnapPath: ds2SnapSub},
			}, nil
		}
		return eng.snaps, nil
	}

	app := NewApp(eng, config.DefaultConfig(), core.TargetContext{
		Dataset: "tank/ds1", Mountpoint: ds1, RelPath: "", LivePath: ds1, IsDir: true,
	})
	app.debounceDelay = 0
	app.changedOnly = false
	app.SetTMSidebarWithPane("1001", "", "%9")

	var emittedClient, emittedDir string
	app.tmEmitFn = func(ctx context.Context, clientID, targetDir string) error {
		emittedClient = clientID
		emittedDir = targetDir
		return nil
	}
	runCmd(app, app.loadSnapshotsCmd())

	// 1. Jumping via zoxide to another ZFS dataset switches dataset and reloads snapshots.
	_, cmd := app.Update(tmYaziEventMsg{ev: tm.YaziEvent{Kind: tm.YaziEventCD, SenderID: "1001", URL: ds2Sub}})
	runCmd(app, cmd)
	if app.tc.Dataset != "tank/ds2" || app.tc.RelPath != "/media" {
		t.Fatalf("expected cross-dataset sync to tank/ds2 (/media), got %s (%s)", app.tc.Dataset, app.tc.RelPath)
	}
	if len(app.snapshots) != 1 || app.snapshots[0].Snapshot.Name != "ds2_snap1" {
		t.Fatalf("expected tank/ds2 snapshots loaded, got %+v", app.snapshots)
	}
	if !strings.Contains(app.statusMsg, ds2Sub) {
		t.Fatalf("expected statusMsg to display full live path %q (not ambiguous relpath), got %q", ds2Sub, app.statusMsg)
	}

	// 2. Child Yazi inside subshell emits CD with new SenderID -> activeYaziID switches to child.
	_, cmd = app.Update(tmYaziEventMsg{ev: tm.YaziEvent{Kind: tm.YaziEventCD, SenderID: "2002", URL: ds2Sub}})
	runCmd(app, cmd)
	runCmd(app, sendKey(app, "j"))
	if emittedClient != "2002" || emittedDir != ds2SnapSub {
		t.Fatalf("expected emit to child yazi 2002 -> %s, got %s -> %s", ds2SnapSub, emittedClient, emittedDir)
	}

	// 3. Navigating to a non-ZFS directory enters non-ZFS state gracefully and renders hint.
	_, _ = app.Update(tmYaziEventMsg{ev: tm.YaziEvent{Kind: tm.YaziEventPaneCWD, URL: nonZFS}})
	if !app.tmNonZFS || app.tmSelectedDir() != nonZFS {
		t.Fatalf("expected non-ZFS state for %s", nonZFS)
	}
	view := app.View()
	if !strings.Contains(view, "NON-ZFS") {
		t.Fatalf("expected NON-ZFS header indicator, got:\n%s", view)
	}

	// 4. Returning to a ZFS dataset resumes syncing automatically.
	_, cmd = app.Update(tmYaziEventMsg{ev: tm.YaziEvent{Kind: tm.YaziEventCD, SenderID: "1001", URL: ds1}})
	runCmd(app, cmd)
	if app.tmNonZFS || app.tc.Dataset != "tank/ds1" {
		t.Fatalf("expected recovery to tank/ds1, got nonZFS=%v dataset=%s", app.tmNonZFS, app.tc.Dataset)
	}
}

func TestTMSidebarDebounceSuppressesKilledErrorStaleEchoAndTransientHover(t *testing.T) {
	tmp := t.TempDir()
	liveDir := filepath.Join(tmp, "proj")
	snap1Dir := filepath.Join(tmp, ".zfs", "snapshot", "s1", "proj")
	snap2Dir := filepath.Join(tmp, ".zfs", "snapshot", "s2", "proj")
	for _, d := range []string{liveDir, snap1Dir, snap2Dir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
		for _, f := range []string{"00_first.txt", "target.go"} {
			if err := os.WriteFile(filepath.Join(d, f), []byte("x"), 0o644); err != nil {
				t.Fatalf("write %s: %v", f, err)
			}
		}
	}

	eng := newStubEngine()
	eng.snaps = []core.SnapRef{
		{Snapshot: backend.Snapshot{Dataset: "tank/home", Name: "s1"}, Index: 0, Label: "HEAD", SnapPath: snap1Dir},
		{Snapshot: backend.Snapshot{Dataset: "tank/home", Name: "s2"}, Index: 1, Label: "HEAD~1", SnapPath: snap2Dir},
	}
	eng.resolveFn = func(p string) (core.TargetContext, error) {
		clean := filepath.Clean(p)
		snap := ""
		if clean == snap1Dir {
			snap = "s1"
		} else if clean == snap2Dir {
			snap = "s2"
		}
		return core.TargetContext{Dataset: "tank/home", Mountpoint: tmp, RelPath: "/proj", LivePath: liveDir, InitialSnap: snap, IsDir: true}, nil
	}

	app := NewApp(eng, config.DefaultConfig(), core.TargetContext{
		Dataset: "tank/home", Mountpoint: tmp, RelPath: "/proj", LivePath: liveDir, IsDir: true,
	})
	app.debounceDelay = 0
	app.changedOnly = false
	app.SetTMSidebar("42", "sock")
	app.tmHoveredName = "target.go"

	var revealed []string
	app.tmRevealFn = func(ctx context.Context, clientID, targetPath string) error {
		revealed = append(revealed, targetPath)
		return nil
	}
	runCmd(app, app.loadSnapshotsCmd())

	// 1. Step to s1 then s2; stale echo from s1 must NOT bounce cursor back to s1.
	runCmd(app, sendKey(app, "j")) // s1
	runCmd(app, sendKey(app, "j")) // s2
	if app.tmCursor != 2 {
		t.Fatalf("expected tmCursor=2 (s2), got %d", app.tmCursor)
	}
	_, _ = app.Update(tmYaziEventMsg{ev: tm.YaziEvent{Kind: tm.YaziEventCD, SenderID: "42", URL: snap1Dir}})
	if app.tmCursor != 2 {
		t.Fatalf("stale CD echo from s1 bounced tmCursor to %d, want 2", app.tmCursor)
	}

	// 2. Transient first-entry hover right after reveal must NOT overwrite tmHoveredName.
	_, _ = app.Update(tmYaziEventMsg{ev: tm.YaziEvent{Kind: tm.YaziEventHover, SenderID: "42", URL: filepath.Join(snap2Dir, "00_first.txt")}})
	if app.tmHoveredName != "target.go" {
		t.Fatalf("transient first-entry hover overwrote tmHoveredName to %q", app.tmHoveredName)
	}

	// 3. Canceled / superseded `signal: killed` emit error must NOT set statusErr.
	_, _ = app.Update(tmEmitDoneMsg{reqID: app.tmEmitReqID - 1, canceled: false, err: os.ErrClosed})
	_, _ = app.Update(tmEmitDoneMsg{reqID: app.tmEmitReqID, canceled: true, err: os.ErrClosed})
	if app.statusErr != "" {
		t.Fatalf("expected canceled/superseded emit error to be ignored, got statusErr=%q", app.statusErr)
	}

	// 4. Genuine error on latest non-canceled emit still surfaces.
	_, _ = app.Update(tmEmitDoneMsg{reqID: app.tmEmitReqID, canceled: false, err: os.ErrPermission})
	if !strings.Contains(app.statusErr, "yazi sync:") {
		t.Fatalf("expected genuine emit error to surface, got statusErr=%q", app.statusErr)
	}
	if len(revealed) != 2 {
		t.Fatalf("expected 2 reveals (s1 and s2), got %v", revealed)
	}
}
