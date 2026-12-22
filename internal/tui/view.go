package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
)

// View renders the TUI
func (m *Model) View() string {
	if !m.ready {
		return m.loc("TUIInitializing")
	}

	if m.quitting {
		return m.loc("TUIShuttingDown") + "\n"
	}

	var content string

	if m.manualSearch.showing {
		return m.manualSearch.ViewLocalized(m.Localizer())
	}
	if m.actressMerge.showing {
		return m.actressMerge.ViewLocalized(m.Localizer())
	}
	if m.folderPicker.showing {
		return m.folderPicker.ViewLocalized(m.Localizer())
	}

	switch m.viewMgr.currentView() {
	case viewBrowser:
		content = m.renderBrowserView()
	case viewDashboard:
		content = m.renderDashboardView()
	case viewLogs:
		content = m.renderLogsView()
	case viewSettings:
		content = m.renderSettingsView()
	case viewHelp:
		content = m.renderHelpView()
	}

	header := m.renderHeader()
	footer := m.renderFooter()

	mainView := lipgloss.JoinVertical(
		lipgloss.Left,
		header,
		content,
		footer,
	)

	return mainView
}

func (m *Model) renderHeader() string {
	titleText := m.loc("TUIAppTitle")
	if m.settingsMgr.get().DryRun {
		titleText += " " + warning(m.loc("TUIHeaderDryRun"))
	}
	if m.taskTracker.isProcessing.Load() {
		spinners := []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
		elapsed := time.Since(m.startTime)
		spinner := spinners[int(elapsed.Milliseconds()/100)%len(spinners)]
		titleText += " " + runningBadge.Render(spinner+" "+m.loc("TUIProcessing"))
	}
	title := headerStyle.Render(titleText)

	workers := m.loc("TUIWorkers", map[string]any{
		"Running": m.eventSub.Stats().Running,
		"Total":   m.modelCfg.MaxWorkers,
	})

	progress := m.loc("TUIProgress", map[string]any{
		"Percent": fmt.Sprintf("%.0f", m.eventSub.Stats().OverallProgress*100),
	})

	success := fmt.Sprintf("%s %d", success("✓"), m.eventSub.Stats().success)
	failed := ""
	if m.eventSub.Stats().Failed > 0 {
		failed = fmt.Sprintf("%s %d", errorStyled("✗"), m.eventSub.Stats().Failed)
	}

	stats := statusStyle.Render(
		strings.Join([]string{workers, progress, success, failed}, " │ "),
	)

	padding := m.width - lipgloss.Width(title) - lipgloss.Width(stats)
	if padding < 0 {
		padding = 0
	}

	titleBar := lipgloss.JoinHorizontal(
		lipgloss.Top,
		title,
		strings.Repeat(" ", padding),
		stats,
	)

	tabs := m.renderTabs()

	return lipgloss.JoinVertical(lipgloss.Left, titleBar, tabs)
}

func (m *Model) renderTabs() string {
	var tabItems []string

	views := []struct {
		view viewMode
		name string
		key  string
	}{
		{viewBrowser, m.loc("TUITabBrowser"), "1"},
		{viewDashboard, m.loc("TUITabDashboard"), "2"},
		{viewLogs, m.loc("TUITabLogs"), "3"},
		{viewSettings, m.loc("TUITabSettings"), "4"},
	}

	for _, v := range views {
		tabText := fmt.Sprintf("%s %s", v.key, v.name)
		if m.viewMgr.currentView() == v.view {
			tabItems = append(tabItems, activeTabStyle.Render(tabText))
		} else {
			tabItems = append(tabItems, tabStyle.Render(tabText))
		}
	}

	return strings.Join(tabItems, "")
}

func (m *Model) renderFooter() string {
	var pairs [][2]string
	switch m.viewMgr.currentView() {
	case viewBrowser:
		pairs = [][2]string{
			{"f", "TUIHintSource"}, {"o", "TUIHintOutput"}, {"m", "TUIHintManualSearch"},
			{"M", "TUIHintMergeActress"}, {"r", "TUIHintRefresh"}, {"↑↓/jk", "TUIHintNavigate"},
			{keySpace, "TUIHintSelect"}, {"a/A", "TUIHintSelectAllNone"}, {keyEnter, "TUIHintProcess"},
		}
	case viewLogs:
		pairs = [][2]string{
			{"↑↓/jk", "TUIHintScroll"}, {"g/G", "TUIHintTopBottom"}, {"a", "TUIHintAutoScroll"},
		}
	case viewSettings:
		pairs = [][2]string{{"↑↓/jk", "TUIHintNavigate"}, {keySpace, "TUIHintToggle"}}
	case viewHelp:
		pairs = [][2]string{{"?", "TUIHintCloseHelp"}, {"q", "TUIHintQuit"}}
	}
	if m.viewMgr.currentView() != viewHelp {
		pairs = append(pairs, [2]string{keyTab, "TUIHintSwitchView"}, [2]string{"?", "TUIHintHelp"}, [2]string{"q", "TUIHintQuit"})
	}
	keys := make([]string, 0, len(pairs))
	for _, p := range pairs {
		keys = append(keys, helpKey(p[0], m.loc(p[1])))
	}
	return helpSeparatorStyle.Render(strings.Join(keys, " │ "))
}

