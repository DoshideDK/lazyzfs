package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/DoshideDK/lazyzfs/internal/backend"
	"github.com/DoshideDK/lazyzfs/internal/config"
	"github.com/DoshideDK/lazyzfs/internal/core"
	"github.com/DoshideDK/lazyzfs/internal/tm"
)

type viewMode int

const (
	viewWorkspace viewMode = iota
	viewHistory
)

type focusPane int

const (
	paneSnapshots focusPane = iota
	paneFiles
	panePreview
)

// Async Bubble Tea messages.
type snapshotsLoadedMsg struct {
	reqID int
	snaps []core.SnapRef
	err   error
}

type changedSnapsLoadedMsg struct {
	reqID     int
	targetRel string
	snapSet   map[string]bool
	err       error
}

type diffLoadedMsg struct {
	reqID        int
	fromSnap     string
	toSnap       string
	entries      []backend.DiffEntry
	usedFallback bool
	err          error
}

type diffDebounceMsg struct {
	id int
}

type previewDebounceMsg struct {
	id int
}

type tmEmitDebounceMsg struct {
	id int
}

type tmYaziCDMsg struct {
	dir string
}

type tmYaziEventMsg struct {
	ev tm.YaziEvent
}

type tmEmitDoneMsg struct {
	reqID    int
	canceled bool
	err      error
}

// RunOptions configures TUI startup behavior.
type RunOptions struct {
	CWDFile      string
	TMSidebar    bool
	TMYaziID     string
	TMTmuxSocket string
	TMTmuxPane   string
}

type diffCacheKey struct {
	fromSnap string
	toSnap   string
}

type diffCacheEntry struct {
	entries      []backend.DiffEntry
	usedFallback bool
}

type previewLoadedMsg struct {
	reqID  int
	result core.FileDiffResult
	err    error
}

type historyLoadedMsg struct {
	reqID    int
	relPath  string
	versions []core.FileVersion
	err      error
}

type chordTimeoutMsg struct {
	id int
}

type treeEntry struct {
	Name     string
	RelPath  string
	IsDir    bool
	IsParent bool
}

// App is the top-level Bubble Tea model for lazyzfs.
type App struct {
	engine core.Engine
	cfg    *config.Config
	tc     core.TargetContext

	width  int
	height int

	view  viewMode
	focus focusPane

	// Multi-key chord state (e.g. "g g").
	pendingKey   string
	pendingSeqID int

	// Inline search filter state.
	searching   bool
	searchInput textInput
	snapFilter  string
	fileFilter  string
	histFilter  string

	// Workspace state.
	snapshots        []core.SnapRef
	snapCursor       int
	changedOnly      bool
	changedLoading   bool
	changedSnapNames map[string]bool
	pinnedBaseSnap   string
	pinnedBaseLabel  string

	diffEntries  []backend.DiffEntry
	diffLoading  bool
	usedFallback bool
	fileCursor   int
	fileTreeMode bool
	treeRelPath  string
	treeEntries  []treeEntry
	treeErr      error

	// In-memory session caches (cleared on refresh / snapshot mutations).
	diffCache        map[diffCacheKey]diffCacheEntry
	changedSnapCache map[string]map[string]bool

	// Cursor navigation debounce.
	debounceDelay     time.Duration
	diffDebounceID    int
	previewDebounceID int

	// Shell cd wrapper output file.
	cwdFile string

	// Preview state.
	previewVP         viewport.Model
	previewMode       core.DiffMode
	previewResult     core.FileDiffResult
	previewLoading    bool
	fullscreenPreview bool

	// File History view state.
	historyRelPath    string
	historyVersions   []core.FileVersion
	historyCursor     int
	historyCompareLiv bool // true = compare selected vs LIVE, false = compare vs Previous Version
	historyLoading    bool

	// Modals.
	activeModal  modalKind
	restoreModal restoreModalState
	commitModal  commitModalState
	dropModal    dropModalState
	helpModal    helpModalState

	// Status bar feedback.
	statusMsg string
	statusErr string

	// Cancellation & request versioning for async operations.
	snapReqID     int
	snapCancel    context.CancelFunc
	changedReqID  int
	changedCancel context.CancelFunc
	diffReqID     int
	diffCancel    context.CancelFunc
	previewReqID  int
	previewCancel context.CancelFunc
	historyReqID  int
	historyCancel context.CancelFunc

	// Time Machine embedded-Yazi sidebar state.
	tmSidebar            bool
	tmYaziID             string
	tmActiveYaziID       string // tracks active Yazi client ID (primary or child Yazi inside right pane)
	tmTmuxSocket         string
	tmTmuxPane           string
	tmNonZFS             bool   // true when Yazi navigated outside any ZFS dataset
	tmNonZFSDir          string // last non-ZFS directory observed from Yazi/shell
	tmCursor             int    // 0 = LIVE, 1..N = visibleSnapshots()[idx-1]
	tmLastEmittedPath    string
	tmLastEmittedReveal  string
	tmRecentEmits        map[string]time.Time // recently emitted target dirs (TTL) to ignore stale CD echoes
	tmPendingRevealDir   string               // dir awaiting reveal completion (suppress transient first-item hover)
	tmPendingRevealName  string
	tmPendingRevealUntil time.Time
	tmHoveredName        string // basename of currently hovered file/dir in Yazi for file-level reveal across snapshots
	tmFallbackDir        string // dir emitted via fallback cd when target file/dir was missing in snapshot
	tmFallbackAutoHover  string // first auto-hovered basename in tmFallbackDir (ignored to preserve tmHoveredName)
	tmDebounceDelay      time.Duration
	tmEmitFn             func(ctx context.Context, clientID, targetDir string) error
	tmRevealFn           func(ctx context.Context, clientID, targetPath string) error
	tmQuitFn             func(ctx context.Context, clientID string) error
	tmFocusRightFn       func(tmuxSocket, tmuxPane string) error
	tmEventCh            chan tm.YaziEvent
	tmWatchCancel        context.CancelFunc
	tmEmitCancel         context.CancelFunc
	tmEmitDebounceID     int
	tmEmitReqID          int

	// Mouse double-click tracking.
	lastClickTime time.Time
	lastClickPane focusPane
	lastClickIdx  int
}

// NewApp constructs a new Bubble Tea App model.
func NewApp(engine core.Engine, cfg *config.Config, tc core.TargetContext) *App {
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	if cfg.Keymap == nil {
		km, err := config.BuildKeymap(cfg.Keybindings)
		if err != nil {
			km, _ = config.BuildKeymap(nil)
		}
		cfg.Keymap = km
	}

	si := newTextInput()
	si.Prompt = "/ "
	si.CharLimit = 128

	vp := viewport.New(60, 20)
	vp.SetHorizontalStep(4)

	initialView := viewWorkspace
	historyRelPath := ""
	if !tc.IsDir {
		initialView = viewHistory
		historyRelPath = tc.RelPath
	}

	return &App{
		engine:            engine,
		cfg:               cfg,
		tc:                tc,
		width:             100,
		height:            30,
		view:              initialView,
		focus:             paneSnapshots,
		changedOnly:       true,
		searchInput:       si,
		treeRelPath:       normalizeRelPath(tc.RelPath),
		diffCache:         make(map[diffCacheKey]diffCacheEntry),
		changedSnapCache:  make(map[string]map[string]bool),
		debounceDelay:     75 * time.Millisecond,
		previewVP:         vp,
		previewMode:       core.DiffModeUnified,
		historyRelPath:    historyRelPath,
		historyCompareLiv: true,
		tmDebounceDelay:   160 * time.Millisecond,
		tmRecentEmits:     make(map[string]time.Time),
		tmEmitFn:          tm.EmitYaziCD,
		tmRevealFn:        tm.EmitYaziReveal,
		tmQuitFn:          tm.EmitYaziQuit,
		tmFocusRightFn:    tm.FocusRightPane,
	}
}

// SetCWDFile configures a file path where the active snapshot directory is written on clean quit.
func (a *App) SetCWDFile(path string) {
	a.cwdFile = path
}

// SetTMSidebar enables Time Machine sidebar mode synced with an external Yazi instance.
func (a *App) SetTMSidebar(yaziID, tmuxSocket string) {
	a.SetTMSidebarWithPane(yaziID, tmuxSocket, "")
}

// SetTMSidebarWithPane enables Time Machine sidebar mode synced with an external Yazi instance
// and tracks the right-hand tmux pane for child Yazi and subshell cwd synchronization.
func (a *App) SetTMSidebarWithPane(yaziID, tmuxSocket, tmuxPane string) {
	a.tmSidebar = true
	a.tmYaziID = yaziID
	a.tmActiveYaziID = yaziID
	a.tmTmuxSocket = tmuxSocket
	a.tmTmuxPane = tmuxPane
	a.view = viewWorkspace
	a.focus = paneSnapshots
	a.tmCursor = 0
	if !a.tc.IsDir && a.tc.LivePath != "" {
		a.tmHoveredName = filepath.Base(a.tc.LivePath)
		a.tc.LivePath = filepath.Dir(a.tc.LivePath)
		a.tc.RelPath = normalizeRelPath(path.Dir(normalizeRelPath(a.tc.RelPath)))
		a.tc.IsDir = true
	}
}

// Run launches the Bubble Tea program with alt-screen and optional mouse support.
func Run(engine core.Engine, cfg *config.Config, tc core.TargetContext) error {
	return RunWithOptions(engine, cfg, tc, "")
}

