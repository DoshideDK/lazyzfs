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

func (a *App) clampTMCursor() {
	total := 1 + len(a.visibleSnapshots())
	a.tmCursor = clampInt(a.tmCursor, 0, maxInt(total-1, 0))
}

func (a *App) tmDesiredAndFloorDir() (desired, floor string) {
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
	desired, floor := a.tmDesiredAndFloorDir()
	return nearestExistingDir(desired, floor)
}

// tmSelectedTarget resolves the directory and optional file/subdir path to reveal in Yazi.
// When the desired directory exists and contains the previously hovered entry (tmHoveredName),
// revealPath is returned so Yazi lands precisely on that file. Otherwise it falls back to cd
// on the nearest existing directory and sets isFallback=true so auto-hover doesn't clobber
// tmHoveredName.
func (a *App) tmSelectedTarget() (targetDir, revealPath string, isFallback bool) {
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
	a.syncTMCWDFile()
	return tea.Batch(cmds...)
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
	return a.emitSelectedTMDirCmd()
}

func (a *App) scheduleTMEmit() tea.Cmd {
	if a.tmYaziID == "" {
		return nil
	}
	if a.debounceDelay <= 0 {
		return a.emitSelectedTMDirCmd()
	}
	if a.tmEmitCancel != nil {
		a.tmEmitCancel()
	}
	a.tmEmitDebounceID++
	id := a.tmEmitDebounceID
	delay := a.debounceDelay
	return tea.Tick(delay, func(time.Time) tea.Msg {
		return tmEmitDebounceMsg{id: id}
	})
}

