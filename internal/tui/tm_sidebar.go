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

	"github.com/DoshideDK/lazyzfs/internal/config"
	"github.com/DoshideDK/lazyzfs/internal/tm"
)

func (a *App) activeTMYaziID() string {
	if a.tmActiveYaziID != "" {
		return a.tmActiveYaziID
	}
	return a.tmYaziID
}

func (a *App) clampTMCursor() {
	total := 1 + len(a.visibleSnapshots())
	a.tmCursor = clampInt(a.tmCursor, 0, maxInt(total-1, 0))
}

func (a *App) tmDesiredAndFloorDir() (desired, floor string) {
	if a.tmNonZFS {
		clean := filepath.Clean(a.tmNonZFSDir)
		return clean, clean
	}
	if a.tmCursor == 0 {
		return filepath.Clean(a.tc.LivePath), filepath.Clean(a.tc.Mountpoint)
	}
	if snap, ok := a.selectedSnapshot(); ok {
		snapRoot := filepath.Join(a.tc.Mountpoint, ".zfs", "snapshot", snap.Snapshot.Name)
		return filepath.Clean(snap.SnapPath), filepath.Clean(snapRoot)
	}
	return filepath.Clean(a.tc.LivePath), filepath.Clean(a.tc.Mountpoint)
}

func (a *App) tmSelectedDir() string {
	if a.tmNonZFS {
		return a.tmNonZFSDir
	}
	desired, floor := a.tmDesiredAndFloorDir()
	return nearestExistingDir(desired, floor)
}

// tmSelectedTarget resolves the directory and optional file/subdir path to reveal in Yazi.
// When the desired directory exists and contains the previously hovered entry (tmHoveredName),
// revealPath is returned so Yazi lands precisely on that file. Otherwise it falls back to cd
// on the nearest existing directory and sets isFallback=true so auto-hover doesn't clobber
// tmHoveredName.
func (a *App) tmSelectedTarget() (targetDir, revealPath string, isFallback bool) {
	if a.tmNonZFS {
		return "", "", false
	}
	desired, floor := a.tmDesiredAndFloorDir()
	targetDir = nearestExistingDir(desired, floor)
	if targetDir == "" {
		return "", "", false
	}
	cleanTarget := filepath.Clean(targetDir)
	if cleanTarget != desired {
		// Desired subdirectory does not exist in this snapshot; fell back to an ancestor.
		return cleanTarget, "", true
	}
	if a.tmHoveredName == "" {
		return cleanTarget, "", false
	}
	candidate := filepath.Join(cleanTarget, a.tmHoveredName)
	if _, err := os.Lstat(candidate); err == nil {
		return cleanTarget, candidate, false
	}
	// Target file/subdir doesn't exist in this snapshot; cd to directory and preserve tmHoveredName.
	return cleanTarget, "", true
}

func (a *App) onTMSnapshotsLoaded() tea.Cmd {
	a.tmCursor = 0
	if a.tc.InitialSnap != "" {
		for i, s := range a.snapshots {
			if s.Snapshot.Name == a.tc.InitialSnap {
				a.tmCursor = i + 1
				break
			}
		}
	}
	var cmds []tea.Cmd
	if a.changedOnly && len(a.snapshots) > 0 {
		targetRel := a.changedFilterTargetRel()
		if cached, ok := a.changedSnapCache[targetRel]; ok {
			a.changedSnapNames = cached
			a.changedLoading = false
			// Re-locate InitialSnap in filtered list if present.
			if a.tc.InitialSnap != "" {
				a.tmCursor = 0
				for i, s := range a.visibleSnapshots() {
					if s.Snapshot.Name == a.tc.InitialSnap {
						a.tmCursor = i + 1
						break
					}
				}
			}
		} else {
			a.changedSnapNames = nil
			a.changedLoading = true
			cmds = append(cmds, a.loadChangedSnapsCmd())
		}
	}
	return tea.Batch(cmds...)
}