// RunWithOptions launches the Bubble Tea program with optional CWDFile output on clean quit.
func RunWithOptions(engine core.Engine, cfg *config.Config, tc core.TargetContext, cwdFile string) error {
	return RunWithConfig(engine, cfg, tc, RunOptions{CWDFile: cwdFile})
}

// RunWithConfig launches the Bubble Tea program with full RunOptions.
func RunWithConfig(engine core.Engine, cfg *config.Config, tc core.TargetContext, runOpts RunOptions) error {
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	app := NewApp(engine, cfg, tc)
	app.SetCWDFile(runOpts.CWDFile)
	if runOpts.TMSidebar {
		app.SetTMSidebarWithPane(runOpts.TMYaziID, runOpts.TMTmuxSocket, runOpts.TMTmuxPane)
	}
	opts := []tea.ProgramOption{tea.WithAltScreen()}
	if cfg.UI.Mouse {
		opts = append(opts, tea.WithMouseCellMotion())
	}
	prog := tea.NewProgram(app, opts...)
	_, err := prog.Run()
	return err
}

// Init kicks off initial asynchronous data loading.
func (a *App) Init() tea.Cmd {
	if a.tmSidebar {
		cmds := []tea.Cmd{a.loadSnapshotsCmd()}
		if cmd := a.startTMWatcherCmd(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		return tea.Batch(cmds...)
	}
	if a.view == viewHistory {
		return a.loadHistoryCmd(a.historyRelPath)
	}
	return a.loadSnapshotsCmd()
}

// Update handles Bubble Tea messages.
func (a *App) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		a.width = maxInt(msg.Width, 40)
		a.height = maxInt(msg.Height, 12)
		a.resizeViewport()
		return a, nil

	case chordTimeoutMsg:
		if msg.id == a.pendingSeqID {
			a.pendingKey = ""
		}
		return a, nil

	case diffDebounceMsg:
		if msg.id == a.diffDebounceID {
			return a, a.loadDiffForSelectedSnap()
		}
		return a, nil

	case previewDebounceMsg:
		if msg.id == a.previewDebounceID {
			return a, a.loadPreviewForCurrentSelection()
		}
		return a, nil

	case tmEmitDebounceMsg:
		if msg.id == a.tmEmitDebounceID {
			return a, a.emitSelectedTMDirCmd()
		}
		return a, nil

	case tmEmitDoneMsg:
		// Ignore errors from superseded or canceled `ya emit-to` calls (e.g. `signal: killed`
		// when holding `[` or `]` cancels an in-flight emit subprocess).
		if msg.reqID != a.tmEmitReqID || msg.canceled {
			return a, nil
		}
		if msg.err != nil && !errors.Is(msg.err, context.Canceled) {
			a.statusErr = fmt.Sprintf("yazi sync: %v", msg.err)
		}
		return a, nil

	case tmYaziCDMsg:
		return a, a.handleTMYaziCD(msg.dir)

	case tmYaziEventMsg:
		return a, a.handleTMYaziEvent(msg.ev)

	case snapshotsLoadedMsg:
		if msg.reqID != a.snapReqID {
			return a, nil
		}
		if msg.err != nil {
			if !errors.Is(msg.err, context.Canceled) {
				a.statusErr = fmt.Sprintf("load snapshots: %v", msg.err)
			}
			return a, nil
		}
		a.statusErr = ""
		a.snapshots = msg.snaps
		a.snapCursor = 0
		if a.tc.InitialSnap != "" {
			for i, s := range a.snapshots {
				if s.Snapshot.Name == a.tc.InitialSnap {
					a.snapCursor = i
					break
				}
			}
		}
		if a.tmSidebar {
			return a, a.onTMSnapshotsLoaded()
		}
		var cmds []tea.Cmd
		if len(a.snapshots) == 0 {
			a.changedSnapNames = nil
			a.changedLoading = false
			a.diffEntries = nil
			a.diffLoading = false
			a.previewVP.SetContent(dimStyle.Render("No snapshots found for this path."))
			return a, nil
		}
		// Non-blocking changed-only filter: show all snapshots and load HEAD diff immediately,
		// while computing the changed snapshot set in the background.
		if a.changedOnly {
			targetRel := a.changedFilterTargetRel()
			if cached, ok := a.changedSnapCache[targetRel]; ok {
				a.changedSnapNames = cached
				a.changedLoading = false
				a.clampSnapCursor()
			} else {
				a.changedSnapNames = nil
				a.changedLoading = true
				cmds = append(cmds, a.loadChangedSnapsCmd())
			}
		}
		if len(a.visibleSnapshots()) > 0 {
			cmds = append(cmds, a.loadDiffForSelectedSnap())
		} else {
			a.diffEntries = nil
			a.diffLoading = false
			a.previewVP.SetContent(dimStyle.Render("No changed snapshots for this directory. Press 'f' to view all."))
		}
		return a, tea.Batch(cmds...)

	case changedSnapsLoadedMsg:
		if msg.reqID != a.changedReqID {
			return a, nil
		}
		a.changedLoading = false
		if msg.err != nil {
			if !errors.Is(msg.err, context.Canceled) {
				a.statusErr = fmt.Sprintf("filter changed snapshots: %v", msg.err)
			}
			// Keep showing all snapshots on error so UI remains usable.
			a.changedSnapNames = nil
			return a, nil
		}
		prevSnapName := ""
		if cur, ok := a.selectedSnapshot(); ok {
			prevSnapName = cur.Snapshot.Name
		}
		if a.changedSnapCache == nil {
			a.changedSnapCache = make(map[string]map[string]bool)
		}
		a.changedSnapCache[msg.targetRel] = msg.snapSet
		a.changedSnapNames = msg.snapSet

		if a.tmSidebar {
			return a, a.onTMChangedSnapsLoaded(prevSnapName)
		}

		visible := a.visibleSnapshots()
		if len(visible) == 0 {
			a.snapCursor = 0
			a.diffEntries = nil
			a.diffLoading = false
			a.previewVP.SetContent(dimStyle.Render("No changed snapshots for this directory. Press 'f' to view all."))
			return a, nil
		}
		// Preserve selection seamlessly if the currently selected snapshot is still visible.
		if prevSnapName != "" {
			for i, s := range visible {
				if s.Snapshot.Name == prevSnapName {
					a.snapCursor = i
					return a, nil
				}
			}
		}
		a.clampSnapCursor()
		return a, a.loadDiffForSelectedSnap()

	case diffLoadedMsg:
		if msg.reqID != a.diffReqID {
			return a, nil
		}
		a.diffLoading = false
		if msg.err != nil {
			if !errors.Is(msg.err, context.Canceled) {
				a.statusErr = fmt.Sprintf("diff directory: %v", msg.err)
			}
			return a, nil
		}
		a.statusErr = ""
		if a.diffCache == nil {
			a.diffCache = make(map[diffCacheKey]diffCacheEntry)
		}
		a.diffCache[diffCacheKey{fromSnap: msg.fromSnap, toSnap: msg.toSnap}] = diffCacheEntry{
			entries:      msg.entries,
			usedFallback: msg.usedFallback,
		}
		a.diffEntries = msg.entries
		a.usedFallback = msg.usedFallback
		if a.fileTreeMode {
			a.reloadTreeEntries()
		} else {
			a.fileCursor = 0
		}
		return a, a.loadPreviewForCurrentSelection()

	case previewLoadedMsg:
		if msg.reqID != a.previewReqID {
			return a, nil
		}
		a.previewLoading = false
		if msg.err != nil {
			if !errors.Is(msg.err, context.Canceled) {
				a.previewVP.SetContent(statusErrorStyle.Render(fmt.Sprintf("Preview error: %v", msg.err)))
			}
			return a, nil
		}
		a.previewResult = msg.result
		content := msg.result.Content
		if content == "" {
			if msg.result.Identical {
				content = dimStyle.Render("(No differences — files are identical)")
			} else if msg.result.IsBinary {
				content = dimStyle.Render("(Binary file)")
			} else {
				content = dimStyle.Render("(Empty file)")
			}
		}
		a.previewVP.SetContent(content)
		a.previewVP.GotoTop()
		return a, nil

	case historyLoadedMsg:
		if msg.reqID != a.historyReqID {
			return a, nil
		}
		a.historyLoading = false
		if msg.err != nil {
			if !errors.Is(msg.err, context.Canceled) {
				a.statusErr = fmt.Sprintf("load file history: %v", msg.err)
			}
			return a, nil
		}
		a.statusErr = ""
		a.historyRelPath = msg.relPath
		a.historyVersions = msg.versions
		a.historyCursor = 0
		return a, a.loadPreviewForCurrentSelection()

	case restoreDryRunMsg:
		a.restoreModal.dryRunLoading = false
		if msg.err != nil {
			a.restoreModal.dryRunErr = msg.err
		} else {
			a.restoreModal.dryRunErr = nil
			a.restoreModal.dryRunOutput = msg.res.Output
			if a.restoreModal.dryRunOutput == "" {
				a.restoreModal.dryRunOutput = "(No changes would be made)"
			}
		}
		return a, nil

	case restoreExecMsg:
		a.restoreModal.executing = false
		if msg.err != nil {
			a.restoreModal.execErr = msg.err
			return a, nil
		}
		res := msg.res
		a.restoreModal.result = &res
		a.restoreModal.execErr = nil
		if res.PreRestoreSnap != "" {
			a.statusMsg = fmt.Sprintf("Restored (safety snap: %s)", res.PreRestoreSnap)
		} else {
			a.statusMsg = "Restore completed"
		}
		return a, a.refreshCurrentViewCmd()

	case restorePreSnapMsg:
		if msg.err != nil {
			if isPermissionDenied(msg.err) {
				return a, execSudoPreSnapCmd(msg.opts, msg.snapName)
			}
			a.restoreModal.executing = false
			a.restoreModal.execErr = fmt.Errorf("create pre-restore snapshot: %w", msg.err)
			return a, nil
		}
		a.closeModal()
		return a, execRestoreCmd(a.engine, msg.opts, msg.snapName)

	case restoreSudoPreSnapMsg:
		if msg.err != nil {
			a.restoreModal.executing = false
			a.restoreModal.execErr = fmt.Errorf("sudo pre-restore snapshot: %w", msg.err)
			return a, nil
		}
		a.closeModal()
		return a, execRestoreCmd(a.engine, msg.opts, msg.snapName)

	case sudoRestoreFinishedMsg:
		if msg.err != nil {
			a.statusErr = fmt.Sprintf("sudo restore failed: %v", msg.err)
		} else if msg.preSnap != "" {
			a.statusMsg = fmt.Sprintf("Restore completed via sudo (safety snap: %s)", msg.preSnap)
		} else {
			a.statusMsg = "Restore completed via sudo"
		}
		return a, a.refreshCurrentViewCmd()

	case commitResultMsg:
		a.commitModal.submitting = false
		if msg.err != nil {
			a.commitModal.err = msg.err
			if isPermissionDenied(msg.err) {
				full := a.commitModal.dataset + "@" + msg.snapName
				a.commitModal.pendingSudo = &pendingSudoCmd{
					args:        []string{"sudo", "zfs", "snapshot", full},
					description: "sudo zfs snapshot " + full,
					action:      "commit",
					snapName:    msg.snapName,
				}
			} else {
				a.commitModal.pendingSudo = nil
			}
			return a, nil
		}
		a.closeModal()
		a.statusMsg = fmt.Sprintf("Created snapshot %s@%s", a.tc.Dataset, msg.snapName)
		return a, a.refreshCurrentViewCmd()

	case dropResultMsg:
		a.dropModal.submitting = false
		if msg.err != nil {
			a.dropModal.err = msg.err
			if isPermissionDenied(msg.err) {
				full := a.dropModal.dataset + "@" + msg.snapName
				a.dropModal.pendingSudo = &pendingSudoCmd{
					args:        []string{"sudo", "zfs", "destroy", full},
					description: "sudo zfs destroy " + full,
					action:      "drop",
					snapName:    msg.snapName,
				}
			} else {
				a.dropModal.pendingSudo = nil
			}
			return a, nil
		}
		if a.pinnedBaseSnap == msg.snapName {
			a.pinnedBaseSnap = ""
			a.pinnedBaseLabel = ""
		}
		a.closeModal()
		a.statusMsg = fmt.Sprintf("Destroyed snapshot %s@%s", a.tc.Dataset, msg.snapName)
		return a, a.refreshCurrentViewCmd()

	case sudoZFSFinishedMsg:
		if msg.err != nil {
			a.statusErr = fmt.Sprintf("%s failed: %v", msg.description, msg.err)
		} else {
			if msg.action == "drop" && a.pinnedBaseSnap == msg.snapName {
				a.pinnedBaseSnap = ""
				a.pinnedBaseLabel = ""
			}
			a.statusMsg = fmt.Sprintf("Completed: %s", msg.description)
		}
		return a, a.refreshCurrentViewCmd()

	case execFinishedMsg:
		if msg.err != nil {
			a.statusErr = fmt.Sprintf("%s exited with error: %v", msg.tool, msg.err)
		} else {
			a.statusMsg = fmt.Sprintf("Returned from %s", msg.tool)
		}
		return a, a.refreshCurrentViewCmd()

	case tea.KeyMsg:
		return a.handleKeyMsg(msg)

	case tea.MouseMsg:
		return a.handleMouseMsg(msg)
	}

	return a, nil
}

