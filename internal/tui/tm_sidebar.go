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

func (a *App) tmSelectedDir() string {
	if a.tmCursor == 0 {
		return nearestExistingDir(a.tc.LivePath, a.tc.Mountpoint)
	}
	if snap, ok := a.selectedSnapshot(); ok {
		snapRoot := filepath.Join(a.tc.Mountpoint, ".zfs", "snapshot", snap.Snapshot.Name)
		return nearestExistingDir(snap.SnapPath, snapRoot)
	}
	return nearestExistingDir(a.tc.LivePath, a.tc.Mountpoint)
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
	if a.tmYaziID == "" || a.tmEmitFn == nil {
		return nil
	}
	targetDir := a.tmSelectedDir()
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
	clientID := a.tmYaziID
	emitFn := a.tmEmitFn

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
	ch := make(chan string, 16)
	a.tmCDCh = ch
	clientID := a.tmYaziID

	go func() {
		defer close(ch)
		tm.WatchYaziCD(ctx, clientID, func(dir string) {
			select {
			case ch <- dir:
			case <-ctx.Done():
			}
		})
	}()
	return waitForTMCDCmd(ch)
}

func waitForTMCDCmd(ch <-chan string) tea.Cmd {
	if ch == nil {
		return nil
	}
	return func() tea.Msg {
		dir, ok := <-ch
		if !ok {
			return nil
		}
		return tmYaziCDMsg{dir: dir}
	}
}

func (a *App) handleTMYaziCD(dir string) tea.Cmd {
	var cmds []tea.Cmd
	if a.tmCDCh != nil {
		cmds = append(cmds, waitForTMCDCmd(a.tmCDCh))
	}

	cleanDir := filepath.Clean(dir)
	// Ignore echo from our own `ya emit-to` cd call to prevent feedback loops.
	if a.tmLastEmittedPath != "" && cleanDir == a.tmLastEmittedPath {
		return tea.Batch(cmds...)
	}

	newTC, err := a.engine.ResolveContext(cleanDir)
	if err != nil || newTC.Dataset != a.tc.Dataset {
		return tea.Batch(cmds...)
	}

	relChanged := newTC.RelPath != a.tc.RelPath
	a.tc.RelPath = newTC.RelPath
	a.tc.LivePath = newTC.LivePath
	a.tc.InitialSnap = newTC.InitialSnap
	a.tc.IsDir = true

	if relChanged {
		a.statusMsg = fmt.Sprintf("Synced: %s", displayRelOrRoot(newTC.RelPath))
		cmds = append(cmds, a.loadSnapshotsCmd())
		return tea.Batch(cmds...)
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
	return tea.Batch(cmds...)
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
	rel := displayRelOrRoot(a.tc.RelPath)
	curLabel := "LIVE"
	if snap, ok := a.selectedSnapshot(); ok {
		curLabel = snap.Label
	}
	title := fmt.Sprintf("%s %s %s",
		headerTitleStyle.Render("⏱ TM"),
		headerCompareStyle.Render(curLabel),
		dimStyle.Render(truncateText(rel, maxInt(a.width-lipgloss.Width(curLabel)-8, 6))),
	)
	return headerBarStyle.Width(a.width).Render(title)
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