const (
	tmEmitEchoTTL        = 1500 * time.Millisecond
	tmPendingRevealGrace = 600 * time.Millisecond
)

func (a *App) effectiveTMDebounceDelay() time.Duration {
	// Respect debounceDelay == 0 (used by unit tests for synchronous execution).
	if a.debounceDelay <= 0 {
		return 0
	}
	if a.tmDebounceDelay > 0 {
		return a.tmDebounceDelay
	}
	return a.debounceDelay
}

func (a *App) recordTMEmitPath(cleanDir string) {
	if cleanDir == "" {
		return
	}
	now := time.Now()
	if a.tmRecentEmits == nil {
		a.tmRecentEmits = make(map[string]time.Time)
	}
	for k, ts := range a.tmRecentEmits {
		if now.Sub(ts) > tmEmitEchoTTL {
			delete(a.tmRecentEmits, k)
		}
	}
	a.tmRecentEmits[cleanDir] = now
}

func (a *App) isRecentTMEmitEcho(cleanDir string) bool {
	if cleanDir == "" {
		return false
	}
	if a.tmLastEmittedPath != "" && cleanDir == a.tmLastEmittedPath {
		return true
	}
	if a.tmRecentEmits == nil {
		return false
	}
	ts, ok := a.tmRecentEmits[cleanDir]
	if !ok {
		return false
	}
	if time.Since(ts) <= tmEmitEchoTTL {
		return true
	}
	delete(a.tmRecentEmits, cleanDir)
	return false
}

func (a *App) onTMChangedSnapsLoaded(prevSnapName string) tea.Cmd {
	if a.tmCursor == 0 {
		return nil
	}
	visible := a.visibleSnapshots()
	if prevSnapName != "" {
		for i, s := range visible {
			if s.Snapshot.Name == prevSnapName {
				a.tmCursor = i + 1
				return nil
			}
		}
	}
	a.clampTMCursor()
	return a.scheduleTMEmit()
}

func (a *App) scheduleTMEmit() tea.Cmd {
	if a.activeTMYaziID() == "" || a.tmNonZFS {
		return nil
	}
	delay := a.effectiveTMDebounceDelay()
	if delay <= 0 {
		return a.emitSelectedTMDirCmd()
	}
	if a.tmEmitCancel != nil {
		a.tmEmitCancel()
		a.tmEmitCancel = nil
	}
	a.tmEmitDebounceID++
	id := a.tmEmitDebounceID
	return tea.Tick(delay, func(time.Time) tea.Msg {
		return tmEmitDebounceMsg{id: id}
	})
}

