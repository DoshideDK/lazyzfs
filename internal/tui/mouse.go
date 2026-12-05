package tui

import (
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/DoshideDK/lazyzfs/internal/config"
	"github.com/DoshideDK/lazyzfs/internal/core"
)

const (
	doubleClickThreshold = 400 * time.Millisecond
	previewWheelLines    = 3
	previewWheelCols     = 4
)

type rect struct {
	x, y, w, h int
}

func (r rect) contains(x, y int) bool {
	return r.w > 0 && r.h > 0 && x >= r.x && x < r.x+r.w && y >= r.y && y < r.y+r.h
}

func (r rect) innerHeight() int {
	return maxInt(r.h-2, 1)
}

// innerRow maps a screen Y coordinate inside the bordered box to a 0-based content row.
func (r rect) innerRow(y int) (int, bool) {
	if r.h < 3 {
		return 0, false
	}
	if y <= r.y || y >= r.y+r.h-1 {
		return 0, false
	}
	return y - (r.y + 1), true
}

type paneLayout struct {
	snapshots  rect
	files      rect
	history    rect
	preview    rect
	tmTimeline rect
}

func (a *App) computeLayout() paneLayout {
	bodyY := 1 // header occupies row 0
	bodyH := a.bodyHeight()

	if a.tmSidebar {
		return paneLayout{
			tmTimeline: rect{x: 0, y: bodyY, w: a.width, h: bodyH},
		}
	}
	if a.fullscreenPreview {
		return paneLayout{
			preview: rect{x: 0, y: bodyY, w: a.width, h: bodyH},
		}
	}

	leftW := a.leftWidth()
	rightW := maxInt(a.width-leftW, 20)

	if a.view == viewHistory {
		return paneLayout{
			history: rect{x: 0, y: bodyY, w: leftW, h: bodyH},
			preview: rect{x: leftW, y: bodyY, w: rightW, h: bodyH},
		}
	}

	snapH := maxInt(bodyH/2, 4)
	filesH := maxInt(bodyH-snapH, 4)
	return paneLayout{
		snapshots: rect{x: 0, y: bodyY, w: leftW, h: snapH},
		files:     rect{x: 0, y: bodyY + snapH, w: leftW, h: filesH},
		preview:   rect{x: leftW, y: bodyY, w: rightW, h: bodyH},
	}
}

func (a *App) checkDoubleClick(pane focusPane, idx int) bool {
	now := time.Now()
	if a.lastClickPane == pane && a.lastClickIdx == idx && !a.lastClickTime.IsZero() && now.Sub(a.lastClickTime) <= doubleClickThreshold {
		a.lastClickTime = time.Time{}
		return true
	}
	a.lastClickTime = now
	a.lastClickPane = pane
	a.lastClickIdx = idx
	return false
}

