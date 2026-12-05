package tui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/dk/zfs-tui/internal/config"
	"github.com/dk/zfs-tui/internal/core"
	"github.com/dk/zfs-tui/internal/timemachine"
)

const timelineEmitDebounce = 80 * time.Millisecond

type timelineSnapsLoadedMsg struct {
	reqID      int
	tc         core.TargetContext
	snaps      []core.SnapRef
	selectSnap string
	err        error
}

type timelineYaziCDMsg struct {
	ev timemachine.CDEvent
}

type timelineYaziClosedMsg struct{}

type timelineEmitTickMsg struct {
	seq int
}

type timelineEmitDoneMsg struct {
	target string
	err    error
}

type timelineActionDoneMsg struct {
	status string
	err    error
	reload bool
}

type timelineChordTimeoutMsg struct {
	seq int
}

// TimelineApp is the compact left-hand Bubble Tea model for Time Machine mode.
// It synchronizes bidirectionally with a native Yazi instance over DDS (`ya`).
type TimelineApp struct {
	engine core.Engine
	cfg    *config.Config
	yaziID uint64

	ctx    context.Context
	cancel context.CancelFunc

	// Injectable hooks for testing.
	emitCDFn   func(ctx context.Context, clientID uint64, targetPath string) error
	emitQuitFn func(ctx context.Context, clientID uint64) error
	cdEvents   <-chan timemachine.CDEvent
	echoFilter *timemachine.EchoFilter

	// Context & data state.
	tc           core.TargetContext
	outOfZFS     bool
	outOfZFSPath string
	snaps        []core.SnapRef // Displayed below index 0 ("LIVE")
	cursor       int            // 0 = LIVE, 1..len(snaps) = snaps[cursor-1]
	scrollOffset int
	loading      bool
	reqID        int
	emitSeq      int

	// Confirmation prompt for quick restore (`r` then `y`/`n`).
	confirmRestore bool

	// Key chord state.
	pendingKey string
	chordSeq   int

	// UI state.
	width    int
	height   int
	status   string
	errMsg   string
	quitting bool
}

// NewTimelineApp constructs a TimelineApp bound to the given Yazi client ID.
func NewTimelineApp(engine core.Engine, cfg *config.Config, initialPath string, yaziID uint64) *TimelineApp {
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	ctx, cancel := context.WithCancel(context.Background())

	a := &TimelineApp{
		engine:     engine,
		cfg:        cfg,
		yaziID:     yaziID,
		ctx:        ctx,
		cancel:     cancel,
		emitCDFn:   timemachine.EmitCD,
		emitQuitFn: defaultEmitQuit,
		echoFilter: timemachine.NewEchoFilter(1500 * time.Millisecond),
		width:      36,
		height:     24,
	}

	if tc, err := engine.ResolveContext(initialPath); err == nil {
		a.tc = tc
		a.outOfZFS = false
	} else {
		a.outOfZFS = true
		a.outOfZFSPath = initialPath
	}

	return a
}

func defaultEmitQuit(ctx context.Context, clientID uint64) error {
	if clientID == 0 {
		return nil
	}
	qctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	return timemachine.EmitQuit(qctx, clientID)
}

// RunTimeline runs the Time Machine left-hand timeline TUI.
func RunTimeline(engine core.Engine, cfg *config.Config, initialPath string, yaziID uint64) error {
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	app := NewTimelineApp(engine, cfg, initialPath, yaziID)
	app.cdEvents = timemachine.SubscribeCD(app.ctx, yaziID)
	defer app.cancel()

	opts := []tea.ProgramOption{tea.WithAltScreen()}
	if cfg.UI.Mouse {
		opts = append(opts, tea.WithMouseCellMotion())
	}
	prog := tea.NewProgram(app, opts...)
	_, err := prog.Run()
	return err
}

func (a *TimelineApp) Init() tea.Cmd {
	var cmds []tea.Cmd
	if !a.outOfZFS {
		cmds = append(cmds, a.loadSnapshotsCmd(a.tc, a.tc.InitialSnap))
	}
	if a.cdEvents != nil {
		cmds = append(cmds, a.waitForYaziCDCmd())
	}
	return tea.Batch(cmds...)
}

func (a *TimelineApp) waitForYaziCDCmd() tea.Cmd {
	ch := a.cdEvents
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			return timelineYaziClosedMsg{}
		}
		return timelineYaziCDMsg{ev: ev}
	}
}

