package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"

	"github.com/dk/zfs-tui/internal/backend"
	"github.com/dk/zfs-tui/internal/core"
)

var (
	colorAccent   = lipgloss.Color("39")  // bright cyan/blue
	colorSubtle   = lipgloss.Color("241") // muted gray
	colorBorder   = lipgloss.Color("238") // inactive border
	colorText     = lipgloss.Color("252") // light text
	colorSelected = lipgloss.Color("236") // selected row bg
	colorGreen    = lipgloss.Color("42")  // added / created / ok
	colorYellow   = lipgloss.Color("214") // modified / warning
	colorRed      = lipgloss.Color("196") // deleted / danger
	colorPurple   = lipgloss.Color("177") // renamed / pinned base
	colorHeaderBg = lipgloss.Color("235")

	headerBarStyle = lipgloss.NewStyle().
			Background(colorHeaderBg).
			Foreground(colorText).
			Padding(0, 1)

	headerTitleStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(colorAccent)

	headerDatasetStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.Color("255"))

	headerCompareStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(colorPurple)

	fallbackBadgeStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.Color("0")).
				Background(colorYellow).
				Padding(0, 1)

	activePaneStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(colorAccent)

	inactivePaneStyle = lipgloss.NewStyle().
				Border(lipgloss.RoundedBorder()).
				BorderForeground(colorBorder)

	paneTitleActiveStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(colorAccent)

	paneTitleInactiveStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(colorSubtle)

	selectedRowStyle = lipgloss.NewStyle().
				Background(colorSelected).
				Foreground(lipgloss.Color("255")).
				Bold(true)

	normalRowStyle = lipgloss.NewStyle().
			Foreground(colorText)

	dimStyle = lipgloss.NewStyle().
			Foreground(colorSubtle)

	pinBadgeStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorPurple)

	badgeAddedStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorGreen)

	badgeModifiedStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(colorYellow)

	badgeRemovedStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(colorRed)

	badgeRenamedStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(colorPurple)

	treeDirStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorAccent)

	helpKeyStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorAccent)

	helpDescStyle = lipgloss.NewStyle().
			Foreground(colorSubtle)

	helpSepStyle = lipgloss.NewStyle().
			Foreground(colorBorder)

	statusInfoStyle = lipgloss.NewStyle().
			Foreground(colorGreen).
			Padding(0, 1)

	statusErrorStyle = lipgloss.NewStyle().
				Foreground(colorRed).
				Bold(true).
				Padding(0, 1)

	modalBoxStyle = lipgloss.NewStyle().
			Border(lipgloss.DoubleBorder()).
			BorderForeground(colorAccent).
			Padding(1, 2)

	modalDangerBoxStyle = lipgloss.NewStyle().
				Border(lipgloss.DoubleBorder()).
				BorderForeground(colorRed).
				Padding(1, 2)

	modalTitleStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorAccent)

	modalDangerTitleStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(colorRed)

	modalFocusRowStyle = lipgloss.NewStyle().
				Background(colorSelected).
				Foreground(lipgloss.Color("255")).
				Bold(true).
				Padding(0, 1)

	modalRowStyle = lipgloss.NewStyle().
			Foreground(colorText).
			Padding(0, 1)

	modalButtonStyle = lipgloss.NewStyle().
				Border(lipgloss.NormalBorder()).
				BorderForeground(colorSubtle).
				Padding(0, 1)

	modalButtonActiveStyle = lipgloss.NewStyle().
				Border(lipgloss.NormalBorder()).
				BorderForeground(colorAccent).
				Foreground(colorAccent).
				Bold(true).
				Padding(0, 1)

	modalButtonDangerActiveStyle = lipgloss.NewStyle().
					Border(lipgloss.NormalBorder()).
					BorderForeground(colorRed).
					Foreground(colorRed).
					Bold(true).
					Padding(0, 1)
)

func diffKindBadge(kind backend.DiffKind) string {
	switch kind {
	case backend.DiffAdded:
		return badgeAddedStyle.Render("A")
	case backend.DiffModified:
		return badgeModifiedStyle.Render("M")
	case backend.DiffRemoved:
		return badgeRemovedStyle.Render("D")
	case backend.DiffRenamed:
		return badgeRenamedStyle.Render("R")
	default:
		return dimStyle.Render("?")
	}
}

func changeStatusBadge(status core.ChangeStatus) string {
	switch status {
	case core.StatusCreated:
		return badgeAddedStyle.Render("A")
	case core.StatusModified:
		return badgeModifiedStyle.Render("M")
	case core.StatusDeleted:
		return badgeRemovedStyle.Render("D")
	default:
		return dimStyle.Render("·")
	}
}

func formatSizeDelta(delta int64) string {
	if delta == 0 {
		return dimStyle.Render("0B")
	}
	sign := "+"
	abs := delta
	style := badgeAddedStyle
	if delta < 0 {
		sign = "-"
		abs = -delta
		style = badgeRemovedStyle
	}
	switch {
	case abs >= 1024*1024:
		return style.Render(fmt.Sprintf("%s%.1fMB", sign, float64(abs)/(1024*1024)))
	case abs >= 1024:
		return style.Render(fmt.Sprintf("%s%.1fKB", sign, float64(abs)/1024))
	default:
		return style.Render(fmt.Sprintf("%s%dB", sign, abs))
	}
}

func truncateText(s string, maxWidth int) string {
	if maxWidth <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxWidth {
		return s
	}
	if maxWidth <= 1 {
		return "…"
	}
	return string(runes[:maxWidth-1]) + "…"
}

func padRight(s string, width int) string {
	w := lipgloss.Width(s)
	if w >= width {
		return s
	}
	return s + strings.Repeat(" ", width-w)
}
