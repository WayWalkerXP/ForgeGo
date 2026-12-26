package tui

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"

	"github.com/waywalkerxp/forgego/internal/ai"
	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/media"
	"github.com/waywalkerxp/forgego/internal/store"
	"github.com/waywalkerxp/forgego/internal/version"
)

// View renders the full Gruvbox TUI frame.
func (m Model) View() string {
	var parts []string
	parts = append(parts, m.renderTopBar())

	switch m.activeTab {
	case TabIncoming:
		parts = append(parts, m.renderIncomingView())
	case TabLibrary:
		parts = append(parts, m.renderLibraryView())
	case TabReview:
		parts = append(parts, m.renderReviewView())
	case TabJobs:
		parts = append(parts, m.renderJobsView())
	}

	parts = append(parts, m.renderStatusBar())
	return lipgloss.JoinVertical(lipgloss.Left, parts...)
}

func (m Model) renderTopBar() string {
	pending := 0
	for _, p := range m.proposals {
		if p.Status == store.ProposalPending {
			pending++
		}
	}
	activeJobs := 0
	for _, j := range m.jobs {
		if j.Status == store.JobStatusQueued || j.Status == store.JobStatusRunning {
			activeJobs++
		}
	}

	tabStr := func(tab Tab, label string) string {
		if m.activeTab == tab {
			return tabActiveStyle.Render(label)
		}
		return tabInactiveStyle.Render(label)
	}

	sseBadge := mutedStyle.Render("○ SSE")
	if m.sseConnected {
		sseBadge = statusOkStyle.Render("● SSE")
	}

	left := lipgloss.JoinHorizontal(
		lipgloss.Center,
		brandStyle.Render("FORGE"),
		mutedStyle.Render(" v"+version.Short()),
		" ",
		tabStr(TabIncoming, fmt.Sprintf("[1] Incoming (%d)", len(m.incomingBooks))),
		" ",
		tabStr(TabLibrary, fmt.Sprintf("[2] Library (%d)", len(m.libraryBooks))),
		" ",
		tabStr(TabReview, fmt.Sprintf("[3] Review (%d)", pending)),
		" ",
		tabStr(TabJobs, fmt.Sprintf("[4] Jobs (%d)", activeJobs)),
	)
	right := sseBadge + " " + mutedStyle.Render(m.client.BaseURL())
	gap := max(1, m.width-lipgloss.Width(left)-lipgloss.Width(right))
	return headerBarStyle.Width(m.width).Render(left + strings.Repeat(" ", gap) + right)
}

func (m Model) renderIncomingView() string {
	searchBar := mutedStyle.Render("Filter (/): ") + m.search.View()
	if !m.searching && m.search.Value() == "" {
		searchBar = mutedStyle.Render("Incoming: / search · m toggle ready · c AI clean · s scan incoming · R run ready")
	}
	body := m.incomingTable.View()
	if len(m.incomingBooks) == 0 {
		body = body + "\n" + mutedStyle.Render("  No incoming books yet. Press 's' to scan incoming_dir.")
	}
	return lipgloss.JoinVertical(lipgloss.Left, searchBar, body)
}

func (m Model) renderLibraryView() string {
	searchBar := mutedStyle.Render("Filter (/): ") + m.search.View()
	if !m.searching && m.search.Value() == "" {
		searchBar = mutedStyle.Render("Library: / search · L import/sync library · c AI clean")
	}
	body := m.booksTable.View()
	if len(m.libraryBooks) == 0 {
		body = body + "\n" + mutedStyle.Render("  No library books tracked yet. Press 'L' to import/sync library_dir.")
	}
	return lipgloss.JoinVertical(lipgloss.Left, searchBar, body)
}