func (a *TimelineApp) loadSnapshotsCmd(tc core.TargetContext, selectSnap string) tea.Cmd {
	a.reqID++
	reqID := a.reqID
	a.loading = true
	return func() tea.Msg {
		snaps, err := a.engine.ListFilteredSnapshots(a.ctx, tc)
		return timelineSnapsLoadedMsg{
			reqID:      reqID,
			tc:         tc,
			snaps:      snaps,
			selectSnap: selectSnap,
			err:        err,
		}
	}
}

func (a *TimelineApp) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		a.width = msg.Width
		a.height = msg.Height
		return a, nil

	case timelineChordTimeoutMsg:
		if msg.seq == a.chordSeq {
			a.pendingKey = ""
		}
		return a, nil

	case timelineSnapsLoadedMsg:
		if msg.reqID != a.reqID {
			return a, nil
		}
		a.loading = false
		if msg.err != nil {
			a.errMsg = msg.err.Error()
			return a, nil
		}
		a.errMsg = ""
		a.tc = msg.tc
		a.snaps = msg.snaps
		a.cursor = 0
		if msg.selectSnap != "" {
			for i, s := range a.snaps {
				if s.Snapshot.Name == msg.selectSnap {
					a.cursor = i + 1
					break
				}
			}
		}
		a.clampScroll()
		return a, nil

	case timelineYaziCDMsg:
		var cmds []tea.Cmd
		if a.cdEvents != nil {
			cmds = append(cmds, a.waitForYaziCDCmd())
		}
		if a.echoFilter.IsEcho(msg.ev.URL) {
			return a, tea.Batch(cmds...)
		}
		if cmd := a.handleExternalCD(msg.ev.URL); cmd != nil {
			cmds = append(cmds, cmd)
		}
		return a, tea.Batch(cmds...)

	case timelineYaziClosedMsg:
		return a, nil

	case timelineEmitTickMsg:
		if msg.seq != a.emitSeq || a.outOfZFS {
			return a, nil
		}
		return a, a.emitCurrentSelectionCmd()

	case timelineEmitDoneMsg:
		if msg.err != nil {
			a.errMsg = msg.err.Error()
		} else {
			a.errMsg = ""
		}
		return a, nil

	case timelineActionDoneMsg:
		if msg.err != nil {
			a.errMsg = msg.err.Error()
		} else {
			a.errMsg = ""
			a.status = msg.status
		}
		if msg.reload && !a.outOfZFS {
			return a, a.loadSnapshotsCmd(a.tc, a.selectedSnapName())
		}
		return a, nil

	case tea.MouseMsg:
		if msg.Action == tea.MouseActionPress {
			switch msg.Button {
			case tea.MouseButtonWheelUp:
				return a, a.moveCursor(-1)
			case tea.MouseButtonWheelDown:
				return a, a.moveCursor(1)
			}
		}
		return a, nil

	case tea.KeyMsg:
		return a.handleKey(msg)
	}
	return a, nil
}

// handleExternalCD adapts the Timeline state when Yazi navigates to a new path.
func (a *TimelineApp) handleExternalCD(newPath string) tea.Cmd {
	tc, err := a.engine.ResolveContext(newPath)
	if err != nil {
		// Yazi moved outside any ZFS dataset.
		a.outOfZFS = true
		a.outOfZFSPath = newPath
		a.snaps = nil
		a.cursor = 0
		a.errMsg = ""
		a.status = "Outside ZFS dataset"
		return nil
	}

	sameDataset := !a.outOfZFS && a.tc.Dataset == tc.Dataset
	sameRel := sameDataset && a.tc.RelPath == tc.RelPath
	a.outOfZFS = false
	a.outOfZFSPath = ""
	a.tc = tc

	if sameRel {
		// Only snapshot changed (e.g., user navigated inside .zfs/snapshot in Yazi).
		if tc.InitialSnap == "" {
			a.cursor = 0
		} else {
			for i, s := range a.snaps {
				if s.Snapshot.Name == tc.InitialSnap {
					a.cursor = i + 1
					break
				}
			}
		}
		a.clampScroll()
		return nil
	}

	if sameDataset {
		a.status = "Path: " + timelineDisplayRel(tc.RelPath)
	} else {
		a.status = "Dataset: " + tc.Dataset
	}
	return a.loadSnapshotsCmd(tc, tc.InitialSnap)
}

