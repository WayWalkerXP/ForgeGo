package tui

import (
	"context"
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/table"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/waywalkerxp/forgego/internal/api"
	"github.com/waywalkerxp/forgego/internal/jobs"
	"github.com/waywalkerxp/forgego/internal/store"
)

// Tab identifies the active top-level screen in the TUI.
type Tab int

const (
	TabIncoming Tab = iota
	TabLibrary
	TabReview
	TabJobs
)

type snapshotMsg struct {
	books      []store.Book
	proposals  []store.AIProposal
	jobs       []store.Job
	operations []store.Operation
	err        error
}

type actionResultMsg struct {
	message string
	err     error
}

type sseConnectedMsg struct {
	ch  <-chan jobs.Event
	err error
}

type sseEventMsg struct {
	evt jobs.Event
	ok  bool
}

// Model is the Bubble Tea state container for forge's thin TUI client.
type Model struct {
	ctx    context.Context
	client *api.Client

	width  int
	height int

	activeTab Tab
	searching bool
	search    textinput.Model

	incomingTable table.Model
	booksTable    table.Model
	books         []store.Book
	incomingBooks []store.Book
	libraryBooks  []store.Book
	proposals     []store.AIProposal
	jobs          []store.Job
	operations    []store.Operation

	proposalIdx  int
	jobIdx       int
	opIdx        int
	focusHistory bool // on TabJobs, toggles focus between Job Queue and Operations History

	sseCh        <-chan jobs.Event
	sseConnected bool

	statusMsg string
	statusErr bool
}

// NewModel builds an initialized TUI Model connected to client.
func NewModel(ctx context.Context, client *api.Client) Model {
	ti := textinput.New()
	ti.Placeholder = "Search author, title, series, ASIN..."
	ti.CharLimit = 128
	ti.Width = 42

	incomingCols := []table.Column{
		{Title: "RUN", Width: 4},
		{Title: "FORGE_ID", Width: 10},
		{Title: "STATUS", Width: 14},
		{Title: "AUTHOR", Width: 19},
		{Title: "TITLE", Width: 26},
		{Title: "SERIES", Width: 12},
		{Title: "FMT", Width: 5},
		{Title: "BR/CH", Width: 6},
		{Title: "DUR", Width: 7},
	}
	inTable := table.New(
		table.WithColumns(incomingCols),
		table.WithFocused(true),
		table.WithHeight(16),
	)
	inTable.SetStyles(gruvboxTableStyles())

	cols := []table.Column{
		{Title: "FORGE_ID", Width: 10},
		{Title: "STATUS", Width: 14},
		{Title: "AUTHOR", Width: 20},
		{Title: "TITLE", Width: 28},
		{Title: "SERIES", Width: 14},
		{Title: "FMT", Width: 5},
		{Title: "BR/CH", Width: 6},
		{Title: "DUR", Width: 7},
	}
	t := table.New(
		table.WithColumns(cols),
		table.WithFocused(true),
		table.WithHeight(16),
	)
	t.SetStyles(gruvboxTableStyles())

	return Model{
		ctx:           ctx,
		client:        client,
		width:         120,
		height:        34,
		activeTab:     TabIncoming,
		search:        ti,
		incomingTable: inTable,
		booksTable:    t,
		statusMsg:     "Connected to " + client.BaseURL(),
	}
}

// Run launches the interactive full-screen Bubble Tea program.
func Run(ctx context.Context, client *api.Client) error {
	if _, err := client.Health(ctx); err != nil {
		return fmt.Errorf("cannot reach forge daemon at %s (start it with `forge serve`): %w", client.BaseURL(), err)
	}
	p := tea.NewProgram(NewModel(ctx, client), tea.WithAltScreen(), tea.WithContext(ctx))
	_, err := p.Run()
	return err
}

// Init kicks off the initial API snapshot load and live SSE subscription.
func (m Model) Init() tea.Cmd {
	return tea.Batch(
		m.fetchSnapshotCmd(),
		m.connectSSECmd(),
	)
}