func (a *App) emitSelectedTMDirCmd() tea.Cmd {
	clientID := a.activeTMYaziID()
	if clientID == "" || a.tmNonZFS || (a.tmEmitFn == nil && a.tmRevealFn == nil) {
		return nil
	}
	targetDir, revealPath, isFallback := a.tmSelectedTarget()
	if targetDir == "" {
		return nil
	}

	cleanTarget := filepath.Clean(targetDir)
	cleanReveal := ""
	if revealPath != "" {
		cleanReveal = filepath.Clean(revealPath)
	}

	// Skip redundant emit when already synced to the exact same target & reveal path.
	if cleanTarget == a.tmLastEmittedPath && cleanReveal == a.tmLastEmittedReveal {
		return nil
	}

	if a.tmEmitCancel != nil {
		a.tmEmitCancel()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	a.tmEmitCancel = cancel
	a.tmEmitReqID++
	reqID := a.tmEmitReqID

	a.tmLastEmittedPath = cleanTarget
	a.tmLastEmittedReveal = cleanReveal
	a.recordTMEmitPath(cleanTarget)

	if isFallback {
		a.tmFallbackDir = cleanTarget
		a.tmFallbackAutoHover = ""
		a.tmPendingRevealDir = ""
		a.tmPendingRevealName = ""
	} else {
		a.tmFallbackDir = ""
		a.tmFallbackAutoHover = ""
		if cleanReveal != "" {
			a.tmPendingRevealDir = cleanTarget
			a.tmPendingRevealName = filepath.Base(cleanReveal)
			a.tmPendingRevealUntil = time.Now().Add(tmPendingRevealGrace)
		} else {
			a.tmPendingRevealDir = ""
			a.tmPendingRevealName = ""
		}
	}

	emitFn := a.tmEmitFn
	revealFn := a.tmRevealFn

	if cleanReveal != "" && revealFn != nil {
		return func() tea.Msg {
			defer cancel()
			err := revealFn(ctx, clientID, cleanReveal)
			return tmEmitDoneMsg{reqID: reqID, canceled: ctx.Err() != nil, err: err}
		}
	}
	if emitFn == nil {
		cancel()
		return nil
	}
	return func() tea.Msg {
		defer cancel()
		err := emitFn(ctx, clientID, cleanTarget)
		return tmEmitDoneMsg{reqID: reqID, canceled: ctx.Err() != nil, err: err}
	}
}

func (a *App) focusRightYaziCmd() tea.Cmd {
	if (a.tmTmuxSocket == "" && a.tmTmuxPane == "") || a.tmFocusRightFn == nil {
		return nil
	}
	sock := a.tmTmuxSocket
	pane := a.tmTmuxPane
	focusFn := a.tmFocusRightFn
	return func() tea.Msg {
		_ = focusFn(sock, pane)
		return nil
	}
}

// quitTMYaziIfOuterTmux gracefully exits the paired Yazi instance when the sidebar is running
// in a native outer-tmux split (where there is no ephemeral tmux kill-server hook).
func (a *App) quitTMYaziIfOuterTmux() {
	if a.tmTmuxSocket != "" || a.tmTmuxPane == "" || a.tmQuitFn == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if activeID := a.activeTMYaziID(); activeID != "" {
		_ = a.tmQuitFn(ctx, activeID)
		if a.tmYaziID != "" && a.tmYaziID != activeID {
			_ = a.tmQuitFn(ctx, a.tmYaziID)
		}
	}
}

func (a *App) startTMWatcherCmd() tea.Cmd {
	if a.tmYaziID == "" {
		return nil
	}
	if a.tmWatchCancel != nil {
		a.tmWatchCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.tmWatchCancel = cancel
	ch := make(chan tm.YaziEvent, 32)
	a.tmEventCh = ch
	clientID := a.tmYaziID
	tmuxSocket := a.tmTmuxSocket
	tmuxPane := a.tmTmuxPane

	go func() {
		defer close(ch)
		tm.WatchYaziEventsWithPane(ctx, clientID, tmuxSocket, tmuxPane, func(ev tm.YaziEvent) {
			select {
			case ch <- ev:
			case <-ctx.Done():
			}
		})
	}()
	return waitForTMEventCmd(ch)
}

func waitForTMEventCmd(ch <-chan tm.YaziEvent) tea.Cmd {
	if ch == nil {
		return nil
	}
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			return nil
		}
		return tmYaziEventMsg{ev: ev}
	}
}

func (a *App) handleTMYaziEvent(ev tm.YaziEvent) tea.Cmd {
	var cmds []tea.Cmd
	if a.tmEventCh != nil {
		cmds = append(cmds, waitForTMEventCmd(a.tmEventCh))
	}
	if ev.SenderID != "" && ev.SenderID != a.tmActiveYaziID {
		a.tmActiveYaziID = ev.SenderID
	}
	switch ev.Kind {
	case tm.YaziEventCD, tm.YaziEventPaneCWD:
		if cmd := a.processTMYaziCD(ev.URL); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case tm.YaziEventHover:
		a.processTMYaziHover(ev.URL)
	}
	return tea.Batch(cmds...)
}

