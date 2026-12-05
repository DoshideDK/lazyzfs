package tui

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/DoshideDK/lazyzfs/internal/config"
	"github.com/DoshideDK/lazyzfs/internal/core"
)

// textInput is a lightweight single-line input widget without external clipboard dependencies.
type textInput struct {
	Prompt    string
	CharLimit int
	Width     int
	value     []rune
	cursor    int
	focused   bool
}

func newTextInput() textInput {
	return textInput{Prompt: "> ", Width: 40}
}

func (t *textInput) SetValue(s string) {
	t.value = []rune(s)
	if t.CharLimit > 0 && len(t.value) > t.CharLimit {
		t.value = t.value[:t.CharLimit]
	}
	t.cursor = len(t.value)
}

func (t textInput) Value() string {
	return string(t.value)
}

func (t *textInput) Focus() {
	t.focused = true
}

func (t *textInput) Blur() {
	t.focused = false
}

func (t textInput) Update(msg tea.KeyMsg) (textInput, tea.Cmd) {
	if !t.focused {
		return t, nil
	}
	switch msg.Type {
	case tea.KeyBackspace:
		if t.cursor > 0 {
			t.value = append(t.value[:t.cursor-1], t.value[t.cursor:]...)
			t.cursor--
		}
	case tea.KeyDelete:
		if t.cursor < len(t.value) {
			t.value = append(t.value[:t.cursor], t.value[t.cursor+1:]...)
		}
	case tea.KeyLeft:
		if t.cursor > 0 {
			t.cursor--
		}
	case tea.KeyRight:
		if t.cursor < len(t.value) {
			t.cursor++
		}
	case tea.KeyHome, tea.KeyCtrlA:
		t.cursor = 0
	case tea.KeyEnd, tea.KeyCtrlE:
		t.cursor = len(t.value)
	case tea.KeyCtrlU:
		t.value = nil
		t.cursor = 0
	case tea.KeyRunes, tea.KeySpace:
		runes := msg.Runes
		if msg.Type == tea.KeySpace {
			runes = []rune{' '}
		}
		for _, r := range runes {
			if t.CharLimit > 0 && len(t.value) >= t.CharLimit {
				break
			}
			t.value = append(t.value[:t.cursor], append([]rune{r}, t.value[t.cursor:]...)...)
			t.cursor++
		}
	}
	return t, nil
}

func (t textInput) View() string {
	s := string(t.value)
	if !t.focused {
		return t.Prompt + s
	}
	left := string(t.value[:t.cursor])
	right := ""
	cur := " "
	if t.cursor < len(t.value) {
		cur = string(t.value[t.cursor])
		right = string(t.value[t.cursor+1:])
	}
	return t.Prompt + left + selectedRowStyle.Render(cur) + right
}

type modalKind int

const (
	modalNone modalKind = iota
	modalRestore
	modalCommit
	modalDrop
	modalHelp
)

const (
	restoreFocusMode = iota
	restoreFocusAutoSnap
	restoreFocusUseSudo
	restoreFocusDryRun
	restoreFocusExecute
	restoreFocusCancel
	restoreFocusCount
)

type pendingSudoCmd struct {
	args        []string
	description string
	action      string
	snapName    string
}

func isPermissionDenied(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "permission denied") || strings.Contains(msg, "not permitted")
}

type restoreModalState struct {
	opts          core.RestoreOptions
	targetLabel   string
	snapLabel     string
	focusIdx      int
	dryRunLoading bool
	dryRunOutput  string
	dryRunErr     error
	executing     bool
	result        *core.RestoreResult
	execErr       error
}

type commitModalState struct {
	input       textInput
	dataset     string
	submitting  bool
	err         error
	pendingSudo *pendingSudoCmd
}

type dropModalState struct {
	dataset     string
	snapName    string
	snapLabel   string
	focusIdx    int // 0 = Cancel (safe default), 1 = Confirm Destroy
	submitting  bool
	err         error
	pendingSudo *pendingSudoCmd
}

type helpModalState struct {
	vp viewport.Model
}

// Async modal result messages.
type restoreDryRunMsg struct {
	res core.RestoreResult
	err error
}

type restoreExecMsg struct {
	res core.RestoreResult
	err error
}