// Update handles keyboard input, terminal resizes, API responses, and live SSE events.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		tableHeight := max(6, m.height-9)
		m.incomingTable.SetHeight(tableHeight)
		m.booksTable.SetHeight(tableHeight)
		return m, nil

	case snapshotMsg:
		if msg.err != nil {
			m.statusMsg = "Refresh failed: " + msg.err.Error()
			m.statusErr = true
			return m, nil
		}
		m.books = msg.books
		m.proposals = msg.proposals
		m.jobs = msg.jobs
		m.operations = msg.operations
		m.rebuildBookRows()
		m.clampCursors()
		return m, nil

	case actionResultMsg:
		if msg.err != nil {
			m.statusMsg = "Error: " + msg.err.Error()
			m.statusErr = true
			return m, nil
		}
		m.statusMsg = msg.message
		m.statusErr = false
		return m, m.fetchSnapshotCmd()

	case sseConnectedMsg:
		if msg.err != nil {
			m.sseConnected = false
			return m, nil
		}
		m.sseCh = msg.ch
		m.sseConnected = true
		return m, waitSSECmd(m.sseCh)

	case sseEventMsg:
		if !msg.ok {
			m.sseConnected = false
			return m, nil
		}
		// Refresh state whenever the server publishes any change from Web UI, CLI, or worker pool.
		m.statusMsg = fmt.Sprintf("live event: %s", msg.evt.Type)
		m.statusErr = false
		return m, tea.Batch(m.fetchSnapshotCmd(), waitSSECmd(m.sseCh))

	case tea.KeyMsg:
		if m.searching {
			return m.handleSearchKey(msg)
		}
		return m.handleNormalKey(msg)
	}

	return m, nil
}

func (m Model) handleSearchKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.searching = false
		m.search.Blur()
		return m, nil
	case "enter":
		m.searching = false
		m.search.Blur()
		return m, m.fetchSnapshotCmd()
	}
	var cmd tea.Cmd
	m.search, cmd = m.search.Update(msg)
	return m, tea.Batch(cmd, m.fetchSnapshotCmd())
}

func (m Model) handleNormalKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c", "q":
		return m, tea.Quit
	case "1":
		m.activeTab = TabIncoming
		return m, nil
	case "2":
		m.activeTab = TabLibrary
		return m, nil
	case "3":
		m.activeTab = TabReview
		return m, nil
	case "4":
		m.activeTab = TabJobs
		return m, nil
	case "tab":
		m.activeTab = (m.activeTab + 1) % 4
		return m, nil
	case "shift+tab":
		m.activeTab = (m.activeTab + 3) % 4
		return m, nil
	case "r":
		m.statusMsg = "Refreshing..."
		m.statusErr = false
		return m, m.fetchSnapshotCmd()
	case "s":
		return m, m.triggerScanCmd()
	case "R":
		return m, m.triggerRunCmd()
	case "L":
		return m, m.triggerLibrarySyncCmd()
	}

	switch m.activeTab {
	case TabIncoming:
		return m.handleIncomingKey(msg)
	case TabLibrary:
		return m.handleLibraryKey(msg)
	case TabReview:
		return m.handleReviewKey(msg)
	case TabJobs:
		return m.handleJobsKey(msg)
	}
	return m, nil
}

func (m Model) handleIncomingKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "/":
		m.searching = true
		m.search.Focus()
		return m, textinput.Blink
	case "m":
		idx := m.incomingTable.Cursor()
		if idx >= 0 && idx < len(m.incomingBooks) {
			return m, m.toggleReadyCmd(m.incomingBooks[idx].ForgeID)
		}
		return m, nil
	case "c":
		idx := m.incomingTable.Cursor()
		if idx >= 0 && idx < len(m.incomingBooks) {
			return m, m.cleanBookCmd(m.incomingBooks[idx].ForgeID)
		}
		return m, nil
	}
	var cmd tea.Cmd
	m.incomingTable, cmd = m.incomingTable.Update(msg)
	return m, cmd
}

func (m Model) handleLibraryKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "/":
		m.searching = true
		m.search.Focus()
		return m, textinput.Blink
	case "c":
		idx := m.booksTable.Cursor()
		if idx >= 0 && idx < len(m.libraryBooks) {
			return m, m.cleanBookCmd(m.libraryBooks[idx].ForgeID)
		}
		return m, nil
	}
	var cmd tea.Cmd
	m.booksTable, cmd = m.booksTable.Update(msg)
	return m, cmd
}

func (m Model) handleReviewKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "j", "down":
		if m.proposalIdx < len(m.proposals)-1 {
			m.proposalIdx++
		}
	case "k", "up":
		if m.proposalIdx > 0 {
			m.proposalIdx--
		}
	case "a":
		if m.proposalIdx >= 0 && m.proposalIdx < len(m.proposals) {
			p := m.proposals[m.proposalIdx]
			if p.Status == store.ProposalPending {
				return m, m.approveProposalCmd(p.ID)
			}
		}
	case "x":
		if m.proposalIdx >= 0 && m.proposalIdx < len(m.proposals) {
			p := m.proposals[m.proposalIdx]
			if p.Status == store.ProposalPending {
				return m, m.rejectProposalCmd(p.ID)
			}
		}
	case "u":
		if m.proposalIdx >= 0 && m.proposalIdx < len(m.proposals) {
			p := m.proposals[m.proposalIdx]
			if opID := m.findRevertibleAIOperation(p.ForgeID); opID > 0 {
				return m, m.revertOperationCmd(opID)
			}
		}
	case "d":
		if m.proposalIdx >= 0 && m.proposalIdx < len(m.proposals) {
			p := m.proposals[m.proposalIdx]
			return m, m.acknowledgeProposalCmd(p.ID)
		}
	case "D":
		return m, m.acknowledgeResolvedProposalsCmd()
	}
	return m, nil
}

