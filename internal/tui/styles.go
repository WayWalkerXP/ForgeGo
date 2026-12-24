// Package tui implements forge's Bubble Tea terminal interface as a thin client
// over the local REST/SSE API with Gruvbox Dark styling, dense tables, a
// split-pane AI proposal diff viewer, and a live job/history monitor.
package tui

import (
	"github.com/charmbracelet/bubbles/table"
	"github.com/charmbracelet/lipgloss"
)

// Gruvbox Dark palette matching the embedded HTMX Web UI.
var (
	colorBgHard = lipgloss.Color("#1d2021")
	colorBg0    = lipgloss.Color("#282828")
	colorBg1    = lipgloss.Color("#3c3836")
	colorBg2    = lipgloss.Color("#504945")
	colorFg0    = lipgloss.Color("#fbf1c7")
	colorFg1    = lipgloss.Color("#ebdbb2")
	colorFg4    = lipgloss.Color("#a89984")
	colorRed    = lipgloss.Color("#fb4934")
	colorGreen  = lipgloss.Color("#b8bb26")
	colorYellow = lipgloss.Color("#fabd2f")
	colorBlue   = lipgloss.Color("#83a598")
	colorPurple = lipgloss.Color("#d3869b")
	colorAqua   = lipgloss.Color("#8ec07c")
	colorOrange = lipgloss.Color("#fe8019")
)

var (
	brandStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorOrange).
			Background(colorBgHard).
			Padding(0, 1)

	tabActiveStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorFg0).
			Background(colorBg1).
			Padding(0, 1)

	tabInactiveStyle = lipgloss.NewStyle().
				Foreground(colorFg4).
				Background(colorBgHard).
				Padding(0, 1)

	headerBarStyle = lipgloss.NewStyle().
			Background(colorBgHard).
			Foreground(colorFg1)

	statusBarStyle = lipgloss.NewStyle().
			Background(colorBgHard).
			Foreground(colorFg4).
			Padding(0, 1)

	statusOkStyle = lipgloss.NewStyle().
			Foreground(colorGreen).
			Bold(true)

	statusErrStyle = lipgloss.NewStyle().
			Foreground(colorRed).
			Bold(true)

	sectionTitleStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(colorOrange)

	paneBorderStyle = lipgloss.NewStyle().
			Border(lipgloss.NormalBorder()).
			BorderForeground(colorBg2).
			Padding(0, 1)

	selectedRowStyle = lipgloss.NewStyle().
				Background(colorBg1).
				Foreground(colorFg0).
				Bold(true)

	mutedStyle  = lipgloss.NewStyle().Foreground(colorFg4)
	oldValStyle = lipgloss.NewStyle().Foreground(colorRed)
	newValStyle = lipgloss.NewStyle().Foreground(colorGreen).Bold(true)
	warnStyle   = lipgloss.NewStyle().Foreground(colorYellow).Bold(true)
	aquaStyle   = lipgloss.NewStyle().Foreground(colorAqua)
	purpleStyle = lipgloss.NewStyle().Foreground(colorPurple)
	blueStyle   = lipgloss.NewStyle().Foreground(colorBlue).Bold(true)
)

func gruvboxTableStyles() table.Styles {
	s := table.DefaultStyles()
	s.Header = s.Header.
		BorderStyle(lipgloss.NormalBorder()).
		BorderForeground(colorBg2).
		BorderBottom(true).
		Bold(true).
		Foreground(colorFg4).
		Background(colorBgHard)
	s.Selected = s.Selected.
		Foreground(colorFg0).
		Background(colorBg1).
		Bold(true)
	s.Cell = s.Cell.
		Foreground(colorFg1)
	return s
}