func (a *App) handleKeyMsg(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if a.activeModal != modalNone {
		return a.updateModal(msg)
	}

	if a.searching {
		return a.updateSearchInput(msg)
	}

	keyStr := msg.String()
	scopes := a.activeScopes()

	candidate := keyStr
	if a.pendingKey != "" {
		candidate = a.pendingKey + " " + keyStr
	}

	act, state := a.cfg.Keymap.Resolve(candidate, scopes...)
	switch state {
	case config.MatchExact:
		a.pendingKey = ""
		return a.dispatchAction(act)

	case config.MatchPrefix:
		a.pendingKey = candidate
		a.pendingSeqID++
		seqID := a.pendingSeqID
		return a, tea.Tick(500*time.Millisecond, func(time.Time) tea.Msg {
			return chordTimeoutMsg{id: seqID}
		})

	case config.MatchNone:
		if a.pendingKey != "" {
			a.pendingKey = ""
			// Retry resolving just the newly pressed key.
			act2, state2 := a.cfg.Keymap.Resolve(keyStr, scopes...)
			if state2 == config.MatchExact {
				return a.dispatchAction(act2)
			}
			if state2 == config.MatchPrefix {
				a.pendingKey = keyStr
				a.pendingSeqID++
				seqID := a.pendingSeqID
				return a, tea.Tick(500*time.Millisecond, func(time.Time) tea.Msg {
					return chordTimeoutMsg{id: seqID}
				})
			}
		}
	}

	return a, nil
}

func (a *App) activeScopes() []config.Scope {
	if a.view == viewHistory {
		if a.focus == panePreview {
			return []config.Scope{config.ScopePreview, config.ScopeNav, config.ScopeGlobal}
		}
		return []config.Scope{config.ScopePreview, config.ScopeFiles, config.ScopeNav, config.ScopeGlobal}
	}

	switch a.focus {
	case paneSnapshots:
		return []config.Scope{config.ScopeSnapshots, config.ScopeNav, config.ScopeGlobal}
	case paneFiles:
		return []config.Scope{config.ScopeFiles, config.ScopeNav, config.ScopeGlobal}
	case panePreview:
		return []config.Scope{config.ScopePreview, config.ScopeNav, config.ScopeGlobal}
	default:
		return []config.Scope{config.ScopeNav, config.ScopeGlobal}
	}
}

func (a *App) updateSearchInput(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyEsc:
		a.searching = false
		a.setActiveFilter("")
		a.searchInput.SetValue("")
		a.searchInput.Blur()
		return a, a.onSelectionChanged()
	case tea.KeyEnter:
		a.searching = false
		a.searchInput.Blur()
		return a, a.onSelectionChanged()
	}
	var cmd tea.Cmd
	a.searchInput, cmd = a.searchInput.Update(msg)
	a.setActiveFilter(a.searchInput.Value())
	return a, cmd
}

func (a *App) setActiveFilter(val string) {
	if a.view == viewHistory {
		a.histFilter = val
		a.clampHistoryCursor()
		return
	}
	switch a.focus {
	case paneSnapshots:
		a.snapFilter = val
		a.clampSnapCursor()
	case paneFiles:
		a.fileFilter = val
		a.clampFileCursor()
	}
}

func (a *App) getActiveFilter() string {
	if a.view == viewHistory {
		return a.histFilter
	}
	switch a.focus {
	case paneSnapshots:
		return a.snapFilter
	case paneFiles:
		return a.fileFilter
	default:
		return ""
	}
}