func (a *App) handleMouseMsg(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	if !a.cfg.UI.Mouse {
		return a, nil
	}

	if a.activeModal != modalNone {
		return a.handleModalMouse(msg)
	}

	// Only handle press events (wheel events also arrive with ActionPress).
	if msg.Action != tea.MouseActionPress {
		return a, nil
	}

	// Dismiss inline search on mouse click outside the status/search bar.
	if a.searching && msg.Button == tea.MouseButtonLeft {
		a.searching = false
		a.searchInput.Blur()
	}

	layout := a.computeLayout()

	// Time Machine sidebar mode.
	if a.tmSidebar {
		// Clickable [cd:off]/[cd:on] toggle button in the top header row.
		if msg.Y == 0 && msg.Button == tea.MouseButtonLeft && msg.X >= a.tmCDButtonStartX() {
			a.toggleTMFollowCWD()
			return a, nil
		}
		if !layout.tmTimeline.contains(msg.X, msg.Y) {
			return a, nil
		}
		return a.handleTMSidebarMouse(msg, layout.tmTimeline)
	}

	// Handle wheel scrolling based on hovered pane (hover-to-scroll).
	switch msg.Button {
	case tea.MouseButtonWheelUp, tea.MouseButtonWheelDown, tea.MouseButtonWheelLeft, tea.MouseButtonWheelRight:
		return a.handleWheelMouse(msg, layout)
	}

	if msg.Button != tea.MouseButtonLeft {
		return a, nil
	}

	// Left-click dispatch by pane.
	if layout.preview.contains(msg.X, msg.Y) {
		a.focus = panePreview
		// Double-click preview top border to toggle fullscreen zoom.
		if msg.Y == layout.preview.y && a.checkDoubleClick(panePreview, -1) {
			return a.dispatchAction(config.ActionPreviewFullscreen)
		}
		return a, nil
	}

	if a.view == viewHistory && layout.history.contains(msg.X, msg.Y) {
		return a.handleHistoryPaneClick(msg, layout.history)
	}

	if layout.snapshots.contains(msg.X, msg.Y) {
		return a.handleSnapshotsPaneClick(msg, layout.snapshots)
	}

	if layout.files.contains(msg.X, msg.Y) {
		return a.handleFilesPaneClick(msg, layout.files)
	}

	return a, nil
}