type commitResultMsg struct {
	snapName string
	err      error
}

type dropResultMsg struct {
	snapName string
	err      error
}

func (a *App) openRestoreModal(opts core.RestoreOptions, targetLabel, snapLabel string) {
	mode := core.RestoreSoft
	if a.cfg.Restore.DefaultMode == string(core.RestoreHard) {
		mode = core.RestoreHard
	}
	opts.Mode = mode
	opts.AutoSnapshotBefore = a.cfg.Restore.AutoSnapshotBefore
	opts.SnapshotPrefix = a.cfg.Restore.SnapshotPrefix
	opts.UseSudo = a.cfg.Privilege.RestoreSudo && os.Geteuid() != 0

	a.activeModal = modalRestore
	a.restoreModal = restoreModalState{
		opts:        opts,
		targetLabel: targetLabel,
		snapLabel:   snapLabel,
		focusIdx:    restoreFocusDryRun,
	}
}

func (a *App) openCommitModal() {
	ti := newTextInput()
	ti.SetValue(time.Now().Format("20060102_150405"))
	ti.CharLimit = 128
	ti.Width = 40
	ti.Focus()

	a.activeModal = modalCommit
	a.commitModal = commitModalState{
		input:   ti,
		dataset: a.tc.Dataset,
	}
}

func (a *App) openDropModal(snap core.SnapRef) {
	a.activeModal = modalDrop
	a.dropModal = dropModalState{
		dataset:   a.tc.Dataset,
		snapName:  snap.Snapshot.Name,
		snapLabel: snap.Label,
		focusIdx:  0, // Cancel by default
	}
}

func (a *App) openHelpModal() {
	a.activeModal = modalHelp
	w := minInt(maxInt(a.width-10, 44), 86)
	h := minInt(maxInt(a.height-8, 12), 28)
	vp := viewport.New(w-6, h-6)
	vp.SetContent(a.buildHelpContent())
	a.helpModal = helpModalState{vp: vp}
}

func (a *App) closeModal() {
	a.activeModal = modalNone
}

func sanitizeSnapshotName(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(trimmed))
	for _, r := range trimmed {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		case r == '_' || r == '-' || r == '.' || r == ':':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}

func (a *App) updateModal(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch a.activeModal {
	case modalHelp:
		return a.updateHelpModal(msg)
	case modalCommit:
		return a.updateCommitModal(msg)
	case modalDrop:
		return a.updateDropModal(msg)
	case modalRestore:
		return a.updateRestoreModal(msg)
	default:
		return a, nil
	}
}

func (a *App) updateHelpModal(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	act, state := a.cfg.Keymap.Resolve(msg.String(), config.ScopeNav, config.ScopeGlobal)
	if state == config.MatchExact {
		switch act {
		case config.ActionHelp, config.ActionCancel, config.ActionQuit:
			a.closeModal()
			return a, nil
		case config.ActionNavDown:
			a.helpModal.vp.ScrollDown(1)
			return a, nil
		case config.ActionNavUp:
			a.helpModal.vp.ScrollUp(1)
			return a, nil
		case config.ActionNavPageDown:
			a.helpModal.vp.HalfPageDown()
			return a, nil
		case config.ActionNavPageUp:
			a.helpModal.vp.HalfPageUp()
			return a, nil
		case config.ActionNavTop:
			a.helpModal.vp.GotoTop()
			return a, nil
		case config.ActionNavBottom:
			a.helpModal.vp.GotoBottom()
			return a, nil
		}
	}
	var cmd tea.Cmd
	a.helpModal.vp, cmd = a.helpModal.vp.Update(msg)
	return a, cmd
}