func (a *TimelineApp) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if a.confirmRestore {
		switch msg.String() {
		case "y", "Y", "enter":
			a.confirmRestore = false
			return a, a.executeQuickRestoreCmd()
		case "n", "N", "esc", "q":
			a.confirmRestore = false
			a.status = "Restore cancelled"
			return a, nil
		}
		return a, nil
	}

	keyStr := timelineNormalizeKey(msg)
	seq := keyStr
	if a.pendingKey != "" {
		seq = a.pendingKey + " " + keyStr
	}

	act, state := a.cfg.Keymap.Resolve(seq, config.ScopeSnapshots, config.ScopeNav, config.ScopeGlobal)
	if state == config.MatchPrefix {
		a.pendingKey = seq
		a.chordSeq++
		cseq := a.chordSeq
		return a, tea.Tick(500*time.Millisecond, func(time.Time) tea.Msg {
			return timelineChordTimeoutMsg{seq: cseq}
		})
	}
	if state == config.MatchNone && a.pendingKey != "" {
		a.pendingKey = ""
		act, state = a.cfg.Keymap.Resolve(keyStr, config.ScopeSnapshots, config.ScopeNav, config.ScopeGlobal)
	} else {
		a.pendingKey = ""
	}
	if state != config.MatchExact {
		return a, nil
	}

	switch act {
	case config.ActionQuit:
		a.quitting = true
		if a.emitQuitFn != nil && a.yaziID != 0 {
			_ = a.emitQuitFn(a.ctx, a.yaziID)
		}
		a.cancel()
		return a, tea.Quit

	case config.ActionNavDown:
		return a, a.moveCursor(1)
	case config.ActionNavUp:
		return a, a.moveCursor(-1)
	case config.ActionNavTop:
		return a, a.setCursor(0)
	case config.ActionNavBottom:
		return a, a.setCursor(a.totalItems() - 1)
	case config.ActionNavPageDown:
		return a, a.moveCursor(maxInt(1, a.listHeight()/2))
	case config.ActionNavPageUp:
		return a, a.moveCursor(-maxInt(1, a.listHeight()/2))

	case config.ActionRefresh:
		if a.outOfZFS {
			return a, nil
		}
		return a, a.loadSnapshotsCmd(a.tc, a.selectedSnapName())

	case config.ActionSnapCommit:
		if a.outOfZFS {
			a.errMsg = "Cannot commit outside ZFS dataset"
			return a, nil
		}
		return a, a.quickCommitCmd()

	case config.ActionSnapRestoreDir:
		if a.outOfZFS || a.cursor == 0 || a.cursor > len(a.snaps) {
			a.status = "Select a snapshot to restore"
			return a, nil
		}
		a.confirmRestore = true
		return a, nil
	}
	return a, nil
}

func (a *TimelineApp) totalItems() int {
	if a.outOfZFS {
		return 0
	}
	return 1 + len(a.snaps) // index 0 = LIVE
}

func (a *TimelineApp) selectedSnapName() string {
	if a.cursor <= 0 || a.cursor > len(a.snaps) {
		return ""
	}
	return a.snaps[a.cursor-1].Snapshot.Name
}

func (a *TimelineApp) moveCursor(delta int) tea.Cmd {
	return a.setCursor(a.cursor + delta)
}

func (a *TimelineApp) setCursor(next int) tea.Cmd {
	total := a.totalItems()
	if total == 0 {
		return nil
	}
	if next < 0 {
		next = 0
	}
	if next >= total {
		next = total - 1
	}
	if next == a.cursor {
		return nil
	}
	a.cursor = next
	a.clampScroll()
	return a.scheduleEmitCD()
}

func (a *TimelineApp) scheduleEmitCD() tea.Cmd {
	a.emitSeq++
	seq := a.emitSeq
	return tea.Tick(timelineEmitDebounce, func(time.Time) tea.Msg {
		return timelineEmitTickMsg{seq: seq}
	})
}