func (a *App) handleTMYaziCD(dir string) tea.Cmd {
	return a.processTMYaziCD(dir)
}

func (a *App) processTMYaziCD(dir string) tea.Cmd {
	if strings.TrimSpace(dir) == "" {
		return nil
	}
	cleanDir := filepath.Clean(dir)
	// Ignore echoes from our own recent `ya emit-to` cd/reveal calls to prevent cursor bounce.
	if a.isRecentTMEmitEcho(cleanDir) {
		return nil
	}

	newTC, err := a.engine.ResolveContext(cleanDir)
	if err != nil {
		// Yazi navigated outside any ZFS dataset (e.g., via zoxide to /tmp or ~/.config).
		a.tmNonZFS = true
		a.tmNonZFSDir = cleanDir
		a.snapshots = nil
		a.changedSnapNames = nil
		a.changedLoading = false
		a.tmCursor = 0
		a.tmHoveredName = ""
		a.tmFallbackDir = ""
		a.tmFallbackAutoHover = ""
		a.tmLastEmittedPath = ""
		a.tmLastEmittedReveal = ""
		a.tmPendingRevealDir = ""
		a.tmPendingRevealName = ""
		a.statusMsg = "Non-ZFS path"
		return nil
	}

	wasNonZFS := a.tmNonZFS
	datasetChanged := newTC.Dataset != a.tc.Dataset
	relChanged := newTC.RelPath != a.tc.RelPath

	a.tmNonZFS = false
	a.tmNonZFSDir = ""

	if datasetChanged || wasNonZFS {
		a.tc = newTC
		a.tc.IsDir = true
		a.changedSnapCache = make(map[string]map[string]bool)
		a.snapshots = nil
		a.changedSnapNames = nil
		a.tmCursor = 0
		a.tmHoveredName = ""
		a.tmFallbackDir = ""
		a.tmFallbackAutoHover = ""
		a.tmLastEmittedPath = ""
		a.tmLastEmittedReveal = ""
		a.tmPendingRevealDir = ""
		a.tmPendingRevealName = ""
		a.statusMsg = fmt.Sprintf("Dataset: %s (%s)", newTC.Dataset, newTC.LivePath)
		return a.loadSnapshotsCmd()
	}

	a.tc.RelPath = newTC.RelPath
	a.tc.LivePath = newTC.LivePath
	a.tc.InitialSnap = newTC.InitialSnap
	a.tc.IsDir = true

	if relChanged {
		a.tmHoveredName = ""
		a.tmFallbackDir = ""
		a.tmFallbackAutoHover = ""
		a.statusMsg = fmt.Sprintf("Synced: %s", newTC.LivePath)
		return a.loadSnapshotsCmd()
	}

	// Same dataset & RelPath, different snapshot or LIVE: move sidebar cursor to match Yazi.
	if newTC.InitialSnap == "" {
		a.tmCursor = 0
	} else {
		for i, s := range a.visibleSnapshots() {
			if s.Snapshot.Name == newTC.InitialSnap {
				a.tmCursor = i + 1
				break
			}
		}
	}
	return nil
}