func (a *App) updateCommitModal(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if a.commitModal.submitting {
		return a, nil
	}
	if a.commitModal.pendingSudo != nil && msg.String() == "s" {
		pending := a.commitModal.pendingSudo
		a.closeModal()
		return a, execSudoZFSCmd(pending)
	}
	switch msg.Type {
	case tea.KeyEsc, tea.KeyCtrlC:
		a.closeModal()
		return a, nil
	case tea.KeyEnter:
		sanitized := sanitizeSnapshotName(a.commitModal.input.Value())
		if sanitized == "" {
			a.commitModal.err = fmt.Errorf("snapshot name cannot be empty")
			a.commitModal.pendingSudo = nil
			return a, nil
		}
		a.commitModal.submitting = true
		a.commitModal.err = nil
		a.commitModal.pendingSudo = nil
		dataset := a.commitModal.dataset
		engine := a.engine
		return a, func() tea.Msg {
			err := engine.CreateSnapshot(dataset, sanitized)
			return commitResultMsg{snapName: sanitized, err: err}
		}
	}
	a.commitModal.pendingSudo = nil
	var cmd tea.Cmd
	a.commitModal.input, cmd = a.commitModal.input.Update(msg)
	return a, cmd
}

func (a *App) updateDropModal(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if a.dropModal.submitting {
		return a, nil
	}
	key := msg.String()
	if a.dropModal.pendingSudo != nil && key == "s" {
		pending := a.dropModal.pendingSudo
		a.closeModal()
		return a, execSudoZFSCmd(pending)
	}
	act, state := a.cfg.Keymap.Resolve(key, config.ScopeNav, config.ScopeGlobal)
	if state == config.MatchExact {
		switch act {
		case config.ActionCancel, config.ActionQuit:
			a.closeModal()
			return a, nil
		case config.ActionFocusNext, config.ActionNavDown:
			a.dropModal.focusIdx = (a.dropModal.focusIdx + 1) % 2
			return a, nil
		case config.ActionFocusPrev, config.ActionNavUp:
			a.dropModal.focusIdx = (a.dropModal.focusIdx + 1) % 2
			return a, nil
		}
	}
	if key == "enter" || key == " " {
		return a.activateDropFocus()
	}
	return a, nil
}

func (a *App) activateDropFocus() (tea.Model, tea.Cmd) {
	if a.dropModal.focusIdx == 0 {
		a.closeModal()
		return a, nil
	}
	a.dropModal.submitting = true
	a.dropModal.err = nil
	a.dropModal.pendingSudo = nil
	dataset := a.dropModal.dataset
	snapName := a.dropModal.snapName
	engine := a.engine
	return a, func() tea.Msg {
		err := engine.DestroySnapshot(dataset, snapName)
		return dropResultMsg{snapName: snapName, err: err}
	}
}

func (a *App) updateRestoreModal(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if a.restoreModal.dryRunLoading || a.restoreModal.executing {
		return a, nil
	}
	key := msg.String()
	if key == "u" {
		a.restoreModal.opts.UseSudo = !a.restoreModal.opts.UseSudo
		a.restoreModal.dryRunOutput = ""
		a.restoreModal.dryRunErr = nil
		return a, nil
	}
	act, state := a.cfg.Keymap.Resolve(key, config.ScopeNav, config.ScopeGlobal)
	if state == config.MatchExact {
		switch act {
		case config.ActionCancel, config.ActionQuit:
			a.closeModal()
			return a, nil
		case config.ActionNavDown, config.ActionFocusNext:
			a.restoreModal.focusIdx = (a.restoreModal.focusIdx + 1) % restoreFocusCount
			return a, nil
		case config.ActionNavUp, config.ActionFocusPrev:
			a.restoreModal.focusIdx = (a.restoreModal.focusIdx - 1 + restoreFocusCount) % restoreFocusCount
			return a, nil
		}
	}

	if key == "enter" || key == " " {
		return a.activateRestoreFocus()
	}
	return a, nil
}