func (a *App) emitSelectedTMDirCmd() tea.Cmd {
	if a.tmYaziID == "" || (a.tmEmitFn == nil && a.tmRevealFn == nil) {
		return nil
	}
	targetDir, revealPath, isFallback := a.tmSelectedTarget()
	if targetDir == "" {
		return nil
	}
	if a.tmEmitCancel != nil {
		a.tmEmitCancel()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	a.tmEmitCancel = cancel

	cleanTarget := filepath.Clean(targetDir)
	a.tmLastEmittedPath = cleanTarget
	a.syncTMCWDFile()
	if isFallback {
		a.tmFallbackDir = cleanTarget
		a.tmFallbackAutoHover = ""
	} else {
		a.tmFallbackDir = ""
		a.tmFallbackAutoHover = ""
	}

	clientID := a.tmYaziID
	emitFn := a.tmEmitFn
	revealFn := a.tmRevealFn

	if revealPath != "" && revealFn != nil {
		cleanReveal := filepath.Clean(revealPath)
		return func() tea.Msg {
			defer cancel()
			err := revealFn(ctx, clientID, cleanReveal)
			return tmEmitDoneMsg{err: err}
		}
	}
	if emitFn == nil {
		cancel()
		return nil
	}
	return func() tea.Msg {
		defer cancel()
		err := emitFn(ctx, clientID, cleanTarget)
		return tmEmitDoneMsg{err: err}
	}
}

func (a *App) focusRightYaziCmd() tea.Cmd {
	if a.tmTmuxSocket == "" || a.tmFocusRightFn == nil {
		return nil
	}
	sock := a.tmTmuxSocket
	focusFn := a.tmFocusRightFn
	return func() tea.Msg {
		_ = focusFn(sock)
		return nil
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

	go func() {
		defer close(ch)
		tm.WatchYaziEvents(ctx, clientID, func(ev tm.YaziEvent) {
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
	switch ev.Kind {
	case tm.YaziEventCD:
		if cmd := a.processTMYaziCD(ev.URL); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case tm.YaziEventHover:
		a.processTMYaziHover(ev.URL)
	}
	a.syncTMCWDFile()
	return tea.Batch(cmds...)
}

func (a *App) handleTMYaziCD(dir string) tea.Cmd {
	return a.processTMYaziCD(dir)
}

func (a *App) processTMYaziCD(dir string) tea.Cmd {
	cleanDir := filepath.Clean(dir)
	// Ignore echo from our own `ya emit-to` cd/reveal call to prevent feedback loops.
	if a.tmLastEmittedPath != "" && cleanDir == a.tmLastEmittedPath {
		return nil
	}

	newTC, err := a.engine.ResolveContext(cleanDir)
	if err != nil || newTC.Dataset != a.tc.Dataset {
		return nil
	}

	relChanged := newTC.RelPath != a.tc.RelPath
	a.tc.RelPath = newTC.RelPath
	a.tc.LivePath = newTC.LivePath
	a.tc.InitialSnap = newTC.InitialSnap
	a.tc.IsDir = true

	if relChanged {
		a.tmHoveredName = ""
		a.tmFallbackDir = ""
		a.tmFallbackAutoHover = ""
		a.syncTMCWDFile()
		a.statusMsg = fmt.Sprintf("Synced: %s", displayRelOrRoot(newTC.RelPath))
		return a.loadSnapshotsCmd()
	}

	// Same RelPath, different snapshot or LIVE: move sidebar cursor to match Yazi.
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
	a.syncTMCWDFile()
	return nil
}

func (a *App) processTMYaziHover(hoveredPath string) {
	if strings.TrimSpace(hoveredPath) == "" {
		return
	}
	cleanPath := filepath.Clean(hoveredPath)
	dir := filepath.Dir(cleanPath)
	base := filepath.Base(cleanPath)
	if base == "" || base == "." || base == "/" {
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
	if dir == desired {
		a.tmHoveredName = base
		return
	}
	// Fallback check via ResolveContext in case hover arrived while viewing LIVE or another snap of same RelPath.
	if newTC, err := a.engine.ResolveContext(dir); err == nil && newTC.Dataset == a.tc.Dataset && newTC.RelPath == a.tc.RelPath {
		a.tmHoveredName = base
	}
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

func (a *App) syncTMCWDFile() {
	if a.cwdFile == "" {
		return
	}
	if !a.tmFollowCWD {
		_ = os.WriteFile(a.cwdFile, nil, 0o600)
		return
	}
	target := strings.TrimSpace(a.tmSelectedDir())
	if target == "" {
		return
	}
	_ = os.WriteFile(a.cwdFile, []byte(target), 0o600)
}

func (a *App) toggleTMFollowCWD() {
	a.tmFollowCWD = !a.tmFollowCWD
	a.syncTMCWDFile()
	if a.tmFollowCWD {
		a.statusMsg = "Exit cd: ON (shell will cd to Yazi dir)"
	} else {
		a.statusMsg = "Exit cd: OFF (shell stays in original dir)"
	}
}

func (a *App) tmCDButtonText() string {
	if a.tmFollowCWD {
		return "[cd:on]"
	}
	return "[cd:off]"
}

func (a *App) tmCDButtonStartX() int {
	btnW := len(a.tmCDButtonText())
	// Header has 1-col right padding; allow clicking from 1 col left of button to right edge.
	return maxInt(a.width-btnW-2, 0)
}

func (a *App) renderTMHeader() string {
	rel := displayRelOrRoot(a.tc.RelPath)
	curLabel := "LIVE"
	if snap, ok := a.selectedSnapshot(); ok {
		curLabel = snap.Label
	}
	btnText := a.tmCDButtonText()
	var btnRendered string
	if a.tmFollowCWD {
		btnRendered = badgeAddedStyle.Render(btnText)
	} else {
		btnRendered = dimStyle.Render(btnText)
	}

	prefix := fmt.Sprintf("%s %s",
		headerTitleStyle.Render("⏱ TM"),
		headerCompareStyle.Render(curLabel),
	)
	innerW := maxInt(a.width-2, 10) // headerBarStyle has Padding(0, 1)
	btnW := lipgloss.Width(btnRendered)
	prefixW := lipgloss.Width(prefix)
	relMax := innerW - prefixW - btnW - 2
	left := prefix
	if relMax >= 4 {
		left += " " + dimStyle.Render(truncateText(rel, relMax))
	}
	gap := maxInt(innerW-lipgloss.Width(left)-btnW, 1)
	row := left + strings.Repeat(" ", gap) + btnRendered
	return headerBarStyle.Width(a.width).Render(row)
}

func (a *App) renderTMSidebarPane(width, height int) string {
	innerW := maxInt(width-2, 10)
	innerH := maxInt(height-2, 1)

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