func (a *App) processTMYaziHover(hoveredPath string) {
	if a.tmNonZFS || strings.TrimSpace(hoveredPath) == "" {
		return
	}
	cleanPath := filepath.Clean(hoveredPath)
	dir := filepath.Dir(cleanPath)
	base := filepath.Base(cleanPath)
	if base == "" || base == "." || base == "/" {
		return
	}

	if a.tmPendingRevealDir != "" && dir == a.tmPendingRevealDir && time.Now().Before(a.tmPendingRevealUntil) {
		if base == a.tmPendingRevealName {
			// Reveal landed on the intended item; clear pending guard and accept.
			a.tmPendingRevealDir = ""
			a.tmPendingRevealName = ""
			a.tmHoveredName = base
			return
		}
		// Suppress transient first-entry auto-hover emitted by Yazi right before reveal lands.
		return
	}

	// When we fell back to `cd` (because the desired file/subdir was missing in this snapshot),
	// Yazi automatically hovers the first entry (often emitting duplicate hover lines). Ignore
	// that initial auto-hover so tmHoveredName stays intact when stepping back to snapshots
	// where the original file exists. If the user manually moves the cursor to a DIFFERENT item
	// inside the fallback directory, accept it as the new tracked file.
	if a.tmFallbackDir != "" && dir == a.tmFallbackDir {
		if a.tmFallbackAutoHover == "" {
			a.tmFallbackAutoHover = base
			return
		}
		if base == a.tmFallbackAutoHover {
			return
		}
		// User manually moved cursor inside the fallback dir.
		desired, _ := a.tmDesiredAndFloorDir()
		if dir == desired {
			a.tmHoveredName = base
			a.tmFallbackDir = ""
			a.tmFallbackAutoHover = ""
		}
		return
	}

	desired, _ := a.tmDesiredAndFloorDir()
	if dir == desired || a.tmDirMatchesCurrentRel(dir) {
		a.tmHoveredName = base
	}
}

// tmDirMatchesCurrentRel checks in pure memory (zero subprocess calls) whether dir is either
// the current LivePath or `<Mountpoint>/.zfs/snapshot/<anySnap><RelPath>`.
func (a *App) tmDirMatchesCurrentRel(dir string) bool {
	if a.tc.Mountpoint == "" {
		return false
	}
	cleanDir := filepath.Clean(dir)
	if cleanDir == filepath.Clean(a.tc.LivePath) {
		return true
	}
	snapPrefix := filepath.Join(filepath.Clean(a.tc.Mountpoint), ".zfs", "snapshot") + string(os.PathSeparator)
	if !strings.HasPrefix(cleanDir, snapPrefix) {
		return false
	}
	rest := strings.TrimPrefix(cleanDir, snapPrefix)
	var rel string
	if idx := strings.IndexByte(rest, os.PathSeparator); idx >= 0 {
		rel = "/" + filepath.ToSlash(rest[idx+1:])
	}
	return normalizeRelPath(rel) == normalizeRelPath(a.tc.RelPath)
}

func displayRelOrRoot(rel string) string {
	if rel == "" {
		return "/"
	}
	return rel
}

func nearestExistingDir(target, floor string) string {
	if target == "" {
		return floor
	}
	cur := filepath.Clean(target)
	floor = filepath.Clean(floor)
	for {
		if info, err := os.Stat(cur); err == nil {
			if info.IsDir() {
				return cur
			}
			return filepath.Dir(cur)
		}
		if cur == floor || len(cur) <= len(floor) {
			return floor
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return floor
		}
		cur = parent
	}
}

func (a *App) renderTMHeader() string {
	if a.tmNonZFS {
		title := fmt.Sprintf("%s %s %s",
			headerTitleStyle.Render("⏱ TM"),
			headerCompareStyle.Render("NON-ZFS"),
			dimStyle.Render(truncateText(a.tmNonZFSDir, maxInt(a.width-16, 6))),
		)
		return headerBarStyle.Width(a.width).Render(title)
	}
	pathLabel := a.tc.LivePath
	if pathLabel == "" {
		pathLabel = displayRelOrRoot(a.tc.RelPath)
	}
	curLabel := "LIVE"
	if snap, ok := a.selectedSnapshot(); ok {
		curLabel = snap.Label
	}
	title := fmt.Sprintf("%s %s %s",
		headerTitleStyle.Render("⏱ TM"),
		headerCompareStyle.Render(curLabel),
		dimStyle.Render(truncateText(pathLabel, maxInt(a.width-lipgloss.Width(curLabel)-8, 6))),
	)
	return headerBarStyle.Width(a.width).Render(title)
}

