package tui

import (
	tea "github.com/charmbracelet/bubbletea"
	"github.com/javinizer/javinizer-go/internal/tui/localization"
)

type header struct {
	width     int
	stats     jobStats
	localizer *localization.Localizer
}

func newHeader() *header {
	return &header{}
}

func (h *header) SetWidth(width int) {
	h.width = width
}

func (h *header) SetLocalizer(l *localization.Localizer) {
	h.localizer = l
}

func (h *header) UpdateStats(stats jobStats) {
	h.stats = stats
}

func (h *header) View() string {
	title := "Javinizer TUI"
	if h.localizer != nil {
		title = h.localizer.Localize("TUIAppTitle")
	}
	return headerStyle.Render(title)
}

var _ tea.Model = (*header)(nil)

func (h *header) Init() tea.Cmd                           { return nil }
func (h *header) Update(msg tea.Msg) (tea.Model, tea.Cmd) { return h, nil }