func (m Model) renderReviewView() string {
	leftWidth := min(44, max(30, m.width/3))
	rightWidth := max(40, m.width-leftWidth-4)
	paneHeight := max(10, m.height-5)

	var leftLines []string
	leftLines = append(leftLines, sectionTitleStyle.Render("PROPOSALS"))
	if len(m.proposals) == 0 {
		leftLines = append(leftLines, mutedStyle.Render("No proposals in inbox."))
	} else {
		for i, p := range m.proposals {
			confStr := formatConfidence(p.Confidence)
			line := fmt.Sprintf("#%-3d %-12s %s %s", p.ID, p.Status, confStr, m.bookTitleFor(p.ForgeID))
			if len(line) > leftWidth-4 {
				line = line[:max(1, leftWidth-5)] + "…"
			}
			if i == m.proposalIdx {
				leftLines = append(leftLines, selectedRowStyle.Width(leftWidth-3).Render(line))
			} else {
				leftLines = append(leftLines, line)
			}
		}
	}
	leftPane := paneBorderStyle.Width(leftWidth).Height(paneHeight).Render(strings.Join(leftLines, "\n"))

	var rightLines []string
	rightLines = append(rightLines, sectionTitleStyle.Render("PROPOSAL DIFF & ACTIONS"))
	if m.proposalIdx >= 0 && m.proposalIdx < len(m.proposals) {
		p := m.proposals[m.proposalIdx]
		book := m.bookFor(p.ForgeID)
		var parsed ai.CleanProposal
		_ = json.Unmarshal([]byte(p.ProposedJSON), &parsed)

		rightLines = append(rightLines,
			fmt.Sprintf("Book:       %s (%s)", m.bookTitleFor(p.ForgeID), shortID(p.ForgeID)),
			fmt.Sprintf("Status:     %s   Confidence: %s", p.Status, formatConfidence(p.Confidence)),
			fmt.Sprintf("Provider:   %s / %s   Prompt: %s", p.Provider, p.Model, p.PromptVersion),
		)
		if parsed.Reasoning != "" {
			rightLines = append(rightLines, warnStyle.Render("Reasoning:  ")+parsed.Reasoning)
		}
		rightLines = append(rightLines, "", sectionTitleStyle.Render("FIELD DIFFS"))
		diffs := parsed.DiffLines(bookAsMetadata(book))
		if len(diffs) == 0 {
			rightLines = append(rightLines, mutedStyle.Render("  (no field changes)"))
		} else {
			for _, d := range diffs {
				before, after, ok := strings.Cut(d, " -> ")
				if ok {
					rightLines = append(rightLines, "  "+oldValStyle.Render(before)+" -> "+newValStyle.Render(after))
				} else {
					rightLines = append(rightLines, "  "+d)
				}
			}
		}
		rightLines = append(rightLines, "", mutedStyle.Render("Keys: j/k navigate · a approve · x reject · u revert · d ack · D clear resolved"))
	} else {
		rightLines = append(rightLines, mutedStyle.Render("Select a proposal to inspect."))
	}
	rightPane := paneBorderStyle.Width(rightWidth).Height(paneHeight).Render(strings.Join(rightLines, "\n"))

	return lipgloss.JoinHorizontal(lipgloss.Top, leftPane, rightPane)
}

func (m Model) renderJobsView() string {
	boxWidth := max(60, m.width-2)
	topHeight := max(6, (m.height-6)/2)
	botHeight := max(6, m.height-topHeight-6)

	jobHeader := "LIVE JOB QUEUE (x cancel · space switch pane)"
	if !m.focusHistory {
		jobHeader = "▸ " + jobHeader
	}
	var jobLines []string
	jobLines = append(jobLines, sectionTitleStyle.Render(jobHeader))
	if len(m.jobs) == 0 {
		jobLines = append(jobLines, mutedStyle.Render("  No jobs recorded yet."))
	} else {
		for i, j := range m.jobs {
			if i >= topHeight-2 {
				break
			}
			bookShort := "—"
			if j.ForgeID != nil {
				bookShort = shortID(*j.ForgeID)
			}
			errStr := ""
			if j.Error != nil {
				errStr = " err=" + *j.Error
			}
			line := fmt.Sprintf("#%-4d %-9s %-10s %-9s %s %3.0f%%%s",
				j.ID, j.Type, j.Status, bookShort, asciiProgressBar(j.ProgressPct, 14), j.ProgressPct, errStr)
			if !m.focusHistory && i == m.jobIdx {
				jobLines = append(jobLines, selectedRowStyle.Width(boxWidth-4).Render(line))
			} else {
				jobLines = append(jobLines, line)
			}
		}
	}
	topBox := paneBorderStyle.Width(boxWidth).Height(topHeight).Render(strings.Join(jobLines, "\n"))

	opHeader := "OPERATIONS HISTORY (u revert · space switch pane)"
	if m.focusHistory {
		opHeader = "▸ " + opHeader
	}
	var opLines []string
	opLines = append(opLines, sectionTitleStyle.Render(opHeader))
	if len(m.operations) == 0 {
		opLines = append(opLines, mutedStyle.Render("  No operations recorded yet."))
	} else {
		for i, op := range m.operations {
			if i >= botHeight-2 {
				break
			}
			state := "active"
			if op.RevertedAt != nil {
				state = "reverted"
			}
			line := fmt.Sprintf("#%-4d %-19s %-9s %-10s %-7s %-18s %s",
				op.ID,
				op.CreatedAt.UTC().Format("2006-01-02 15:04:05"),
				shortID(op.ForgeID),
				op.Operation,
				op.Source,
				op.ModelName,
				state,
			)
			if m.focusHistory && i == m.opIdx {
				opLines = append(opLines, selectedRowStyle.Width(boxWidth-4).Render(line))
			} else {
				opLines = append(opLines, line)
			}
		}
	}
	botBox := paneBorderStyle.Width(boxWidth).Height(botHeight).Render(strings.Join(opLines, "\n"))

	return lipgloss.JoinVertical(lipgloss.Left, topBox, botBox)
}