func (a *TimelineApp) emitCurrentSelectionCmd() tea.Cmd {
	if a.outOfZFS {
		return nil
	}
	var targetDir string
	if a.cursor == 0 {
		targetDir = resolveExistingLiveDir(a.tc.LivePath, a.tc.Mountpoint)
		a.status = "LIVE"
	} else if a.cursor-1 < len(a.snaps) {
		snap := a.snaps[a.cursor-1]
		resolved, fellBack := timemachine.ResolveSnapshotDir(a.tc.Mountpoint, snap.Snapshot.Name, a.tc.RelPath)
		targetDir = resolved
		if fellBack {
			a.status = fmt.Sprintf("%s (parent fallback)", snap.Label)
		} else {
			a.status = snap.Label
		}
	}
	if targetDir == "" {
		return nil
	}

	a.echoFilter.RecordEmitted(targetDir)
	emitFn := a.emitCDFn
	yaziID := a.yaziID
	ctx := a.ctx
	return func() tea.Msg {
		err := emitFn(ctx, yaziID, targetDir)
		return timelineEmitDoneMsg{target: targetDir, err: err}
	}
}

func (a *TimelineApp) quickCommitCmd() tea.Cmd {
	ds := a.tc.Dataset
	name := time.Now().Format("20060102_150405")
	return func() tea.Msg {
		if err := a.engine.CreateSnapshot(ds, name); err != nil {
			return timelineActionDoneMsg{err: err}
		}
		return timelineActionDoneMsg{
			status: fmt.Sprintf("Created @%s", name),
			reload: true,
		}
	}
}

func (a *TimelineApp) executeQuickRestoreCmd() tea.Cmd {
	if a.cursor <= 0 || a.cursor > len(a.snaps) {
		return nil
	}
	snap := a.snaps[a.cursor-1]
	mode := core.RestoreSoft
	if a.cfg.Restore.DefaultMode == string(core.RestoreHard) {
		mode = core.RestoreHard
	}
	snapDir, _ := timemachine.ResolveSnapshotDir(a.tc.Mountpoint, snap.Snapshot.Name, a.tc.RelPath)
	opts := core.RestoreOptions{
		Dataset:            a.tc.Dataset,
		SnapName:           snap.Snapshot.Name,
		SnapPath:           snapDir,
		LivePath:           a.tc.LivePath,
		IsDir:              true,
		Mode:               mode,
		AutoSnapshotBefore: a.cfg.Restore.AutoSnapshotBefore,
		SnapshotPrefix:     a.cfg.Restore.SnapshotPrefix,
		UseSudo:            a.cfg.Privilege.RestoreSudo && os.Geteuid() != 0,
	}
	return func() tea.Msg {
		res, err := a.engine.ExecuteRestore(a.ctx, opts)
		if err != nil {
			return timelineActionDoneMsg{err: err}
		}
		msg := fmt.Sprintf("Restored from @%s", snap.Snapshot.Name)
		if res.PreRestoreSnap != "" {
			msg += fmt.Sprintf(" (backup @%s)", res.PreRestoreSnap)
		}
		return timelineActionDoneMsg{status: msg, reload: true}
	}
}

func (a *TimelineApp) listHeight() int {
	h := a.height - 7 // header + footer + borders
	if h < 3 {
		h = 3
	}
	return h
}

func (a *TimelineApp) clampScroll() {
	lh := a.listHeight()
	if a.cursor < a.scrollOffset {
		a.scrollOffset = a.cursor
	}
	if a.cursor >= a.scrollOffset+lh {
		a.scrollOffset = a.cursor - lh + 1
	}
	if a.scrollOffset < 0 {
		a.scrollOffset = 0
	}
}