func (a *App) handleTMSidebarMouse(msg tea.MouseMsg, r rect) (tea.Model, tea.Cmd) {
	total := 1 + len(a.visibleSnapshots())
	switch msg.Button {
	case tea.MouseButtonWheelUp:
		if a.tmCursor > 0 {
			a.tmCursor--
			return a, a.scheduleTMEmit()
		}
		return a, nil
	case tea.MouseButtonWheelDown:
		if a.tmCursor < total-1 {
			a.tmCursor++
			return a, a.scheduleTMEmit()
		}
		return a, nil
	case tea.MouseButtonLeft:
		row, ok := r.innerRow(msg.Y)
		if !ok {
			return a, nil
		}
		start, end := visibleWindow(a.tmCursor, total, r.innerHeight())
		idx := start + row
		if idx < start || idx >= end {
			return a, nil
		}
		dbl := a.checkDoubleClick(paneSnapshots, idx)
		var cmds []tea.Cmd
		if idx != a.tmCursor {
			a.tmCursor = idx
			if cmd := a.emitSelectedTMDirCmd(); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
		if dbl {
			if cmd := a.focusRightYaziCmd(); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
		return a, tea.Batch(cmds...)
	}
	return a, nil
}

func (a *App) handleWheelMouse(msg tea.MouseMsg, layout paneLayout) (tea.Model, tea.Cmd) {
	if layout.preview.contains(msg.X, msg.Y) {
		switch msg.Button {
		case tea.MouseButtonWheelUp:
			if msg.Shift {
				a.previewVP.ScrollLeft(previewWheelCols)
			} else {
				a.previewVP.ScrollUp(previewWheelLines)
			}
		case tea.MouseButtonWheelDown:
			if msg.Shift {
				a.previewVP.ScrollRight(previewWheelCols)
			} else {
				a.previewVP.ScrollDown(previewWheelLines)
			}
		case tea.MouseButtonWheelLeft:
			a.previewVP.ScrollLeft(previewWheelCols)
		case tea.MouseButtonWheelRight:
			a.previewVP.ScrollRight(previewWheelCols)
		}
		return a, nil
	}

	delta := 0
	switch msg.Button {
	case tea.MouseButtonWheelUp:
		delta = -1
	case tea.MouseButtonWheelDown:
		delta = 1
	default:
		return a, nil
	}

	if a.view == viewHistory && layout.history.contains(msg.X, msg.Y) {
		vers := a.visibleHistoryVersions()
		if len(vers) == 0 {
			return a, nil
		}
		next := clampInt(a.historyCursor+delta, 0, len(vers)-1)
		if next != a.historyCursor {
			a.historyCursor = next
			return a, a.schedulePreviewLoad()
		}
		return a, nil
	}

	if layout.snapshots.contains(msg.X, msg.Y) {
		snaps := a.visibleSnapshots()
		if len(snaps) == 0 {
			return a, nil
		}
		next := clampInt(a.snapCursor+delta, 0, len(snaps)-1)
		if next != a.snapCursor {
			a.snapCursor = next
			return a, a.scheduleDiffLoad()
		}
		return a, nil
	}

	if layout.files.contains(msg.X, msg.Y) {
		n := a.visibleFileCount()
		if n == 0 {
			return a, nil
		}
		next := clampInt(a.fileCursor+delta, 0, n-1)
		if next != a.fileCursor {
			a.fileCursor = next
			return a, a.schedulePreviewLoad()
		}
		return a, nil
	}

	return a, nil
}

func (a *App) handleSnapshotsPaneClick(msg tea.MouseMsg, r rect) (tea.Model, tea.Cmd) {
	a.focus = paneSnapshots
	row, ok := r.innerRow(msg.Y)
	if !ok {
		return a, nil
	}
	snaps := a.visibleSnapshots()
	if len(snaps) == 0 {
		return a, nil
	}
	start, end := visibleWindow(a.snapCursor, len(snaps), r.innerHeight())
	idx := start + row
	if idx < start || idx >= end {
		return a, nil
	}
	a.checkDoubleClick(paneSnapshots, idx)
	if idx != a.snapCursor {
		a.snapCursor = idx
		return a, a.loadDiffForSelectedSnap()
	}
	return a, nil
}

func (a *App) handleFilesPaneClick(msg tea.MouseMsg, r rect) (tea.Model, tea.Cmd) {
	a.focus = paneFiles
	row, ok := r.innerRow(msg.Y)
	if !ok {
		return a, nil
	}
	total := a.visibleFileCount()
	if total == 0 {
		return a, nil
	}
	start, end := visibleWindow(a.fileCursor, total, r.innerHeight())
	idx := start + row
	if idx < start || idx >= end {
		return a, nil
	}
	dbl := a.checkDoubleClick(paneFiles, idx)
	changed := idx != a.fileCursor
	if changed {
		a.fileCursor = idx
	}
	if dbl {
		return a.dispatchAction(config.ActionFileEnter)
	}
	if changed {
		return a, a.loadPreviewForCurrentSelection()
	}
	return a, nil
}

func (a *App) handleHistoryPaneClick(msg tea.MouseMsg, r rect) (tea.Model, tea.Cmd) {
	a.focus = paneSnapshots
	row, ok := r.innerRow(msg.Y)
	if !ok {
		return a, nil
	}
	vers := a.visibleHistoryVersions()
	if len(vers) == 0 {
		return a, nil
	}
	start, end := visibleWindow(a.historyCursor, len(vers), r.innerHeight())
	idx := start + row
	if idx < start || idx >= end {
		return a, nil
	}
	a.checkDoubleClick(paneSnapshots, idx)
	if idx != a.historyCursor {
		a.historyCursor = idx
		return a, a.loadPreviewForCurrentSelection()
	}
	return a, nil
}

func (a *App) modalBoxRect(box string) rect {
	bw := lipgloss.Width(box)
	bh := lipgloss.Height(box)
	bx := maxInt((a.width-bw)/2, 0)
	by := maxInt((a.height-bh)/2, 0)
	return rect{x: bx, y: by, w: bw, h: bh}
}

func (a *App) handleModalMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	if msg.Action != tea.MouseActionPress {
		return a, nil
	}

	switch a.activeModal {
	case modalHelp:
		switch msg.Button {
		case tea.MouseButtonWheelUp:
			a.helpModal.vp.ScrollUp(previewWheelLines)
			return a, nil
		case tea.MouseButtonWheelDown:
			a.helpModal.vp.ScrollDown(previewWheelLines)
			return a, nil
		case tea.MouseButtonLeft:
			box := a.renderHelpModal()
			if !a.modalBoxRect(box).contains(msg.X, msg.Y) {
				a.closeModal()
			}
			return a, nil
		}

	case modalCommit:
		if a.commitModal.submitting {
			return a, nil
		}
		if msg.Button == tea.MouseButtonLeft {
			box := a.renderCommitModal()
			if !a.modalBoxRect(box).contains(msg.X, msg.Y) {
				a.closeModal()
			}
		}
		return a, nil

	case modalDrop:
		if a.dropModal.submitting {
			return a, nil
		}
		if msg.Button != tea.MouseButtonLeft {
			return a, nil
		}
		box := a.renderDropModal()
		br := a.modalBoxRect(box)
		if !br.contains(msg.X, msg.Y) {
			a.closeModal()
			return a, nil
		}
		// Border (1) + PaddingTop (1) = 2; Border (1) + PaddingLeft (2) = 3.
		contentX := br.x + 3
		contentY := br.y + 2
		btnRowOffset := 5 // title, blank, target, warning, blank
		if a.dropModal.snapLabel != "" {
			btnRowOffset++
		}
		btnY := contentY + btnRowOffset
		if msg.Y >= btnY && msg.Y < btnY+3 {
			cancelW := lipgloss.Width(modalButtonStyle.Render("Cancel"))
			confirmW := lipgloss.Width(modalButtonStyle.Render("Destroy Snapshot"))
			cancelX := contentX
			confirmX := cancelX + cancelW + 2
			if msg.X >= cancelX && msg.X < cancelX+cancelW {
				a.dropModal.focusIdx = 0
				return a.activateDropFocus()
			}
			if msg.X >= confirmX && msg.X < confirmX+confirmW {
				a.dropModal.focusIdx = 1
				return a.activateDropFocus()
			}
		}
		return a, nil

	case modalRestore:
		if a.restoreModal.dryRunLoading || a.restoreModal.executing {
			return a, nil
		}
		if msg.Button != tea.MouseButtonLeft {
			return a, nil
		}
		box := a.renderRestoreModal()
		br := a.modalBoxRect(box)
		if !br.contains(msg.X, msg.Y) {
			a.closeModal()
			return a, nil
		}
		contentX := br.x + 3
		contentY := br.y + 2
		relY := msg.Y - contentY
		switch relY {
		case 4:
			a.restoreModal.focusIdx = restoreFocusMode
			return a.activateRestoreFocus()
		case 5:
			a.restoreModal.focusIdx = restoreFocusAutoSnap
			return a.activateRestoreFocus()
		case 6:
			a.restoreModal.focusIdx = restoreFocusUseSudo
			return a.activateRestoreFocus()
		case 8, 9, 10:
			dryW := lipgloss.Width(modalButtonStyle.Render("Dry-Run Preview"))
			execLabel := "Execute Restore"
			if a.restoreModal.focusIdx == restoreFocusExecute && a.restoreModal.opts.Mode == core.RestoreHard {
				execLabel = "Execute HARD Restore"
			}
			execW := lipgloss.Width(modalButtonStyle.Render(execLabel))
			cancelW := lipgloss.Width(modalButtonStyle.Render("Cancel"))
			dryX := contentX
			execX := dryX + dryW + 1
			cancelX := execX + execW + 1
			if msg.X >= dryX && msg.X < dryX+dryW {
				a.restoreModal.focusIdx = restoreFocusDryRun
				return a.activateRestoreFocus()
			}
			if msg.X >= execX && msg.X < execX+execW {
				a.restoreModal.focusIdx = restoreFocusExecute
				return a.activateRestoreFocus()
			}
			if msg.X >= cancelX && msg.X < cancelX+cancelW {
				a.restoreModal.focusIdx = restoreFocusCancel
				return a.activateRestoreFocus()
			}
		}
		return a, nil
	}

	return a, nil
}