func (m Model) renderStatusBar() string {
	msg := statusOkStyle.Render(m.statusMsg)
	if m.statusErr {
		msg = statusErrStyle.Render(m.statusMsg)
	}
	help := mutedStyle.Render("1-4 tabs · r refresh · s scan · R run ready · L sync lib · q quit")
	gap := max(1, m.width-lipgloss.Width(msg)-lipgloss.Width(help)-2)
	return statusBarStyle.Width(m.width).Render(msg + strings.Repeat(" ", gap) + help)
}

func (m Model) bookFor(forgeID string) store.Book {
	for _, b := range m.books {
		if b.ForgeID == forgeID {
			return b
		}
	}
	return store.Book{ForgeID: forgeID}
}

func (m Model) bookTitleFor(forgeID string) string {
	b := m.bookFor(forgeID)
	if b.Title != "" {
		return b.Title
	}
	return shortID(forgeID)
}

func formatConfidence(c float64) string {
	s := fmt.Sprintf("%3.0f%%", c*100)
	switch {
	case c >= 0.90:
		return statusOkStyle.Render(s)
	case c >= 0.70:
		return warnStyle.Render(s)
	default:
		return statusErrStyle.Render(s)
	}
}

func asciiProgressBar(pct float64, width int) string {
	filled := int(min(100, max(0, pct)) / 100.0 * float64(width))
	return "[" + aquaStyle.Render(strings.Repeat("█", filled)) + mutedStyle.Render(strings.Repeat("░", max(0, width-filled))) + "]"
}

func shortID(id string) string {
	return identity.ShortID(id)
}

func bookAsMetadata(b store.Book) media.Metadata {
	return media.Metadata{
		ForgeID:     b.ForgeID,
		Author:      b.Author,
		Title:       b.Title,
		Album:       b.Title,
		Series:      b.Series,
		SeriesIndex: b.SeriesIndex,
		Narrator:    b.Narrator,
		Year:        b.Year,
		AudibleASIN: b.AudibleASIN,
	}
}

func formatDuration(sec float64) string {
	if sec <= 0 {
		return "—"
	}
	total := int(sec)
	h := total / 3600
	minVal := (total % 3600) / 60
	if h > 0 {
		return fmt.Sprintf("%dh%02dm", h, minVal)
	}
	return fmt.Sprintf("%dm%02ds", minVal, total%60)
}

func formatAudioStream(bitrateKbps, channels int) string {
	if bitrateKbps <= 0 && channels <= 0 {
		return "—"
	}
	if bitrateKbps > 0 && channels > 0 {
		return fmt.Sprintf("%d/%d", bitrateKbps, channels)
	}
	if bitrateKbps > 0 {
		return fmt.Sprintf("%d/—", bitrateKbps)
	}
	return fmt.Sprintf("—/%d", channels)
}