func (a *App) activateRestoreFocus() (tea.Model, tea.Cmd) {
	switch a.restoreModal.focusIdx {
	case restoreFocusMode:
		if a.restoreModal.opts.Mode == core.RestoreSoft {
			a.restoreModal.opts.Mode = core.RestoreHard
		} else {
			a.restoreModal.opts.Mode = core.RestoreSoft
		}
		a.restoreModal.dryRunOutput = ""
		a.restoreModal.dryRunErr = nil
		return a, nil
	case restoreFocusAutoSnap:
		a.restoreModal.opts.AutoSnapshotBefore = !a.restoreModal.opts.AutoSnapshotBefore
		return a, nil
	case restoreFocusUseSudo:
		a.restoreModal.opts.UseSudo = !a.restoreModal.opts.UseSudo
		a.restoreModal.dryRunOutput = ""
		a.restoreModal.dryRunErr = nil
		return a, nil
	case restoreFocusDryRun:
		a.restoreModal.dryRunLoading = true
		a.restoreModal.dryRunErr = nil
		opts := a.restoreModal.opts
		opts.DryRun = true
		engine := a.engine
		return a, func() tea.Msg {
			res, err := engine.DryRunRestore(context.Background(), opts)
			return restoreDryRunMsg{res: res, err: err}
		}
	case restoreFocusExecute:
		a.restoreModal.executing = true
		a.restoreModal.execErr = nil
		opts := a.restoreModal.opts
		opts.DryRun = false
		engine := a.engine
		if opts.UseSudo {
			if opts.AutoSnapshotBefore && opts.Dataset != "" {
				prefix := opts.SnapshotPrefix
				if prefix == "" {
					prefix = "pre-restore_"
				}
				snapName := prefix + time.Now().UTC().Format("20060102_150405")
				return a, func() tea.Msg {
					err := engine.CreateSnapshot(opts.Dataset, snapName)
					return restorePreSnapMsg{opts: opts, snapName: snapName, err: err}
				}
			}
			a.closeModal()
			return a, execRestoreCmd(engine, opts, "")
		}
		return a, func() tea.Msg {
			res, err := engine.ExecuteRestore(context.Background(), opts)
			return restoreExecMsg{res: res, err: err}
		}
	case restoreFocusCancel:
		a.closeModal()
		return a, nil
	}
	return a, nil
}

func (a *App) buildHelpContent() string {
	scopes := []struct {
		title string
		scope config.Scope
	}{
		{"Global", config.ScopeGlobal},
		{"Navigation", config.ScopeNav},
		{"Snapshots Pane", config.ScopeSnapshots},
		{"Files Pane", config.ScopeFiles},
		{"Preview / History Pane", config.ScopePreview},
	}

	var b strings.Builder
	for i, s := range scopes {
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString(paneTitleActiveStyle.Render(s.title))
		b.WriteString("\n")
		items := a.cfg.Keymap.HelpItems(s.scope)
		for _, item := range items {
			keys := strings.Join(item.Keys, ", ")
			b.WriteString(fmt.Sprintf("  %s  %s\n",
				padRight(helpKeyStyle.Render(keys), 18),
				normalRowStyle.Render(item.LongDesc),
			))
		}
	}
	return b.String()
}

func (a *App) renderModalView() string {
	var box string
	switch a.activeModal {
	case modalHelp:
		box = a.renderHelpModal()
	case modalCommit:
		box = a.renderCommitModal()
	case modalDrop:
		box = a.renderDropModal()
	case modalRestore:
		box = a.renderRestoreModal()
	default:
		return ""
	}
	return lipgloss.Place(a.width, a.height, lipgloss.Center, lipgloss.Center, box)
}

func (a *App) renderHelpModal() string {
	title := modalTitleStyle.Render("Keybindings Help (Dynamic from Keymap)")
	footer := dimStyle.Render("Scroll: ↑/↓  Close: ? / Esc")
	content := strings.Join([]string{title, "", a.helpModal.vp.View(), "", footer}, "\n")
	return modalBoxStyle.Render(content)
}

func (a *App) renderCommitModal() string {
	var lines []string
	lines = append(lines, modalTitleStyle.Render("Create ZFS Snapshot (Commit)"))
	lines = append(lines, dimStyle.Render(fmt.Sprintf("Dataset: %s", a.commitModal.dataset)))
	lines = append(lines, "")
	lines = append(lines, "Snapshot name:")
	lines = append(lines, a.commitModal.input.View())
	if preview := sanitizeSnapshotName(a.commitModal.input.Value()); preview != "" {
		lines = append(lines, dimStyle.Render(fmt.Sprintf("Full name: %s@%s", a.commitModal.dataset, preview)))
	}
	if a.commitModal.submitting {
		lines = append(lines, statusInfoStyle.Render("Creating snapshot..."))
	}
	if a.commitModal.err != nil {
		lines = append(lines, statusErrorStyle.Render(a.commitModal.err.Error()))
	}
	if a.commitModal.pendingSudo != nil {
		lines = append(lines, "")
		lines = append(lines, badgeModifiedStyle.Render("Permission denied — press [s] to retry via sudo:"))
		lines = append(lines, dimStyle.Render("  "+a.commitModal.pendingSudo.description))
		lines = append(lines, dimStyle.Render(fmt.Sprintf("Hint: sudo zfs allow $USER snapshot %s", a.commitModal.dataset)))
	}
	lines = append(lines, "")
	if a.commitModal.pendingSudo != nil {
		lines = append(lines, dimStyle.Render("s: Retry with sudo   Enter: Retry   Esc: Cancel"))
	} else {
		lines = append(lines, dimStyle.Render("Enter: Create   Esc: Cancel"))
	}
	return modalBoxStyle.Width(60).Render(strings.Join(lines, "\n"))
}