func (a *TimelineApp) View() string {
	if a.quitting {
		return ""
	}
	innerW := a.width - 2
	if innerW < 16 {
		innerW = 16
	}

	var b strings.Builder

	// Compact header.
	title := headerTitleStyle.Render(" Time Machine ")
	b.WriteString(title + "\n")
	if a.outOfZFS {
		b.WriteString(dimStyle.Render(timelineTruncate("Outside ZFS", innerW)) + "\n")
		b.WriteString(dimStyle.Render(timelineTruncate(a.outOfZFSPath, innerW)) + "\n")
	} else {
		b.WriteString(headerDatasetStyle.Render(timelineTruncate(a.tc.Dataset, innerW)) + "\n")
		b.WriteString(dimStyle.Render(timelineTruncate(timelineDisplayRel(a.tc.RelPath), innerW)) + "\n")
	}
	b.WriteString(strings.Repeat("─", innerW) + "\n")

	// Main timeline body.
	lh := a.listHeight()
	if a.outOfZFS {
		b.WriteString("\n")
		b.WriteString(badgeModifiedStyle.Render(" Not on a ZFS dataset") + "\n\n")
		b.WriteString(dimStyle.Render(" Navigate into a ZFS") + "\n")
		b.WriteString(dimStyle.Render(" path in Yazi to sync.") + "\n")
	} else if a.confirmRestore && a.cursor > 0 && a.cursor <= len(a.snaps) {
		snap := a.snaps[a.cursor-1]
		b.WriteString("\n")
		b.WriteString(badgeModifiedStyle.Render(" Restore current dir?") + "\n")
		b.WriteString(fmt.Sprintf(" From: %s\n", timelineTruncate(snap.Snapshot.Name, innerW-7)))
		b.WriteString(fmt.Sprintf(" To:   %s\n\n", timelineTruncate(timelineDisplayRel(a.tc.RelPath), innerW-7)))
		b.WriteString(badgeAddedStyle.Render(" [y] Confirm  [n] Cancel") + "\n")
	} else if a.loading && len(a.snaps) == 0 {
		b.WriteString(dimStyle.Render(" Loading snapshots...") + "\n")
	} else {
		dateFmt := a.cfg.UI.DateFormat
		if dateFmt == "" {
			dateFmt = "01-02 15:04"
		}
		total := a.totalItems()
		end := a.scrollOffset + lh
		if end > total {
			end = total
		}
		for i := a.scrollOffset; i < end; i++ {
			var line string
			if i == 0 {
				line = " LIVE    (current)"
			} else {
				s := a.snaps[i-1]
				ts := s.Snapshot.CreatedAt.Local().Format(dateFmt)
				line = fmt.Sprintf(" %-7s %s", s.Label, ts)
			}
			line = timelineTruncate(line, innerW)
			if i == a.cursor {
				b.WriteString(selectedRowStyle.Width(innerW).Render(line) + "\n")
			} else if i == 0 {
				b.WriteString(badgeAddedStyle.Render(line) + "\n")
			} else {
				b.WriteString(line + "\n")
			}
		}
	}

	// Pad remaining lines so footer stays anchored.
	renderedLines := strings.Count(b.String(), "\n")
	for renderedLines < a.height-2 {
		b.WriteString("\n")
		renderedLines++
	}

	// Status / Error line.
	if a.errMsg != "" {
		b.WriteString(statusErrorStyle.Render(timelineTruncate("Err: "+a.errMsg, innerW)) + "\n")
	} else if a.status != "" {
		b.WriteString(dimStyle.Render(timelineTruncate(a.status, innerW)) + "\n")
	} else {
		b.WriteString("\n")
	}

	// Compact dynamic key hints.
	hints := a.renderCompactHelp(innerW)
	b.WriteString(hints)

	return lipgloss.NewStyle().Padding(0, 1).Render(b.String())
}

func (a *TimelineApp) renderCompactHelp(maxW int) string {
	want := []config.ActionID{
		config.ActionNavDown,
		config.ActionSnapRestoreDir,
		config.ActionSnapCommit,
		config.ActionQuit,
	}
	var parts []string
	for _, id := range want {
		keys := a.cfg.Keymap.KeysFor(id)
		if len(keys) == 0 {
			continue
		}
		k := config.FormatKeyDisplay(keys[0])
		label := string(id)
		for _, item := range a.cfg.Keymap.HelpItems(config.ScopeSnapshots, config.ScopeNav, config.ScopeGlobal) {
			if item.Action == id {
				label = item.ShortDesc
				break
			}
		}
		parts = append(parts, helpKeyStyle.Render(k)+" "+helpDescStyle.Render(label))
	}
	return timelineTruncate(strings.Join(parts, " "), maxW)
}

func timelineDisplayRel(rel string) string {
	if rel == "" {
		return "/"
	}
	return rel
}

func timelineNormalizeKey(msg tea.KeyMsg) string {
	if msg.Type == tea.KeySpace {
		return " "
	}
	return msg.String()
}

func timelineTruncate(s string, maxW int) string {
	if maxW <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxW {
		return s
	}
	if maxW <= 1 {
		return string(r[:maxW])
	}
	return string(r[:maxW-1]) + "…"
}

func resolveExistingLiveDir(livePath, mountpoint string) string {
	cur := livePath
	for {
		if info, err := os.Stat(cur); err == nil {
			if info.IsDir() {
				return cur
			}
			return filepath.Dir(cur)
		}
		if cur == mountpoint || cur == "/" || cur == "" {
			return mountpoint
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return mountpoint
		}
		cur = parent
	}
}
