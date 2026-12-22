package tui

import tea "github.com/charmbracelet/bubbletea"

type header struct {
	panelBase
	stats jobStats
}

func newHeader() *header                 { return &header{} }
func (h *header) SetWidth(width int)     { h.width = width }
func (h *header) UpdateStats(s jobStats) { h.stats = s }

func (h *header) View() string {
	title := "Javinizer TUI"
	if h.localizer != nil {
		title = h.localizer.Localize("TUIAppTitle")
	}
	return headerStyle.Render(title)
}

var _ tea.Model = (*header)(nil)

func (h *header) Update(msg tea.Msg) (tea.Model, tea.Cmd) { return h, nil }