func (a *App) renderDropModal() string {
	var lines []string
	lines = append(lines, modalDangerTitleStyle.Render("Destroy ZFS Snapshot (Drop)"))
	lines = append(lines, "")
	lines = append(lines, fmt.Sprintf("Target: %s", badgeRemovedStyle.Render(fmt.Sprintf("%s@%s", a.dropModal.dataset, a.dropModal.snapName))))
	if a.dropModal.snapLabel != "" {
		lines = append(lines, dimStyle.Render(fmt.Sprintf("Ref:    %s", a.dropModal.snapLabel)))
	}
	lines = append(lines, dimStyle.Render("This action permanently destroys the snapshot."))
	lines = append(lines, "")

	cancelBtn := modalButtonStyle.Render("Cancel")
	confirmBtn := modalButtonStyle.Render("Destroy Snapshot")
	if a.dropModal.focusIdx == 0 {
		cancelBtn = modalButtonActiveStyle.Render("Cancel")
	} else {
		confirmBtn = modalButtonDangerActiveStyle.Render("Destroy Snapshot")
	}
	lines = append(lines, lipgloss.JoinHorizontal(lipgloss.Center, cancelBtn, "  ", confirmBtn))

	if a.dropModal.submitting {
		lines = append(lines, statusInfoStyle.Render("Destroying snapshot..."))
	}
	if a.dropModal.err != nil {
		lines = append(lines, statusErrorStyle.Render(a.dropModal.err.Error()))
	}
	if a.dropModal.pendingSudo != nil {
		lines = append(lines, "")
		lines = append(lines, badgeModifiedStyle.Render("Permission denied — press [s] to retry via sudo:"))
		lines = append(lines, dimStyle.Render("  "+a.dropModal.pendingSudo.description))
		lines = append(lines, dimStyle.Render(fmt.Sprintf("Hint: sudo zfs allow $USER destroy %s", a.dropModal.dataset)))
	}
	lines = append(lines, "")
	if a.dropModal.pendingSudo != nil {
		lines = append(lines, dimStyle.Render("s: Retry with sudo   Tab/←/→: Switch   Enter: Confirm   Esc: Cancel"))
	} else {
		lines = append(lines, dimStyle.Render("Tab/←/→: Switch   Enter: Confirm   Esc: Cancel"))
	}
	return modalDangerBoxStyle.Width(62).Render(strings.Join(lines, "\n"))
}