func (m Model) handleJobsKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "h", "l", " ":
		m.focusHistory = !m.focusHistory
	case "j", "down":
		if m.focusHistory {
			if m.opIdx < len(m.operations)-1 {
				m.opIdx++
			}
		} else {
			if m.jobIdx < len(m.jobs)-1 {
				m.jobIdx++
			}
		}
	case "k", "up":
		if m.focusHistory {
			if m.opIdx > 0 {
				m.opIdx--
			}
		} else {
			if m.jobIdx > 0 {
				m.jobIdx--
			}
		}
	case "x":
		if !m.focusHistory && m.jobIdx >= 0 && m.jobIdx < len(m.jobs) {
			j := m.jobs[m.jobIdx]
			if j.Status == store.JobStatusQueued || j.Status == store.JobStatusRunning {
				return m, m.cancelJobCmd(j.ID)
			}
		}
	case "u":
		if m.focusHistory && m.opIdx >= 0 && m.opIdx < len(m.operations) {
			op := m.operations[m.opIdx]
			if op.RevertedAt == nil && op.Operation != store.OperationRevert {
				return m, m.revertOperationCmd(op.ID)
			}
		}
	}
	return m, nil
}

func (m *Model) rebuildBookRows() {
	m.incomingBooks = m.incomingBooks[:0]
	m.libraryBooks = m.libraryBooks[:0]

	inRows := make([]table.Row, 0, len(m.books))
	libRows := make([]table.Row, 0, len(m.books))

	for _, b := range m.books {
		series := b.Series
		if series != "" && b.SeriesIndex != "" {
			series = fmt.Sprintf("%s #%s", series, b.SeriesIndex)
		}
		if b.Disposition == store.DispositionShelved || b.Disposition == store.DispositionMissing {
			m.libraryBooks = append(m.libraryBooks, b)
			libRows = append(libRows, table.Row{
				shortID(b.ForgeID),
				string(b.Disposition),
				b.Author,
				b.Title,
				series,
				strings.ToUpper(b.Format),
				formatAudioStream(b.BitrateKbps, b.Channels),
				formatDuration(b.DurationSec),
			})
		} else if b.Disposition != store.DispositionTrashed {
			m.incomingBooks = append(m.incomingBooks, b)
			runMark := "○"
			if b.IncludeInRun {
				runMark = "✓"
			}
			status := string(b.Disposition)
			if b.RuntimeWarning != "" {
				status = "rt_mismatch"
			} else if strings.TrimSpace(b.Author) == "" || strings.TrimSpace(b.Title) == "" {
				status = "needs_meta"
			} else if b.IncludeInRun {
				status = "ready"
			}
			inRows = append(inRows, table.Row{
				runMark,
				shortID(b.ForgeID),
				status,
				b.Author,
				b.Title,
				series,
				strings.ToUpper(b.Format),
				formatAudioStream(b.BitrateKbps, b.Channels),
				formatDuration(b.DurationSec),
			})
		}
	}
	m.incomingTable.SetRows(inRows)
	m.booksTable.SetRows(libRows)
}

func (m *Model) clampCursors() {
	if m.proposalIdx >= len(m.proposals) {
		m.proposalIdx = max(0, len(m.proposals)-1)
	}
	if m.jobIdx >= len(m.jobs) {
		m.jobIdx = max(0, len(m.jobs)-1)
	}
	if m.opIdx >= len(m.operations) {
		m.opIdx = max(0, len(m.operations)-1)
	}
}

func (m Model) findRevertibleAIOperation(forgeID string) int64 {
	for _, op := range m.operations {
		if op.ForgeID == forgeID && op.Operation == store.OperationAIApply && op.RevertedAt == nil {
			return op.ID
		}
	}
	return 0
}

// --- Async API commands ---

func (m Model) fetchSnapshotCmd() tea.Cmd {
	searchQuery := m.search.Value()
	return func() tea.Msg {
		books, err := m.client.ListBooks(m.ctx, searchQuery, "")
		if err != nil {
			return snapshotMsg{err: err}
		}
		proposals, err := m.client.ListInboxProposals(m.ctx)
		if err != nil {
			return snapshotMsg{err: err}
		}
		jobList, err := m.client.ListJobs(m.ctx, "")
		if err != nil {
			return snapshotMsg{err: err}
		}
		ops, err := m.client.ListOperations(m.ctx, "", 50)
		if err != nil {
			return snapshotMsg{err: err}
		}
		return snapshotMsg{
			books:      books,
			proposals:  proposals,
			jobs:       jobList,
			operations: ops,
		}
	}
}