func (a *App) renderTMSidebarPane(width, height int) string {
	innerW := maxInt(width-2, 10)
	innerH := maxInt(height-2, 1)

	if a.tmNonZFS {
		lines := []string{
			"",
			dimStyle.Render(truncateText(" Not inside a ZFS dataset", innerW)),
			dimStyle.Render(truncateText(" "+a.tmNonZFSDir, innerW)),
			"",
			dimStyle.Render(truncateText(" Navigate to any ZFS path", innerW)),
			dimStyle.Render(truncateText(" in Yazi to resume sync.", innerW)),
		}
		return renderLazygitBox("Timeline (non-ZFS)", "0/0", lines, width, height, true)
	}

	snaps := a.visibleSnapshots()
	titleText := "Timeline"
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

	total := 1 + len(snaps)
	start, end := visibleWindow(a.tmCursor, total, innerH)
	dateFmt := a.cfg.UI.DateFormat
	if dateFmt == "" {
		dateFmt = "01-02 15:04"
	}

	var lines []string
	for idx := start; idx < end; idx++ {
		selected := idx == a.tmCursor
		if idx == 0 {
			if selected {
				row := truncateText(" ● LIVE (current)", innerW)
				lines = append(lines, selectedRowStyle.Width(innerW).Render(row))
			} else {
				lines = append(lines, fmt.Sprintf(" %s %s", lipgloss.NewStyle().Foreground(colorGreen).Render("●"), normalRowStyle.Render("LIVE (current)")))
			}
			continue
		}

		s := snaps[idx-1]
		ts := ""
		if !s.Snapshot.CreatedAt.IsZero() {
			ts = s.Snapshot.CreatedAt.Local().Format(dateFmt)
		}
		if selected {
			raw := fmt.Sprintf("   %-7s %s", s.Label, ts)
			if innerW >= 34 && s.Snapshot.Name != "" {
				raw += "  " + s.Snapshot.Name
			} else if ts == "" {
				raw = fmt.Sprintf("   %-7s %s", s.Label, s.Snapshot.Name)
			}
			row := truncateText(raw, innerW)
			lines = append(lines, selectedRowStyle.Width(innerW).Render(row))
			continue
		}

		refStr := snapRefStyle.Render(fmt.Sprintf("%-7s", s.Label))
		var rest string
		if ts != "" {
			rest = snapTimeStyle.Render(ts)
			used := 3 + 7 + 1 + len(ts)
			if innerW-used >= 8 && s.Snapshot.Name != "" {
				rest += "  " + dimStyle.Render(truncateText(s.Snapshot.Name, innerW-used-2))
			}
		} else {
			rest = normalRowStyle.Render(truncateText(s.Snapshot.Name, maxInt(innerW-11, 4)))
		}
		lines = append(lines, fmt.Sprintf("   %s %s", refStr, rest))
	}

	return renderLazygitBox(titleText, formatCounter(a.tmCursor, total), lines, width, height, true)
}

func (a *App) renderTMHelpBar() string {
	// Render dynamically from Keymap plus the F6 pane-toggle hint.
	items := a.cfg.Keymap.HelpItems(config.ScopeSnapshots, config.ScopeGlobal)
	var parts []string
	usedW := 1
	sep := "  "
	sepW := 2

	addSeg := func(key, desc string) bool {
		seg := helpKeyStyle.Render(key+":") + " " + helpDescStyle.Render(desc)
		segW := lipgloss.Width(seg)
		addW := segW
		if len(parts) > 0 {
			addW += sepW
		}
		if usedW+addW > a.width {
			return false
		}
		parts = append(parts, seg)
		usedW += addW
		return true
	}

	addSeg("[/]", "older/newer")
	addSeg("F6/Tab", "yazi")
	for _, item := range items {
		if len(item.Keys) == 0 {
			continue
		}
		if !addSeg(item.Keys[0], item.ShortDesc) {
			break
		}
	}
	return " " + strings.Join(parts, sep)
}