func (a *App) renderRestoreModal() string {
	rm := a.restoreModal
	w := minInt(maxInt(a.width-12, 58), 84)

	var lines []string
	lines = append(lines, modalTitleStyle.Render("Restore from ZFS Snapshot"))
	lines = append(lines, fmt.Sprintf("Source: %s", headerCompareStyle.Render(rm.snapLabel)))
	lines = append(lines, fmt.Sprintf("Target: %s", normalRowStyle.Render(rm.targetLabel)))
	lines = append(lines, "")

	modeDesc := badgeAddedStyle.Render("SOFT") + dimStyle.Render(" (preserve extra live files)")
	if rm.opts.Mode == core.RestoreHard {
		modeDesc = badgeRemovedStyle.Render("HARD") + dimStyle.Render(" (rsync --delete, mirrors snapshot)")
	}
	modeRow := fmt.Sprintf("Mode:                  %s", modeDesc)
	if rm.focusIdx == restoreFocusMode {
		lines = append(lines, modalFocusRowStyle.Render("> "+modeRow))
	} else {
		lines = append(lines, modalRowStyle.Render("  "+modeRow))
	}

	autoVal := "[ ] Off"
	if rm.opts.AutoSnapshotBefore {
		autoVal = "[x] On (" + rm.opts.SnapshotPrefix + "<timestamp>)"
	}
	autoRow := fmt.Sprintf("Auto-snapshot before:  %s", autoVal)
	if rm.focusIdx == restoreFocusAutoSnap {
		lines = append(lines, modalFocusRowStyle.Render("> "+autoRow))
	} else {
		lines = append(lines, modalRowStyle.Render("  "+autoRow))
	}

	sudoVal := "[ ] Off"
	if rm.opts.UseSudo {
		sudoVal = badgeModifiedStyle.Render("[x] On (interactive sudo TTY)")
	}
	sudoRow := fmt.Sprintf("Use sudo [u]:          %s", sudoVal)
	if rm.focusIdx == restoreFocusUseSudo {
		lines = append(lines, modalFocusRowStyle.Render("> "+sudoRow))
	} else {
		lines = append(lines, modalRowStyle.Render("  "+sudoRow))
	}

	lines = append(lines, "")

	dryBtn := modalButtonStyle.Render("Dry-Run Preview")
	execBtn := modalButtonStyle.Render("Execute Restore")
	cancelBtn := modalButtonStyle.Render("Cancel")
	switch rm.focusIdx {
	case restoreFocusDryRun:
		dryBtn = modalButtonActiveStyle.Render("Dry-Run Preview")
	case restoreFocusExecute:
		if rm.opts.Mode == core.RestoreHard {
			execBtn = modalButtonDangerActiveStyle.Render("Execute HARD Restore")
		} else {
			execBtn = modalButtonActiveStyle.Render("Execute Restore")
		}
	case restoreFocusCancel:
		cancelBtn = modalButtonActiveStyle.Render("Cancel")
	}
	lines = append(lines, lipgloss.JoinHorizontal(lipgloss.Center, dryBtn, " ", execBtn, " ", cancelBtn))

	if rm.dryRunLoading {
		lines = append(lines, "", statusInfoStyle.Render("Running rsync --dry-run..."))
	} else if rm.dryRunErr != nil {
		lines = append(lines, "", statusErrorStyle.Render("Dry-run error: "+rm.dryRunErr.Error()))
	} else if rm.dryRunOutput != "" {
		lines = append(lines, "", paneTitleActiveStyle.Render("Dry-Run Preview:"))
		outLines := strings.Split(strings.TrimRight(rm.dryRunOutput, "\n"), "\n")
		maxPreview := 8
		for i, l := range outLines {
			if i >= maxPreview {
				lines = append(lines, dimStyle.Render(fmt.Sprintf("... (%d more lines)", len(outLines)-maxPreview)))
				break
			}
			lines = append(lines, dimStyle.Render("  "+truncateText(l, w-10)))
		}
	}

	if rm.executing {
		lines = append(lines, "", statusInfoStyle.Render("Executing restore..."))
	} else if rm.execErr != nil {
		lines = append(lines, "", statusErrorStyle.Render("Restore error: "+rm.execErr.Error()))
		if isPermissionDenied(rm.execErr) && !rm.opts.UseSudo {
			lines = append(lines, badgeModifiedStyle.Render("Permission denied — press [u] to enable sudo and retry."))
		}
	} else if rm.result != nil {
		msg := "Restore completed."
		if rm.result.PreRestoreSnap != "" {
			msg = fmt.Sprintf("Restore completed. Safety snapshot: %s", rm.result.PreRestoreSnap)
		}
		lines = append(lines, "", statusInfoStyle.Render(msg))
	}

	lines = append(lines, "", dimStyle.Render("↑/↓/Tab: Navigate   Space/Enter: Toggle/Run   u: Toggle sudo   Esc: Close"))
	boxStyle := modalBoxStyle
	if rm.opts.Mode == core.RestoreHard {
		boxStyle = modalDangerBoxStyle
	}
	return boxStyle.Width(w).Render(strings.Join(lines, "\n"))
}