func (m *Model) renderBrowserView() string {
	if m.browser == nil || m.taskList == nil || m.console == nil {
		return "tui: browser view is unavailable (component not initialized)"
	}

	contentHeight := m.height - 6

	taskHeight := contentHeight * 6 / 10
	consoleHeight := contentHeight * 4 / 10

	if taskHeight < 10 {
		taskHeight = 10
	}
	if consoleHeight < 8 {
		consoleHeight = 8
	}

	loc := m.Localizer()
	m.browser.SetLocalizer(loc)
	m.taskList.SetLocalizer(loc)
	m.console.SetLocalizer(loc)
	browserView := m.browser.View()
	taskView := m.taskList.View()
	consoleView := m.console.View()
	panelWidth := m.width/2 - 2
	if panelWidth < 1 {
		panelWidth = 1
	}

	rightPanel := lipgloss.JoinVertical(
		lipgloss.Left,
		borderStyle.Width(panelWidth).Height(taskHeight).Render(taskView),
		borderStyle.Width(panelWidth).Height(consoleHeight).Render(consoleView),
	)

	return lipgloss.JoinHorizontal(
		lipgloss.Top,
		borderStyle.Width(panelWidth).Render(browserView),
		rightPanel,
	)
}

func (m *Model) renderDashboardView() string {
	if m.dashboard == nil {
		return "tui: dashboard view is unavailable (component not initialized)"
	}

	m.dashboard.SetLocalizer(m.Localizer())
	content := m.dashboard.View()

	if m.taskTracker.processingComplete.Load() && !m.taskTracker.isProcessing.Load() {
		banner := m.renderCompletionBanner()
		content = lipgloss.JoinVertical(lipgloss.Left, banner, "", content)
	}

	return content
}

func (m *Model) renderLogsView() string {
	if m.logViewer == nil {
		return "tui: logs view is unavailable (component not initialized)"
	}
	m.logViewer.SetLocalizer(m.Localizer())
	logs, logScroll, autoScroll := m.logState.snapshot()
	m.logViewer.SetLogs(logs, logScroll, autoScroll)
	return m.logViewer.View()
}

func (m *Model) renderSettingsView() string {
	if m.settingsView == nil {
		return "tui: settings view is unavailable (component not initialized)"
	}

	m.settingsView.SetLocalizer(m.Localizer())
	m.settingsView.UpdateSettings(m.settingsMgr.cursorPos(), m.settingsMgr.get(), m.settingsMgr.languageValue())
	return m.settingsView.View()
}

func (m *Model) renderHelpView() string {
	if m.helpView == nil {
		return "tui: help view is unavailable (component not initialized)"
	}
	m.helpView.SetLocalizer(m.Localizer())
	return m.helpView.View()
}

func (m *Model) renderCompletionBanner() string {
	elapsed := m.taskTracker.completionTime().Sub(m.startTime).Round(time.Second)

	var summary strings.Builder
	summary.WriteString(success("✓ " + m.loc("TUIProcessingComplete") + " "))

	summary.WriteString(m.plural("TUIFilesProcessed", m.taskTracker.totalFilesCount, map[string]any{
		"Elapsed": elapsed,
	}))

	if m.eventSub.Stats().success > 0 || m.eventSub.Stats().Failed > 0 {
		summary.WriteString(" (")
		if m.eventSub.Stats().success > 0 {
			summary.WriteString(success(m.plural("TUISucceeded", m.eventSub.Stats().success)))
		}
		if m.eventSub.Stats().Failed > 0 {
			if m.eventSub.Stats().success > 0 {
				summary.WriteString(", ")
			}
			summary.WriteString(errorStyled(m.plural("TUIFailed", m.eventSub.Stats().Failed)))
		}
		summary.WriteString(")")
	}

	hints := dimmed(m.loc("TUIProcessingHints"))

	bannerWidth := m.width - 4
	if bannerWidth < 1 {
		bannerWidth = 1
	}
	bannerStyle := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("42")).
		Padding(0, 1).
		Width(bannerWidth)

	content := summary.String() + "\n" + hints
	return bannerStyle.Render(content)
}

func helpKey(key, desc string) string {
	return helpKeyStyle.Render(key) + ":" + helpDescStyle.Render(desc)
}

func (m *Model) loc(id string, template ...map[string]any) string {
	if m == nil {
		return id
	}
	return localizeOrKey(m.localizer.Load(), id, template...)
}

func (m *Model) plural(id string, count interface{}, template ...map[string]any) string {
	if m == nil {
		return id
	}
	loc := m.localizer.Load()
	if loc == nil {
		return id
	}
	return loc.Plural(id, count, template...)
}