func (m Model) connectSSECmd() tea.Cmd {
	return func() tea.Msg {
		ch, err := m.client.SubscribeEvents(m.ctx)
		return sseConnectedMsg{ch: ch, err: err}
	}
}

func waitSSECmd(ch <-chan jobs.Event) tea.Cmd {
	return func() tea.Msg {
		evt, ok := <-ch
		return sseEventMsg{evt: evt, ok: ok}
	}
}

func (m Model) triggerScanCmd() tea.Cmd {
	return func() tea.Msg {
		j, err := m.client.TriggerScan(m.ctx)
		if err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{message: fmt.Sprintf("Queued scan job #%d", j.ID)}
	}
}

func (m Model) triggerRunCmd() tea.Cmd {
	return func() tea.Msg {
		j, err := m.client.TriggerRun(m.ctx, false)
		if err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{message: fmt.Sprintf("Queued pipeline run job #%d", j.ID)}
	}
}

func (m Model) triggerLibrarySyncCmd() tea.Cmd {
	return func() tea.Msg {
		j, err := m.client.TriggerLibrarySync(m.ctx)
		if err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{message: fmt.Sprintf("Queued library sync job #%d", j.ID)}
	}
}

func (m Model) toggleReadyCmd(forgeID string) tea.Cmd {
	return func() tea.Msg {
		b, err := m.client.ToggleBookReady(m.ctx, forgeID, nil)
		if err != nil {
			return actionResultMsg{err: err}
		}
		if b.IncludeInRun {
			return actionResultMsg{message: fmt.Sprintf("Marked %s ready for next run", shortID(forgeID))}
		}
		return actionResultMsg{message: fmt.Sprintf("Removed %s from next run", shortID(forgeID))}
	}
}

func (m Model) cleanBookCmd(forgeID string) tea.Cmd {
	return func() tea.Msg {
		j, err := m.client.CleanBook(m.ctx, forgeID)
		if err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{message: fmt.Sprintf("Queued AI clean job #%d for %s", j.ID, shortID(forgeID))}
	}
}

func (m Model) approveProposalCmd(id int64) tea.Cmd {
	return func() tea.Msg {
		op, err := m.client.ApproveProposal(m.ctx, id, nil)
		if err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{message: fmt.Sprintf("Approved proposal #%d (op #%d)", id, op.ID)}
	}
}

func (m Model) rejectProposalCmd(id int64) tea.Cmd {
	return func() tea.Msg {
		if err := m.client.RejectProposal(m.ctx, id); err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{message: fmt.Sprintf("Rejected proposal #%d", id)}
	}
}

func (m Model) acknowledgeProposalCmd(id int64) tea.Cmd {
	return func() tea.Msg {
		if err := m.client.AcknowledgeProposal(m.ctx, id); err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{message: fmt.Sprintf("Acknowledged proposal #%d", id)}
	}
}

func (m Model) acknowledgeResolvedProposalsCmd() tea.Cmd {
	return func() tea.Msg {
		n, err := m.client.AcknowledgeResolvedProposals(m.ctx)
		if err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{message: fmt.Sprintf("Cleared %d resolved proposal(s)", n)}
	}
}

func (m Model) cancelJobCmd(id int64) tea.Cmd {
	return func() tea.Msg {
		ok, err := m.client.CancelJob(m.ctx, id)
		if err != nil {
			return actionResultMsg{err: err}
		}
		if ok {
			return actionResultMsg{message: fmt.Sprintf("Cancelled job #%d", id)}
		}
		return actionResultMsg{message: fmt.Sprintf("Job #%d was not active", id)}
	}
}

func (m Model) revertOperationCmd(id int64) tea.Cmd {
	return func() tea.Msg {
		rev, err := m.client.RevertOperation(m.ctx, id)
		if err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{message: fmt.Sprintf("Reverted op #%d (audit #%d)", id, rev.ID)}
	}
}

// State accessors for testing & inspection.
func (m Model) Books() []store.Book           { return m.books }
func (m Model) Proposals() []store.AIProposal { return m.proposals }
func (m Model) Jobs() []store.Job             { return m.jobs }
func (m Model) Operations() []store.Operation { return m.operations }
func (m Model) ActiveTab() Tab                { return m.activeTab }
func (m Model) StatusMessage() string         { return m.statusMsg }
func (m Model) SSEConnected() bool            { return m.sseConnected }
