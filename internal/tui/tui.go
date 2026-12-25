// Package tui is a full-screen browser for a report.
package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/list"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/crazyuploader/watchtidy/internal/audit"
	"github.com/crazyuploader/watchtidy/internal/history"
	"github.com/crazyuploader/watchtidy/internal/report"
)

// chrome is how many lines the detail view uses around its scrolling text.
const chrome = 4

var (
	openKey = key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "show dates"))
	backKey = key.NewBinding(key.WithKeys("esc", "backspace", "enter"))
	quitKey = key.NewBinding(key.WithKeys("q"))
	stopKey = key.NewBinding(key.WithKeys("ctrl+c"))
	topKey  = key.NewBinding(key.WithKeys("g", "home"))
	endKey  = key.NewBinding(key.WithKeys("G", "end"))

	bold  = lipgloss.NewStyle().Bold(true)
	faint = lipgloss.NewStyle().Faint(true)
)

type row struct {
	report.Group
	service, section string
}

func (r row) FilterValue() string { return r.Group.Title.String() }
func (r row) Title() string       { return r.Group.Title.String() }
func (r row) Description() string {
	if len(r.Items) == 0 {
		return r.service + ". " + r.section
	}
	return fmt.Sprintf("%s, %s. %s", r.service, r.Count(), r.section)
}

// Model shows a list of titles, or the dates for the one that is open.
type Model struct {
	list          list.Model
	detail        viewport.Model
	open          bool
	width, height int
	location      *time.Location
}

// New returns a model for the report. Dates are shown in the given time zone.
func New(r audit.Report, location *time.Location) Model {
	var rows []list.Item
	for _, service := range r.Services {
		for _, section := range report.Sections(r.Primary, service) {
			for _, group := range report.Groups(section.Items) {
				rows = append(rows, row{Group: group, service: service.Name, section: section.Name})
			}
		}
		for _, title := range service.Whole {
			rows = append(rows, row{Group: report.Group{Title: title}, service: service.Name, section: report.WholeName})
		}
	}
	l := list.New(rows, list.NewDefaultDelegate(), 0, 0)
	l.Title = "Differences from " + r.Primary
	l.SetStatusBarItemName("title", "titles")
	l.AdditionalShortHelpKeys = func() []key.Binding { return []key.Binding{openKey} }
	return Model{list: l, detail: viewport.New(), location: location}
}

// Init asks for the background color, which decides the color scheme.
func (m Model) Init() tea.Cmd { return tea.RequestBackgroundColor }

// Update handles one message.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.list.SetSize(msg.Width, msg.Height)
		m.detail.SetWidth(msg.Width)
		m.detail.SetHeight(max(msg.Height-chrome, 0))
		return m, nil
	case tea.BackgroundColorMsg:
		m.list.Styles = list.DefaultStyles(msg.IsDark())
		delegate := list.NewDefaultDelegate()
		delegate.Styles = list.NewDefaultItemStyles(msg.IsDark())
		m.list.SetDelegate(delegate)
		return m, nil
	case tea.KeyPressMsg:
		if key.Matches(msg, stopKey) {
			return m, tea.Interrupt
		}
		if m.open {
			return m.updateDetail(msg)
		}
		if m.list.SettingFilter() {
			break // the user is typing a filter
		}
		if key.Matches(msg, quitKey) {
			return m, tea.Quit
		}
		if selected, ok := m.list.SelectedItem().(row); ok && key.Matches(msg, openKey) {
			m.open = true
			m.detail.SetContent(m.dates(selected.Items))
			m.detail.GotoTop()
			return m, nil
		}
	}
	var cmd tea.Cmd
	m.list, cmd = m.list.Update(msg)
	return m, cmd
}

func (m Model) updateDetail(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	switch {
	case key.Matches(msg, quitKey):
		return m, tea.Quit
	case key.Matches(msg, backKey):
		m.open = false
	case key.Matches(msg, topKey):
		m.detail.GotoTop()
	case key.Matches(msg, endKey):
		m.detail.GotoBottom()
	default:
		m.detail, cmd = m.detail.Update(msg)
	}
	return m, cmd
}

func (m Model) dates(items []audit.Item) string {
	if len(items) == 0 {
		return "No episodes recorded."
	}
	lines := make([]string, 0, len(items))
	for _, item := range items {
		name := item.Number.String()
		if item.Kind == history.Film {
			name = "Film"
		}
		dates := make([]string, 0, len(item.Plays))
		for _, play := range item.Plays {
			if play.At.IsZero() {
				dates = append(dates, "no date")
				continue
			}
			dates = append(dates, play.At.In(m.location).Format("2 Jan 2006 15:04"))
		}
		lines = append(lines, name+"  "+strings.Join(dates, ", "))
	}
	return strings.Join(lines, "\n")
}

// View renders the screen.
func (m Model) View() tea.View {
	content := m.list.View()
	switch selected, ok := m.list.SelectedItem().(row); {
	case m.open && ok:
		content = strings.Join([]string{
			bold.Render(selected.Title()), selected.Description(), m.detail.View(), "",
			faint.Render("up/down scroll, esc back, q quit"),
		}, "\n")
	case len(m.list.Items()) == 0:
		content = "No differences. Press q to quit."
	}
	v := tea.NewView(fit(content, m.width, m.height))
	v.AltScreen = true
	v.WindowTitle = "watchtidy"
	return v
}

// fit crops the content to the window.
func fit(content string, width, height int) string {
	lines := strings.Split(content, "\n")
	lines = lines[:min(len(lines), max(height, 1))]
	for i, line := range lines {
		lines[i] = ansi.Truncate(line, width, "")
	}
	return strings.Join(lines, "\n")
}

// Run shows the report until the user quits. It returns context.Canceled after
// Ctrl+C or when ctx is canceled.
func Run(ctx context.Context, r audit.Report, location *time.Location, options ...tea.ProgramOption) error {
	// The caller handles signals and cancels ctx.
	options = append(options, tea.WithContext(ctx), tea.WithoutSignalHandler())
	_, err := tea.NewProgram(New(r, location), options...).Run()
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, tea.ErrInterrupted):
		return context.Canceled
	case err != nil:
		return fmt.Errorf("show the report: %w", err)
	}
	return nil
}
