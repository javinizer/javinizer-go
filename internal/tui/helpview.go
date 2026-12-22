package tui

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

type helpView struct {
	panelBase
}

func newHelpView() *helpView { return &helpView{} }

func (h *helpView) Update(msg tea.Msg) (tea.Model, tea.Cmd) { return h, nil }

var helpSections = []struct {
	titleKey string
	items    [][2]string
}{
	{"TUIHelpGlobalKeys", [][2]string{
		{"?", "TUIHelpActionToggleHelp"}, {"q/Ctrl+C", "TUIHelpActionQuit"},
		{"1-3", "TUIHelpActionSwitchViews"}, {"Tab", "TUIHelpActionCycleViews"},
	}},
	{"TUIHelpBrowserSection", [][2]string{
		{"m", "TUIHelpActionManualSearch"}, {"f", "TUIHelpActionChangeFolder"},
		{"r", "TUIHelpActionRefresh"}, {"↑/k", "TUIHelpActionMoveUp"},
		{"↓/j", "TUIHelpActionMoveDown"}, {"Space", "TUIHelpActionToggleSelection"},
		{"a", "TUIHelpActionSelectAll"}, {"A", "TUIHelpActionDeselectAll"},
		{"Enter", "TUIHelpActionStartProcessing"}, {"p", "TUIHelpActionPauseResume"},
	}},
	{"TUIHelpLogsSection", [][2]string{
		{"↑/k", "TUIHelpActionScrollUp"}, {"↓/j", "TUIHelpActionScrollDown"},
		{"g", "TUIHelpActionGoTop"}, {"G", "TUIHelpActionGoBottom"},
		{"a", "TUIHelpActionToggleAutoScroll"},
	}},
	{"TUIHelpSettingsSection", [][2]string{
		{"↑/k ↓/j", "TUIHelpActionMoveUp"}, {"Space", "TUIHelpActionToggleSetting"},
		{"←/→ Enter", "TUIHelpActionCycleChoice"},
	}},
}

func (h *helpView) View() string {
	var b strings.Builder
	b.WriteString(title(h.loc("TUIHelpTitle")) + "\n\n")
	for i, sec := range helpSections {
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString(helpKeyStyle.Render(h.loc(sec.titleKey)) + "\n")
		for _, item := range sec.items {
			b.WriteString("  " + item[0] + " - " + h.loc(item[1]) + "\n")
		}
	}
	b.WriteString(dimmed(h.loc("TUIHelpFoldersNote")))
	return b.String()
}
