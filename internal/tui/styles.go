package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"

	"github.com/DoshideDK/lazyzfs/internal/backend"
	"github.com/DoshideDK/lazyzfs/internal/core"
)

var (
	// Lazygit-inspired crisp terminal palette (works well on both dark & truecolor terminals).
	colorActiveBorder   = lipgloss.Color("42")  // bright green (Lazygit active panel)
	colorInactiveBorder = lipgloss.Color("240") // subtle slate gray
	colorAccent         = lipgloss.Color("39")  // bright cyan/blue
	colorSubtle         = lipgloss.Color("243") // muted gray
	colorBorder         = lipgloss.Color("238") // dim separator
	colorText           = lipgloss.Color("252") // crisp light text
	colorSelectedBg     = lipgloss.Color("24")  // Lazygit deep blue selection (active pane)
	colorSelectedDimBg  = lipgloss.Color("237") // muted gray selection (inactive pane)
	colorGreen          = lipgloss.Color("42")  // added / created / ok
	colorYellow         = lipgloss.Color("214") // modified / warning / HEAD hash
	colorRed            = lipgloss.Color("203") // deleted / danger (soft coral red)
	colorPurple         = lipgloss.Color("177") // renamed / pinned base
	colorCyanMuted      = lipgloss.Color("110") // timestamps / metadata
	colorHeaderBg       = lipgloss.Color("235")

	headerBarStyle = lipgloss.NewStyle().
			Foreground(colorText).
			Padding(0, 1)

	headerTitleStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.Color("0")).
				Background(colorActiveBorder).
				Padding(0, 1)

	headerDatasetStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.Color("255"))

	headerCompareStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(colorAccent)

	fallbackBadgeStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.Color("0")).
				Background(colorYellow).
				Padding(0, 1)

	activePaneStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(colorActiveBorder)

	inactivePaneStyle = lipgloss.NewStyle().
				Border(lipgloss.RoundedBorder()).
				BorderForeground(colorInactiveBorder)

	paneTitleActiveStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(colorActiveBorder)

	paneTitleInactiveStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color("246"))

	selectedRowStyle = lipgloss.NewStyle().
				Background(colorSelectedBg).
				Foreground(lipgloss.Color("255")).
				Bold(true)

	selectedRowInactiveStyle = lipgloss.NewStyle().
					Background(colorSelectedDimBg).
					Foreground(lipgloss.Color("254"))

	normalRowStyle = lipgloss.NewStyle().
			Foreground(colorText)

	dimStyle = lipgloss.NewStyle().
			Foreground(colorSubtle)

	snapRefStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorYellow)

	snapTimeStyle = lipgloss.NewStyle().
			Foreground(colorCyanMuted)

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
			Border(lipgloss.RoundedBorder()).
			BorderForeground(colorActiveBorder).
			Padding(1, 2)

	modalDangerBoxStyle = lipgloss.NewStyle().
				Border(lipgloss.RoundedBorder()).
				BorderForeground(colorRed).
				Padding(1, 2)

	modalTitleStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorActiveBorder)

	modalDangerTitleStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(colorRed)

	modalFocusRowStyle = lipgloss.NewStyle().
				Background(colorSelectedBg).
				Foreground(lipgloss.Color("255")).
				Bold(true).
				Padding(0, 1)

	modalRowStyle = lipgloss.NewStyle().
			Foreground(colorText).
			Padding(0, 1)

	modalButtonStyle = lipgloss.NewStyle().
				Border(lipgloss.RoundedBorder()).
				BorderForeground(colorInactiveBorder).
				Padding(0, 1)

	modalButtonActiveStyle = lipgloss.NewStyle().
				Border(lipgloss.RoundedBorder()).
				BorderForeground(colorActiveBorder).
				Foreground(colorActiveBorder).
				Bold(true).
				Padding(0, 1)

	modalButtonDangerActiveStyle = lipgloss.NewStyle().
					Border(lipgloss.RoundedBorder()).
					BorderForeground(colorRed).
					Foreground(colorRed).
					Bold(true).
					Padding(0, 1)
)

// renderLazygitBox renders a rounded panel with the title embedded in the top border
// and an optional counter/footer embedded in the bottom-right border, matching Lazygit's aesthetic.
//
//	╭─[1]-Snapshots-(changed)──────────╮
//	│ ...                              │
//	╰───────────────────────────1 of 5─╯
func renderLazygitBox(title, footer string, lines []string, width, height int, focused bool) string {
	if width < 4 {
		width = 4
	}
	if height < 3 {
		height = 3
	}
	innerW := width - 2
	innerH := height - 2

	bColor := colorInactiveBorder
	tStyle := paneTitleInactiveStyle
	if focused {
		bColor = colorActiveBorder
		tStyle = paneTitleActiveStyle
	}
	borderStyle := lipgloss.NewStyle().Foreground(bColor)

	// Top border: ╭─<title>─────╮
	maxTitleW := maxInt(innerW-2, 1)
	cleanTitle := truncateText(title, maxTitleW)
	renderedTitle := tStyle.Render(cleanTitle)
	titleW := lipgloss.Width(renderedTitle)
	topFill := maxInt(innerW-1-titleW, 0)
	topBorder := borderStyle.Render("╭─") + renderedTitle + borderStyle.Render(strings.Repeat("─", topFill)+"╮")

	// Body lines: │<line padded to innerW>│
	leftEdge := borderStyle.Render("│")
	rightEdge := borderStyle.Render("│")
	body := make([]string, innerH)
	for i := 0; i < innerH; i++ {
		var line string
		if i < len(lines) {
			line = lines[i]
		}
		// Ensure line never exceeds innerW visually.
		if lipgloss.Width(line) > innerW {
			line = lipgloss.NewStyle().MaxWidth(innerW).Render(line)
		}
		body[i] = leftEdge + padRight(line, innerW) + rightEdge
	}

	// Bottom border: ╰─────────<footer >─╯
	var bottomBorder string
	if footer != "" && innerW >= 6 {
		cleanFooter := truncateText(footer, maxInt(innerW-2, 1))
		renderedFooter := tStyle.Render(cleanFooter)
		footW := lipgloss.Width(renderedFooter)
		botFill := maxInt(innerW-1-footW, 0)
		bottomBorder = borderStyle.Render("╰"+strings.Repeat("─", botFill)) + renderedFooter + borderStyle.Render("─╯")
	} else {
		bottomBorder = borderStyle.Render("╰" + strings.Repeat("─", innerW) + "╯")
	}

	var sb strings.Builder
	sb.WriteString(topBorder)
	sb.WriteByte('\n')
	for _, row := range body {
		sb.WriteString(row)
		sb.WriteByte('\n')
	}
	sb.WriteString(bottomBorder)
	return sb.String()
}

func formatCounter(cursor, total int) string {
	if total <= 0 {
		return "0 of 0"
	}
	pos := clampInt(cursor, 0, total-1) + 1
	return fmt.Sprintf("%d of %d", pos, total)
}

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