func (a *App) dispatchAction(act config.ActionID) (tea.Model, tea.Cmd) {
	a.statusErr = ""

	switch act {
	// Global actions.
	case config.ActionQuit:
		if !a.tmSidebar {
			a.writeCWDFile()
		} else {
			a.quitTMYaziIfOuterTmux()
		}
		a.cancelAll()
		return a, tea.Quit

	case config.ActionQuitCD:
		a.writeCWDFile()
		if a.tmSidebar {
			a.quitTMYaziIfOuterTmux()
		}
		a.cancelAll()
		return a, tea.Quit

	case config.ActionHelp:
		a.openHelpModal()
		return a, nil

	case config.ActionRefresh:
		a.statusMsg = "Refreshing..."
		return a, a.refreshCurrentViewCmd()

	case config.ActionSearch:
		if a.focus == panePreview {
			return a, nil
		}
		a.searching = true
		a.searchInput.SetValue(a.getActiveFilter())
		a.searchInput.Focus()
		return a, nil

	case config.ActionCancel:
		if a.fullscreenPreview {
			a.fullscreenPreview = false
			a.resizeViewport()
			return a, nil
		}
		if a.getActiveFilter() != "" {
			a.setActiveFilter("")
			return a, a.onSelectionChanged()
		}
		if a.view == viewHistory && a.tc.IsDir {
			a.view = viewWorkspace
			a.focus = paneFiles
			a.resizeViewport()
			return a, a.loadPreviewForCurrentSelection()
		}
		if a.pinnedBaseSnap != "" {
			a.pinnedBaseSnap = ""
			a.pinnedBaseLabel = ""
			return a, a.loadDiffForSelectedSnap()
		}
		return a, nil

	case config.ActionFocusNext:
		if a.tmSidebar {
			return a, a.focusRightYaziCmd()
		}
		if a.view == viewHistory {
			if a.focus == panePreview {
				a.focus = paneSnapshots
			} else {
				a.focus = panePreview
			}
			return a, nil
		}
		a.focus = (a.focus + 1) % 3
		return a, nil

	case config.ActionFocusPrev:
		if a.tmSidebar {
			return a, a.focusRightYaziCmd()
		}
		if a.view == viewHistory {
			if a.focus == panePreview {
				a.focus = paneSnapshots
			} else {
				a.focus = panePreview
			}
			return a, nil
		}
		a.focus = (a.focus + 2) % 3
		return a, nil

	case config.ActionFocusSnapshots:
		a.focus = paneSnapshots
		return a, nil

	case config.ActionFocusFiles:
		if a.tmSidebar {
			return a, a.focusRightYaziCmd()
		}
		if a.view == viewWorkspace {
			a.focus = paneFiles
		}
		return a, nil

	case config.ActionFocusPreview:
		if a.tmSidebar {
			return a, a.focusRightYaziCmd()
		}
		a.focus = panePreview
		return a, nil

	// Navigation actions.
	case config.ActionNavDown:
		return a, a.moveCursor(1)
	case config.ActionNavUp:
		return a, a.moveCursor(-1)
	case config.ActionNavTop:
		return a, a.jumpCursor(true)
	case config.ActionNavBottom:
		return a, a.jumpCursor(false)
	case config.ActionNavPageDown:
		return a, a.pageCursor(1)
	case config.ActionNavPageUp:
		return a, a.pageCursor(-1)

	// Snapshots pane actions.
	case config.ActionSnapCommit:
		a.openCommitModal()
		return a, nil

	case config.ActionSnapDrop:
		if snap, ok := a.selectedSnapshot(); ok {
			a.openDropModal(snap)
		} else if a.tmSidebar && a.tmCursor == 0 {
			a.statusMsg = "LIVE cannot be destroyed — select a snapshot first"
		}
		return a, nil

	case config.ActionSnapPinBase:
		if a.tmSidebar {
			return a, nil
		}
		if snap, ok := a.selectedSnapshot(); ok {
			if a.pinnedBaseSnap == snap.Snapshot.Name {
				a.pinnedBaseSnap = ""
				a.pinnedBaseLabel = ""
				a.statusMsg = "Unpinned base snapshot (comparing against LIVE)"
			} else {
				a.pinnedBaseSnap = snap.Snapshot.Name
				a.pinnedBaseLabel = snap.Label
				a.statusMsg = fmt.Sprintf("Pinned base: %s (%s)", snap.Label, snap.Snapshot.Name)
			}
			return a, a.loadDiffForSelectedSnap()
		}
		return a, nil

	case config.ActionSnapToggleChangedOnly:
		a.changedOnly = !a.changedOnly
		if a.changedOnly {
			targetRel := a.changedFilterTargetRel()
			if cached, ok := a.changedSnapCache[targetRel]; ok {
				a.changedSnapNames = cached
				a.changedLoading = false
				a.statusMsg = "Filter: changed-only snapshots"
				if a.tmSidebar {
					a.clampTMCursor()
					return a, a.scheduleTMEmit()
				}
				a.clampSnapCursor()
				return a, a.loadDiffForSelectedSnap()
			}
			a.changedSnapNames = nil
			a.changedLoading = true
			a.statusMsg = "Filter: changed-only snapshots"
			return a, a.loadChangedSnapsCmd()
		}
		if a.changedCancel != nil {
			a.changedCancel()
		}
		a.changedLoading = false
		a.statusMsg = "Filter: all snapshots"
		if a.tmSidebar {
			a.clampTMCursor()
			return a, a.scheduleTMEmit()
		}
		a.clampSnapCursor()
		return a, a.loadDiffForSelectedSnap()

	case config.ActionSnapOpenExplorer:
		if snap, ok := a.selectedSnapshot(); ok {
			return a, execExplorerCmd(a.cfg, snap.SnapPath)
		}
		return a, nil

	case config.ActionSnapOpenShell:
		if snap, ok := a.selectedSnapshot(); ok {
			return a, execShellCmd(snap.SnapPath)
		}
		return a, nil

	case config.ActionSnapRestoreDir:
		if a.tmSidebar && a.tmCursor == 0 {
			a.statusMsg = "Select a snapshot (not LIVE) to restore"
			return a, nil
		}
		if snap, ok := a.selectedSnapshot(); ok {
			opts := core.RestoreOptions{
				Dataset:  a.tc.Dataset,
				SnapName: snap.Snapshot.Name,
				SnapPath: snap.SnapPath,
				LivePath: a.tc.LivePath,
				IsDir:    a.tc.IsDir,
			}
			target := a.tc.RelPath
			if target == "" {
				target = "/"
			}
			a.openRestoreModal(opts, target, fmt.Sprintf("%s (%s)", snap.Label, snap.Snapshot.Name))
		}
		return a, nil

	// Files pane actions (also partially shared with History view).
	case config.ActionFileHistory:
		if relPath, _, ok := a.selectedFileTarget(); ok {
			a.view = viewHistory
			a.focus = paneSnapshots
			a.histFilter = ""
			a.historyRelPath = relPath
			a.resizeViewport()
			return a, a.loadHistoryCmd(relPath)
		}
		return a, nil

	case config.ActionFileRestore:
		if a.view == viewHistory {
			if ver, ok := a.selectedHistoryVersion(); ok {
				livePath := filepath.Join(a.tc.Mountpoint, strings.TrimPrefix(a.historyRelPath, "/"))
				opts := core.RestoreOptions{
					Dataset:  a.tc.Dataset,
					SnapName: ver.SnapRef.Snapshot.Name,
					SnapPath: ver.SnapRef.SnapPath,
					LivePath: livePath,
					IsDir:    ver.IsDir,
				}
				a.openRestoreModal(opts, a.historyRelPath, fmt.Sprintf("%s (%s)", ver.SnapRef.Label, ver.SnapRef.Snapshot.Name))
			}
			return a, nil
		}
		if snap, ok := a.selectedSnapshot(); ok {
			if relPath, isDir, ok2 := a.selectedFileTarget(); ok2 {
				snapFile := a.entrySnapPath(snap.Snapshot.Name, relPath)
				liveFile := a.entryLivePath(relPath)
				opts := core.RestoreOptions{
					Dataset:  a.tc.Dataset,
					SnapName: snap.Snapshot.Name,
					SnapPath: snapFile,
					LivePath: liveFile,
					IsDir:    isDir,
				}
				a.openRestoreModal(opts, relPath, fmt.Sprintf("%s (%s)", snap.Label, snap.Snapshot.Name))
			}
		}
		return a, nil

	case config.ActionFileOpenDifftool:
		if a.view == viewHistory {
			if ver, ok := a.selectedHistoryVersion(); ok {
				livePath := a.entryLivePath(a.historyRelPath)
				return a, execDifftoolCmd(a.cfg, ver.SnapRef.SnapPath, livePath)
			}
			return a, nil
		}
		if snap, ok := a.selectedSnapshot(); ok {
			if relPath, _, ok2 := a.selectedFileTarget(); ok2 {
				snapFile := a.entrySnapPath(snap.Snapshot.Name, relPath)
				liveFile := a.entryLivePath(relPath)
				return a, execDifftoolCmd(a.cfg, snapFile, liveFile)
			}
		}
		return a, nil

	case config.ActionFileOpenExplorer:
		if a.view == viewHistory {
			if ver, ok := a.selectedHistoryVersion(); ok {
				return a, execExplorerCmd(a.cfg, ver.SnapRef.SnapPath)
			}
			return a, nil
		}
		if snap, ok := a.selectedSnapshot(); ok {
			if relPath, _, ok2 := a.selectedFileTarget(); ok2 {
				snapFile := a.entrySnapPath(snap.Snapshot.Name, relPath)
				return a, execExplorerCmd(a.cfg, snapFile)
			}
		}
		return a, nil

	case config.ActionFileToggleTree:
		a.fileTreeMode = !a.fileTreeMode
		a.fileCursor = 0
		a.fileFilter = ""
		if a.fileTreeMode {
			if a.treeRelPath == "" && normalizeRelPath(a.tc.RelPath) != "" {
				a.treeRelPath = normalizeRelPath(a.tc.RelPath)
			}
			a.reloadTreeEntries()
		}
		cmds := []tea.Cmd{a.loadPreviewForCurrentSelection()}
		if a.changedOnly {
			if cmd := a.triggerChangedSnapsFilter(); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
		return a, tea.Batch(cmds...)

	case config.ActionFileEnter:
		if a.tmSidebar {
			return a, a.focusRightYaziCmd()
		}
		if a.fileTreeMode {
			if entry, ok := a.selectedTreeEntry(); ok && entry.IsDir {
				a.treeRelPath = entry.RelPath
				a.fileCursor = 0
				a.fileFilter = ""
				a.reloadTreeEntries()
				cmds := []tea.Cmd{a.loadPreviewForCurrentSelection()}
				if a.changedOnly {
					if cmd := a.triggerChangedSnapsFilter(); cmd != nil {
						cmds = append(cmds, cmd)
					}
				}
				return a, tea.Batch(cmds...)
			}
		}
		a.focus = panePreview
		return a, nil

	// Preview actions.
	case config.ActionPreviewToggleMode:
		if a.previewMode == core.DiffModeUnified {
			a.previewMode = core.DiffModeRaw
		} else {
			a.previewMode = core.DiffModeUnified
		}
		return a, a.loadPreviewForCurrentSelection()

	case config.ActionPreviewToggleBase:
		if a.view == viewHistory {
			a.historyCompareLiv = !a.historyCompareLiv
			return a, a.loadPreviewForCurrentSelection()
		}
		return a, nil

	case config.ActionPreviewScrollLeft:
		a.previewVP.ScrollLeft(4)
		return a, nil

	case config.ActionPreviewScrollRight:
		a.previewVP.ScrollRight(4)
		return a, nil

	case config.ActionPreviewFullscreen:
		a.fullscreenPreview = !a.fullscreenPreview
		a.resizeViewport()
		return a, nil
	}

	return a, nil
}

func (a *App) moveCursor(delta int) tea.Cmd {
	if a.tmSidebar {
		total := 1 + len(a.visibleSnapshots())
		next := clampInt(a.tmCursor+delta, 0, total-1)
		if next != a.tmCursor {
			a.tmCursor = next
			return a.scheduleTMEmit()
		}
		return nil
	}
	if a.focus == panePreview {
		if delta > 0 {
			a.previewVP.ScrollDown(delta)
		} else {
			a.previewVP.ScrollUp(-delta)
		}
		return nil
	}
	if a.view == viewHistory {
		vers := a.visibleHistoryVersions()
		if len(vers) == 0 {
			return nil
		}
		next := clampInt(a.historyCursor+delta, 0, len(vers)-1)
		if next != a.historyCursor {
			a.historyCursor = next
			return a.schedulePreviewLoad()
		}
		return nil
	}
	switch a.focus {
	case paneSnapshots:
		snaps := a.visibleSnapshots()
		if len(snaps) == 0 {
			return nil
		}
		next := clampInt(a.snapCursor+delta, 0, len(snaps)-1)
		if next != a.snapCursor {
			a.snapCursor = next
			return a.scheduleDiffLoad()
		}
	case paneFiles:
		n := a.visibleFileCount()
		if n == 0 {
			return nil
		}
		next := clampInt(a.fileCursor+delta, 0, n-1)
		if next != a.fileCursor {
			a.fileCursor = next
			return a.schedulePreviewLoad()
		}
	}
	return nil
}

func (a *App) jumpCursor(top bool) tea.Cmd {
	if a.tmSidebar {
		total := 1 + len(a.visibleSnapshots())
		target := 0
		if !top {
			target = total - 1
		}
		if target != a.tmCursor {
			a.tmCursor = target
			return a.scheduleTMEmit()
		}
		return nil
	}
	if a.focus == panePreview {
		if top {
			a.previewVP.GotoTop()
		} else {
			a.previewVP.GotoBottom()
		}
		return nil
	}
	if a.view == viewHistory {
		vers := a.visibleHistoryVersions()
		if len(vers) == 0 {
			return nil
		}
		target := 0
		if !top {
			target = len(vers) - 1
		}
		if target != a.historyCursor {
			a.historyCursor = target
			return a.schedulePreviewLoad()
		}
		return nil
	}
	switch a.focus {
	case paneSnapshots:
		snaps := a.visibleSnapshots()
		if len(snaps) == 0 {
			return nil
		}
		target := 0
		if !top {
			target = len(snaps) - 1
		}
		if target != a.snapCursor {
			a.snapCursor = target
			return a.scheduleDiffLoad()
		}
	case paneFiles:
		n := a.visibleFileCount()
		if n == 0 {
			return nil
		}
		target := 0
		if !top {
			target = n - 1
		}
		if target != a.fileCursor {
			a.fileCursor = target
			return a.schedulePreviewLoad()
		}
	}
	return nil
}

func (a *App) pageCursor(dir int) tea.Cmd {
	if a.focus == panePreview {
		if dir > 0 {
			a.previewVP.HalfPageDown()
		} else {
			a.previewVP.HalfPageUp()
		}
		return nil
	}
	step := maxInt(a.height/4, 3)
	return a.moveCursor(dir * step)
}

func (a *App) onSelectionChanged() tea.Cmd {
	if a.tmSidebar {
		a.clampTMCursor()
		return a.scheduleTMEmit()
	}
	if a.view == viewHistory {
		return a.loadPreviewForCurrentSelection()
	}
	if a.focus == paneSnapshots {
		return a.loadDiffForSelectedSnap()
	}
	return a.loadPreviewForCurrentSelection()
}

// Async loaders with context cancellation.

func (a *App) cancelAll() {
	if a.snapCancel != nil {
		a.snapCancel()
	}
	if a.changedCancel != nil {
		a.changedCancel()
	}
	if a.diffCancel != nil {
		a.diffCancel()
	}
	if a.previewCancel != nil {
		a.previewCancel()
	}
	if a.historyCancel != nil {
		a.historyCancel()
	}
	if a.tmWatchCancel != nil {
		a.tmWatchCancel()
	}
	if a.tmEmitCancel != nil {
		a.tmEmitCancel()
	}
}

func (a *App) clearCaches() {
	a.diffCache = make(map[diffCacheKey]diffCacheEntry)
	a.changedSnapCache = make(map[string]map[string]bool)
}

func (a *App) changedFilterTargetRel() string {
	if a.fileTreeMode {
		return a.treeRelPath
	}
	return a.tc.RelPath
}

func (a *App) triggerChangedSnapsFilter() tea.Cmd {
	targetRel := a.changedFilterTargetRel()
	if cached, ok := a.changedSnapCache[targetRel]; ok {
		a.changedSnapNames = cached
		a.changedLoading = false
		a.clampSnapCursor()
		return nil
	}
	a.changedLoading = true
	return a.loadChangedSnapsCmd()
}

func (a *App) refreshCurrentViewCmd() tea.Cmd {
	a.clearCaches()
	if a.view == viewHistory {
		return a.loadHistoryCmd(a.historyRelPath)
	}
	return a.loadSnapshotsCmd()
}

func (a *App) loadSnapshotsCmd() tea.Cmd {
	if a.snapCancel != nil {
		a.snapCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.snapCancel = cancel
	a.snapReqID++
	reqID := a.snapReqID
	engine := a.engine
	tc := a.tc
	return func() tea.Msg {
		snaps, err := engine.ListFilteredSnapshots(ctx, tc)
		return snapshotsLoadedMsg{reqID: reqID, snaps: snaps, err: err}
	}
}

func (a *App) loadChangedSnapsCmd() tea.Cmd {
	if a.changedCancel != nil {
		a.changedCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.changedCancel = cancel
	a.changedReqID++
	reqID := a.changedReqID
	engine := a.engine
	tc := a.tc
	targetRel := a.changedFilterTargetRel()
	return func() tea.Msg {
		vers, err := engine.FileHistory(ctx, tc, targetRel, false)
		if err != nil {
			return changedSnapsLoadedMsg{reqID: reqID, targetRel: targetRel, err: err}
		}
		set := make(map[string]bool, len(vers))
		for _, v := range vers {
			set[v.SnapRef.Snapshot.Name] = true
		}
		return changedSnapsLoadedMsg{reqID: reqID, targetRel: targetRel, snapSet: set}
	}
}

func (a *App) scheduleDiffLoad() tea.Cmd {
	snap, ok := a.selectedSnapshot()
	if !ok {
		return a.loadDiffForSelectedSnap()
	}
	if a.fileTreeMode {
		a.reloadTreeEntries()
	}
	// Cache hit: apply immediately without debounce delay.
	key := diffCacheKey{fromSnap: snap.Snapshot.Name, toSnap: a.pinnedBaseSnap}
	if _, cached := a.diffCache[key]; cached || a.debounceDelay <= 0 {
		return a.loadDiffForSelectedSnap()
	}
	if a.diffCancel != nil {
		a.diffCancel()
	}
	a.diffLoading = true
	a.diffDebounceID++
	id := a.diffDebounceID
	delay := a.debounceDelay
	return tea.Tick(delay, func(time.Time) tea.Msg {
		return diffDebounceMsg{id: id}
	})
}

func (a *App) schedulePreviewLoad() tea.Cmd {
	if a.debounceDelay <= 0 {
		return a.loadPreviewForCurrentSelection()
	}
	if a.previewCancel != nil {
		a.previewCancel()
	}
	a.previewLoading = true
	a.previewDebounceID++
	id := a.previewDebounceID
	delay := a.debounceDelay
	return tea.Tick(delay, func(time.Time) tea.Msg {
		return previewDebounceMsg{id: id}
	})
}

func (a *App) loadDiffForSelectedSnap() tea.Cmd {
	snap, ok := a.selectedSnapshot()
	if !ok {
		a.diffEntries = nil
		a.diffLoading = false
		a.treeEntries = nil
		a.treeErr = nil
		a.previewVP.SetContent(dimStyle.Render("No snapshot selected."))
		return nil
	}
	if a.fileTreeMode {
		a.reloadTreeEntries()
	}
	fromSnap := snap.Snapshot.Name
	toSnap := a.pinnedBaseSnap
	key := diffCacheKey{fromSnap: fromSnap, toSnap: toSnap}
	if cached, ok := a.diffCache[key]; ok {
		if a.diffCancel != nil {
			a.diffCancel()
		}
		a.diffReqID++
		a.diffLoading = false
		a.statusErr = ""
		a.diffEntries = cached.entries
		a.usedFallback = cached.usedFallback
		if a.fileTreeMode {
			a.reloadTreeEntries()
		} else {
			a.fileCursor = 0
		}
		return a.loadPreviewForCurrentSelection()
	}
	if a.diffCancel != nil {
		a.diffCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.diffCancel = cancel
	a.diffReqID++
	a.diffLoading = true
	reqID := a.diffReqID
	engine := a.engine
	tc := a.tc

	return func() tea.Msg {
		entries, usedFallback, err := engine.DiffDirectory(ctx, tc, fromSnap, toSnap)
		return diffLoadedMsg{
			reqID:        reqID,
			fromSnap:     fromSnap,
			toSnap:       toSnap,
			entries:      entries,
			usedFallback: usedFallback,
			err:          err,
		}
	}
}

func (a *App) loadHistoryCmd(relPath string) tea.Cmd {
	if a.historyCancel != nil {
		a.historyCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.historyCancel = cancel
	a.historyReqID++
	a.historyLoading = true
	reqID := a.historyReqID
	engine := a.engine
	tc := a.tc
	return func() tea.Msg {
		vers, err := engine.FileHistory(ctx, tc, relPath, false)
		return historyLoadedMsg{
			reqID:    reqID,
			relPath:  relPath,
			versions: vers,
			err:      err,
		}
	}
}

func (a *App) loadPreviewForCurrentSelection() tea.Cmd {
	var snapPath, targetPath string

	if a.view == viewHistory {
		vers := a.visibleHistoryVersions()
		if len(vers) == 0 || a.historyCursor >= len(vers) {
			a.previewVP.SetContent(dimStyle.Render("No file versions available."))
			return nil
		}
		cur := vers[a.historyCursor]
		snapPath = cur.SnapRef.SnapPath
		if a.historyCompareLiv {
			targetPath = a.entryLivePath(a.historyRelPath)
		} else {
			// Compare against previous (older) version in the timeline.
			if a.historyCursor+1 < len(vers) {
				targetPath = cur.SnapRef.SnapPath
				snapPath = vers[a.historyCursor+1].SnapRef.SnapPath
			} else {
				// Oldest version has no predecessor; show diff from empty or raw.
				targetPath = cur.SnapRef.SnapPath
				snapPath = ""
			}
		}
	} else {
		snap, ok := a.selectedSnapshot()
		if !ok {
			a.previewVP.SetContent(dimStyle.Render("No snapshot selected."))
			return nil
		}
		if a.fileTreeMode {
			entry, ok2 := a.selectedTreeEntry()
			if !ok2 {
				if a.treeErr != nil {
					a.previewVP.SetContent(statusErrorStyle.Render(fmt.Sprintf("Directory error: %v", a.treeErr)))
				} else {
					a.previewVP.SetContent(dimStyle.Render("Empty directory in snapshot."))
				}
				return nil
			}
			if entry.IsDir {
				if entry.IsParent {
					a.previewVP.SetContent(dimStyle.Render("Parent directory (..) — press Enter to go up."))
				} else {
					a.previewVP.SetContent(dimStyle.Render(fmt.Sprintf("Directory: %s/ — press Enter to open.", entry.Name)))
				}
				return nil
			}
			snapPath = a.entrySnapPath(snap.Snapshot.Name, entry.RelPath)
			if a.pinnedBaseSnap != "" {
				targetPath = a.entrySnapPath(a.pinnedBaseSnap, entry.RelPath)
			} else {
				targetPath = a.entryLivePath(entry.RelPath)
			}
		} else {
			entry, ok2 := a.selectedDiffEntry()
			if !ok2 {
				a.previewVP.SetContent(dimStyle.Render("No changed files for this snapshot."))
				return nil
			}
			snapPath = a.entrySnapPath(snap.Snapshot.Name, entry.RelPath)
			if a.pinnedBaseSnap != "" {
				targetPath = a.entrySnapPath(a.pinnedBaseSnap, entry.RelPath)
			} else {
				targetPath = a.entryLivePath(entry.RelPath)
			}
		}
	}

	if a.previewCancel != nil {
		a.previewCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.previewCancel = cancel
	a.previewReqID++
	a.previewLoading = true
	reqID := a.previewReqID
	engine := a.engine
	mode := a.previewMode
	renderer := a.cfg.Tools.DiffRenderer

	return func() tea.Msg {
		res, err := engine.RenderFileDiff(ctx, snapPath, targetPath, mode, renderer)
		return previewLoadedMsg{reqID: reqID, result: res, err: err}
	}
}

// Selection & filtering helpers.

func (a *App) visibleSnapshots() []core.SnapRef {
	out := make([]core.SnapRef, 0, len(a.snapshots))
	filter := strings.ToLower(strings.TrimSpace(a.snapFilter))
	for _, s := range a.snapshots {
		if a.changedOnly && a.changedSnapNames != nil && !a.changedSnapNames[s.Snapshot.Name] {
			continue
		}
		if filter != "" {
			hay := strings.ToLower(s.Label + " " + s.Snapshot.Name)
			if !strings.Contains(hay, filter) {
				continue
			}
		}
		out = append(out, s)
	}
	return out
}

func (a *App) selectedSnapshot() (core.SnapRef, bool) {
	snaps := a.visibleSnapshots()
	if len(snaps) == 0 {
		return core.SnapRef{}, false
	}
	if a.tmSidebar {
		if a.tmCursor <= 0 || a.tmCursor > len(snaps) {
			return core.SnapRef{}, false
		}
		return snaps[a.tmCursor-1], true
	}
	idx := clampInt(a.snapCursor, 0, len(snaps)-1)
	return snaps[idx], true
}

func (a *App) clampSnapCursor() {
	n := len(a.visibleSnapshots())
	if n == 0 {
		a.snapCursor = 0
		return
	}
	a.snapCursor = clampInt(a.snapCursor, 0, n-1)
}

func (a *App) visibleDiffEntries() []backend.DiffEntry {
	filter := strings.ToLower(strings.TrimSpace(a.fileFilter))
	out := make([]backend.DiffEntry, 0, len(a.diffEntries))
	for _, e := range a.diffEntries {
		if filter != "" && !strings.Contains(strings.ToLower(e.RelPath), filter) {
			continue
		}
		out = append(out, e)
	}
	return out
}

func (a *App) selectedDiffEntry() (backend.DiffEntry, bool) {
	entries := a.visibleDiffEntries()
	if len(entries) == 0 {
		return backend.DiffEntry{}, false
	}
	idx := clampInt(a.fileCursor, 0, len(entries)-1)
	return entries[idx], true
}

func normalizeRelPath(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" || trimmed == "/" || trimmed == "." {
		return ""
	}
	cleaned := path.Clean("/" + strings.TrimPrefix(trimmed, "/"))
	if cleaned == "/" || cleaned == "." {
		return ""
	}
	return cleaned
}

func (a *App) reloadTreeEntries() {
	snap, ok := a.selectedSnapshot()
	if !ok {
		a.treeEntries = nil
		a.treeErr = nil
		return
	}

	curRel := normalizeRelPath(a.treeRelPath)
	a.treeRelPath = curRel
	baseRel := normalizeRelPath(a.tc.RelPath)

	var entries []treeEntry
	if curRel != baseRel && curRel != "" {
		parentRel := path.Dir(curRel)
		if parentRel == "/" || parentRel == "." {
			parentRel = ""
		}
		entries = append(entries, treeEntry{
			Name:     "..",
			RelPath:  parentRel,
			IsDir:    true,
			IsParent: true,
		})
	}

	dirPath := a.entrySnapPath(snap.Snapshot.Name, curRel)
	dirEntries, err := os.ReadDir(dirPath)
	if err != nil {
		a.treeEntries = entries
		a.treeErr = err
		a.clampFileCursor()
		return
	}
	a.treeErr = nil

	var dirs, files []treeEntry
	for _, d := range dirEntries {
		name := d.Name()
		childRel := "/" + name
		if curRel != "" {
			childRel = curRel + "/" + name
		}
		te := treeEntry{
			Name:    name,
			RelPath: childRel,
			IsDir:   d.IsDir(),
		}
		if d.IsDir() {
			dirs = append(dirs, te)
		} else {
			files = append(files, te)
		}
	}
	sort.Slice(dirs, func(i, j int) bool { return dirs[i].Name < dirs[j].Name })
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })

	entries = append(entries, dirs...)
	entries = append(entries, files...)
	a.treeEntries = entries
	a.clampFileCursor()
}

func (a *App) visibleTreeEntries() []treeEntry {
	filter := strings.ToLower(strings.TrimSpace(a.fileFilter))
	if filter == "" {
		return a.treeEntries
	}
	out := make([]treeEntry, 0, len(a.treeEntries))
	for _, e := range a.treeEntries {
		if e.IsParent || strings.Contains(strings.ToLower(e.Name), filter) {
			out = append(out, e)
		}
	}
	return out
}

func (a *App) selectedTreeEntry() (treeEntry, bool) {
	entries := a.visibleTreeEntries()
	if len(entries) == 0 {
		return treeEntry{}, false
	}
	idx := clampInt(a.fileCursor, 0, len(entries)-1)
	return entries[idx], true
}

func (a *App) visibleFileCount() int {
	if a.fileTreeMode {
		return len(a.visibleTreeEntries())
	}
	return len(a.visibleDiffEntries())
}

func (a *App) selectedFileTarget() (string, bool, bool) {
	if a.fileTreeMode {
		entry, ok := a.selectedTreeEntry()
		if !ok || entry.IsParent {
			return "", false, false
		}
		return entry.RelPath, entry.IsDir, true
	}
	entry, ok := a.selectedDiffEntry()
	if !ok {
		return "", false, false
	}
	return entry.RelPath, false, true
}

func (a *App) clampFileCursor() {
	n := a.visibleFileCount()
	if n == 0 {
		a.fileCursor = 0
		return
	}
	a.fileCursor = clampInt(a.fileCursor, 0, n-1)
}

func (a *App) activeSnapshotDir() string {
	if a.tmSidebar {
		return a.tmSelectedDir()
	}
	if a.view == viewHistory {
		if ver, ok := a.selectedHistoryVersion(); ok {
			if ver.IsDir {
				return ver.SnapRef.SnapPath
			}
			return filepath.Dir(ver.SnapRef.SnapPath)
		}
	}
	if snap, ok := a.selectedSnapshot(); ok {
		relDir := normalizeRelPath(a.tc.RelPath)
		if a.fileTreeMode {
			relDir = normalizeRelPath(a.treeRelPath)
		} else if !a.tc.IsDir && relDir != "" {
			relDir = normalizeRelPath(path.Dir(relDir))
		}
		return a.entrySnapPath(snap.Snapshot.Name, relDir)
	}
	if a.tc.IsDir || a.tc.LivePath == "" {
		return a.tc.LivePath
	}
	return filepath.Dir(a.tc.LivePath)
}

func (a *App) writeCWDFile() {
	if a.cwdFile == "" {
		return
	}
	target := strings.TrimSpace(a.activeSnapshotDir())
	if target == "" {
		return
	}
	_ = os.WriteFile(a.cwdFile, []byte(target), 0o600)
}

func (a *App) visibleHistoryVersions() []core.FileVersion {
	filter := strings.ToLower(strings.TrimSpace(a.histFilter))
	out := make([]core.FileVersion, 0, len(a.historyVersions))
	for _, v := range a.historyVersions {
		if filter != "" {
			hay := strings.ToLower(v.SnapRef.Label + " " + v.SnapRef.Snapshot.Name + " " + string(v.Status))
			if !strings.Contains(hay, filter) {
				continue
			}
		}
		out = append(out, v)
	}
	return out
}

func (a *App) selectedHistoryVersion() (core.FileVersion, bool) {
	vers := a.visibleHistoryVersions()
	if len(vers) == 0 {
		return core.FileVersion{}, false
	}
	idx := clampInt(a.historyCursor, 0, len(vers)-1)
	return vers[idx], true
}

func (a *App) clampHistoryCursor() {
	n := len(a.visibleHistoryVersions())
	if n == 0 {
		a.historyCursor = 0
		return
	}
	a.historyCursor = clampInt(a.historyCursor, 0, n-1)
}

func (a *App) entrySnapPath(snapName, relPath string) string {
	cleanRel := strings.TrimPrefix(relPath, "/")
	return filepath.Join(a.tc.Mountpoint, ".zfs", "snapshot", snapName, cleanRel)
}

func (a *App) entryLivePath(relPath string) string {
	cleanRel := strings.TrimPrefix(relPath, "/")
	return filepath.Join(a.tc.Mountpoint, cleanRel)
}

// Layout & Rendering.

func (a *App) bodyHeight() int {
	// 1 line header + 1 line status/search + 1 line help bar (if enabled).
	reserved := 2
	if a.cfg.UI.ShowHelpBar {
		reserved++
	}
	return maxInt(a.height-reserved, 6)
}

func (a *App) leftWidth() int {
	if a.view == viewHistory {
		w := a.width * 44 / 100
		return clampInt(w, 34, 56)
	}
	w := a.width * 38 / 100
	return clampInt(w, 28, 52)
}

func (a *App) resizeViewport() {
	bodyH := a.bodyHeight()
	if a.fullscreenPreview {
		a.previewVP.Width = maxInt(a.width-2, 20)
		a.previewVP.Height = maxInt(bodyH-2, 4)
		return
	}
	rightW := maxInt(a.width-a.leftWidth()-2, 20)
	a.previewVP.Width = rightW
	a.previewVP.Height = maxInt(bodyH-2, 4)
}

// View renders the entire TUI screen.
func (a *App) View() string {
	if a.activeModal != modalNone {
		return a.renderModalView()
	}

	header := a.renderHeader()
	body := a.renderBody()
	status := a.renderStatusLine()

	parts := []string{header, body, status}
	if a.cfg.UI.ShowHelpBar {
		parts = append(parts, a.renderHelpBar())
	}
	return strings.Join(parts, "\n")
}

func (a *App) renderHeader() string {
	if a.tmSidebar {
		return a.renderTMHeader()
	}
	rel := a.tc.RelPath
	if a.view == viewHistory && a.historyRelPath != "" {
		rel = a.historyRelPath
	}
	if rel == "" {
		rel = "/"
	}

	compareStr := "LIVE"
	if a.view == viewHistory {
		if ver, ok := a.selectedHistoryVersion(); ok {
			if a.historyCompareLiv {
				compareStr = fmt.Sprintf("%s ↔ LIVE", ver.SnapRef.Label)
			} else {
				compareStr = fmt.Sprintf("%s ↔ PREV", ver.SnapRef.Label)
			}
		} else {
			compareStr = "HISTORY"
		}
	} else if snap, ok := a.selectedSnapshot(); ok {
		if a.pinnedBaseSnap != "" {
			compareStr = fmt.Sprintf("%s ↔ BASE(%s)", snap.Label, a.pinnedBaseLabel)
		} else {
			compareStr = fmt.Sprintf("%s ↔ LIVE", snap.Label)
		}
	}

	modeTag := "WORKSPACE"
	if a.view == viewHistory {
		modeTag = "FILE HISTORY"
	}

	left := fmt.Sprintf("%s %s%s  %s  %s",
		headerTitleStyle.Render("lazyzfs"),
		headerDatasetStyle.Render(a.tc.Dataset),
		dimStyle.Render(":"+rel),
		dimStyle.Render("["+modeTag+"]"),
		headerCompareStyle.Render(compareStr),
	)
	if a.usedFallback && a.view == viewWorkspace {
		left += "  " + fallbackBadgeStyle.Render("walk fallback")
	}
	return headerBarStyle.Width(a.width).Render(left)
}

func (a *App) renderBody() string {
	bodyH := a.bodyHeight()
	if a.tmSidebar {
		return a.renderTMSidebarPane(a.width, bodyH)
	}
	if a.fullscreenPreview {
		return a.renderPreviewPane(a.width, bodyH)
	}

	leftW := a.leftWidth()
	rightW := maxInt(a.width-leftW, 20)

	var leftCol string
	if a.view == viewHistory {
		leftCol = a.renderHistoryPane(leftW, bodyH)
	} else {
		snapH := maxInt(bodyH/2, 4)
		filesH := maxInt(bodyH-snapH, 4)
		snapPane := a.renderSnapshotsPane(leftW, snapH)
		filesPane := a.renderFilesPane(leftW, filesH)
		leftCol = lipgloss.JoinVertical(lipgloss.Left, snapPane, filesPane)
	}

	previewPane := a.renderPreviewPane(rightW, bodyH)
	return lipgloss.JoinHorizontal(lipgloss.Top, leftCol, previewPane)
}

func (a *App) renderSnapshotsPane(width, height int) string {
	innerW := maxInt(width-2, 10)
	innerH := maxInt(height-2, 1)
	focused := a.focus == paneSnapshots

	snaps := a.visibleSnapshots()
	titleText := "[1]-Snapshots"
	if a.changedOnly {
		if a.changedLoading {
			titleText += " (filtering…)"
		} else {
			titleText += " (changed)"
		}
	} else {
		titleText += " (all)"
	}
	if a.snapFilter != "" {
		titleText += fmt.Sprintf(" /%s", a.snapFilter)
	}

	var lines []string
	if len(snaps) == 0 {
		if a.changedOnly && a.changedLoading {
			lines = append(lines, dimStyle.Render(" Filtering changed snapshots…"))
		} else {
			lines = append(lines, dimStyle.Render(" (no snapshots)"))
		}
	} else {
		start, end := visibleWindow(a.snapCursor, len(snaps), innerH)
		dateFmt := a.cfg.UI.DateFormat
		if dateFmt == "" {
			dateFmt = "01-02 15:04"
		}
		for i := start; i < end; i++ {
			s := snaps[i]
			selected := i == a.snapCursor
			pin := " "
			if s.Snapshot.Name == a.pinnedBaseSnap {
				pin = "*"
			}
			ts := ""
			if !s.Snapshot.CreatedAt.IsZero() {
				ts = s.Snapshot.CreatedAt.Local().Format(dateFmt)
			}

			if selected {
				raw := fmt.Sprintf("%s %-7s %s", pin, s.Label, ts)
				if innerW >= 34 && s.Snapshot.Name != "" {
					raw += "  " + s.Snapshot.Name
				} else if ts == "" {
					raw = fmt.Sprintf("%s %-7s %s", pin, s.Label, s.Snapshot.Name)
				}
				row := truncateText(raw, innerW)
				if focused {
					lines = append(lines, selectedRowStyle.Width(innerW).Render(row))
				} else {
					lines = append(lines, selectedRowInactiveStyle.Width(innerW).Render(row))
				}
				continue
			}

			pinStr := " "
			if pin == "*" {
				pinStr = pinBadgeStyle.Render("*")
			}
			refStr := snapRefStyle.Render(fmt.Sprintf("%-7s", s.Label))
			var rest string
			if ts != "" {
				rest = snapTimeStyle.Render(ts)
				used := 1 + 1 + 7 + 1 + len(ts)
				if innerW-used >= 8 && s.Snapshot.Name != "" {
					nameStr := truncateText(s.Snapshot.Name, innerW-used-2)
					rest += "  " + dimStyle.Render(nameStr)
				}
			} else {
				rest = normalRowStyle.Render(truncateText(s.Snapshot.Name, maxInt(innerW-10, 4)))
			}
			lines = append(lines, fmt.Sprintf("%s %s %s", pinStr, refStr, rest))
		}
	}

	return renderLazygitBox(titleText, formatCounter(a.snapCursor, len(snaps)), lines, width, height, focused)
}

func (a *App) shortDisplayPath(relPath string) string {
	base := normalizeRelPath(a.tc.RelPath)
	if base != "" {
		prefix := base + "/"
		if strings.HasPrefix(relPath, prefix) {
			return strings.TrimPrefix(relPath, prefix)
		}
	}
	return strings.TrimPrefix(relPath, "/")
}

func (a *App) renderFilesPane(width, height int) string {
	innerW := maxInt(width-2, 10)
	innerH := maxInt(height-2, 1)
	focused := a.focus == paneFiles

	var titleText string
	var total int
	if a.fileTreeMode {
		entries := a.visibleTreeEntries()
		total = len(entries)
		treeDisp := a.treeRelPath
		if treeDisp == "" {
			treeDisp = "/"
		}
		titleText = fmt.Sprintf("[2]-Files [Tree: %s]", treeDisp)
	} else {
		entries := a.visibleDiffEntries()
		total = len(entries)
		titleText = "[2]-Files [Changed]"
		if a.diffLoading {
			titleText += " …"
		}
	}
	if a.fileFilter != "" {
		titleText += fmt.Sprintf(" /%s", a.fileFilter)
	}

	var lines []string
	if a.fileTreeMode {
		entries := a.visibleTreeEntries()
		if len(entries) == 0 {
			if a.treeErr != nil {
				lines = append(lines, statusErrorStyle.Render(truncateText(a.treeErr.Error(), innerW)))
			} else {
				lines = append(lines, dimStyle.Render(" (empty directory)"))
			}
		} else {
			start, end := visibleWindow(a.fileCursor, len(entries), innerH)
			for i := start; i < end; i++ {
				e := entries[i]
				label := e.Name
				if e.IsDir && !e.IsParent {
					label += "/"
				}
				trunc := truncateText(label, maxInt(innerW-3, 4))
				if i == a.fileCursor {
					prefix := "  "
					if e.IsParent {
						prefix = "↑ "
					} else if e.IsDir {
						prefix = "▸ "
					}
					row := truncateText(prefix+label, innerW)
					if focused {
						lines = append(lines, selectedRowStyle.Width(innerW).Render(row))
					} else {
						lines = append(lines, selectedRowInactiveStyle.Width(innerW).Render(row))
					}
					continue
				}
				var rowText string
				if e.IsParent {
					rowText = fmt.Sprintf("%s %s", dimStyle.Render("↑"), dimStyle.Render(trunc))
				} else if e.IsDir {
					rowText = fmt.Sprintf("%s %s", treeDirStyle.Render("▸"), treeDirStyle.Render(trunc))
				} else {
					rowText = fmt.Sprintf("  %s", normalRowStyle.Render(trunc))
				}
				lines = append(lines, rowText)
			}
		}
	} else {
		entries := a.visibleDiffEntries()
		if len(entries) == 0 {
			if a.diffLoading {
				lines = append(lines, dimStyle.Render(" Loading diff…"))
			} else {
				lines = append(lines, dimStyle.Render(" (no changes)"))
			}
		} else {
			start, end := visibleWindow(a.fileCursor, len(entries), innerH)
			for i := start; i < end; i++ {
				e := entries[i]
				displayPath := a.shortDisplayPath(e.RelPath)
				if e.Kind == backend.DiffRenamed && e.OldPath != "" {
					displayPath = fmt.Sprintf("%s → %s", a.shortDisplayPath(e.OldPath), displayPath)
				}
				trunc := truncateText(displayPath, maxInt(innerW-3, 4))
				if i == a.fileCursor {
					row := fmt.Sprintf(" %s %s", string(e.Kind), trunc)
					if focused {
						lines = append(lines, selectedRowStyle.Width(innerW).Render(row))
					} else {
						lines = append(lines, selectedRowInactiveStyle.Width(innerW).Render(row))
					}
					continue
				}
				rowText := fmt.Sprintf(" %s %s", diffKindBadge(e.Kind), normalRowStyle.Render(trunc))
				lines = append(lines, rowText)
			}
		}
	}

	return renderLazygitBox(titleText, formatCounter(a.fileCursor, total), lines, width, height, focused)
}

func (a *App) renderHistoryPane(width, height int) string {
	innerW := maxInt(width-2, 10)
	innerH := maxInt(height-2, 1)
	focused := a.focus != panePreview

	vers := a.visibleHistoryVersions()
	titleText := "File History"
	if a.histFilter != "" {
		titleText += fmt.Sprintf(" /%s", a.histFilter)
	}

	var lines []string
	if a.historyLoading {
		lines = append(lines, dimStyle.Render(" Loading history..."))
	} else if len(vers) == 0 {
		lines = append(lines, dimStyle.Render(" (no versions found)"))
	} else {
		start, end := visibleWindow(a.historyCursor, len(vers), innerH)
		dateFmt := a.cfg.UI.DateFormat
		if dateFmt == "" {
			dateFmt = "01-02 15:04"
		}
		for i := start; i < end; i++ {
			v := vers[i]
			ts := ""
			if !v.SnapRef.Snapshot.CreatedAt.IsZero() {
				ts = v.SnapRef.Snapshot.CreatedAt.Local().Format(dateFmt)
			}
			foldedPlain := ""
			if v.Collapsed > 0 {
				foldedPlain = fmt.Sprintf(" (%d folded)", v.Collapsed)
			}
			if i == a.historyCursor {
				statusChar := "·"
				switch v.Status {
				case core.StatusCreated:
					statusChar = "A"
				case core.StatusModified:
					statusChar = "M"
				case core.StatusDeleted:
					statusChar = "D"
				}
				raw := fmt.Sprintf(" %s %-6s %s%s", statusChar, v.SnapRef.Label, ts, foldedPlain)
				row := truncateText(raw, innerW)
				if focused {
					lines = append(lines, selectedRowStyle.Width(innerW).Render(row))
				} else {
					lines = append(lines, selectedRowInactiveStyle.Width(innerW).Render(row))
				}
				continue
			}
			badge := changeStatusBadge(v.Status)
			delta := formatSizeDelta(v.SizeDelta)
			folded := ""
			if v.Collapsed > 0 {
				folded = dimStyle.Render(foldedPlain)
			}
			row := fmt.Sprintf(" %s %s %s %s%s", badge, snapRefStyle.Render(fmt.Sprintf("%-6s", v.SnapRef.Label)), snapTimeStyle.Render(ts), delta, folded)
			lines = append(lines, normalRowStyle.MaxWidth(innerW).Render(row))
		}
	}

	return renderLazygitBox(titleText, formatCounter(a.historyCursor, len(vers)), lines, width, height, focused)
}

func (a *App) renderPreviewPane(width, height int) string {
	innerW := maxInt(width-2, 10)
	innerH := maxInt(height-2, 1)
	focused := a.focus == panePreview

	modeLabel := "Diff"
	if a.previewMode == core.DiffModeRaw {
		modeLabel = "Raw"
	}
	titleText := fmt.Sprintf("[3]-%s", modeLabel)
	if a.previewResult.Renderer != "" {
		titleText += fmt.Sprintf(" (%s)", a.previewResult.Renderer)
	}
	if targetRel, _, ok := a.selectedFileTarget(); ok && a.view == viewWorkspace {
		titleText += " — " + a.shortDisplayPath(targetRel)
	}
	if a.previewResult.LinesAdded > 0 || a.previewResult.LinesDel > 0 {
		titleText += fmt.Sprintf(" [+%d -%d]", a.previewResult.LinesAdded, a.previewResult.LinesDel)
	}
	if a.fullscreenPreview {
		titleText += " [ZOOM]"
	}
	if a.previewLoading {
		titleText += " …"
	}

	a.previewVP.Width = innerW
	a.previewVP.Height = innerH

	vpLines := strings.Split(a.previewVP.View(), "\n")
	pct := int(a.previewVP.ScrollPercent() * 100)
	footer := fmt.Sprintf("%d%%", pct)
	if a.previewVP.AtTop() {
		footer = "Top"
	} else if a.previewVP.AtBottom() {
		footer = "Bot"
	}

	return renderLazygitBox(titleText, footer, vpLines, width, height, focused)
}

func (a *App) renderStatusLine() string {
	if a.searching {
		return headerBarStyle.Width(a.width).Render(a.searchInput.View())
	}
	if a.pendingKey != "" {
		return statusInfoStyle.Width(a.width).Render(fmt.Sprintf("Key chord: %s ...", a.pendingKey))
	}
	if a.statusErr != "" {
		return statusErrorStyle.Width(a.width).Render("Error: " + truncateText(a.statusErr, maxInt(a.width-10, 10)))
	}
	if a.statusMsg != "" {
		return statusInfoStyle.Width(a.width).Render(truncateText(a.statusMsg, maxInt(a.width-2, 10)))
	}
	return dimStyle.Width(a.width).Render("")
}

func (a *App) renderHelpBar() string {
	if a.tmSidebar {
		return a.renderTMHelpBar()
	}
	items := a.cfg.Keymap.HelpItems(a.activeScopes()...)
	var parts []string
	usedW := 1
	sep := "  "
	sepW := 2

	for _, item := range items {
		if len(item.Keys) == 0 {
			continue
		}
		seg := helpKeyStyle.Render(item.Keys[0]+":") + " " + helpDescStyle.Render(item.ShortDesc)
		segW := lipgloss.Width(seg)
		addW := segW
		if len(parts) > 0 {
			addW += sepW
		}
		if usedW+addW > a.width {
			break
		}
		parts = append(parts, seg)
		usedW += addW
	}
	return " " + strings.Join(parts, sep)
}

// Utility helpers.

func visibleWindow(cursor, total, height int) (int, int) {
	if total <= height {
		return 0, total
	}
	start := cursor - height/2
	if start < 0 {
		start = 0
	}
	if start+height > total {
		start = total - height
	}
	return start, start + height
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
