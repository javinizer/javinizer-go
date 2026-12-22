package tui

import (
	"fmt"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

type dashboard struct {
	panelBase
	stats       jobStats
	elapsedTime time.Duration
}

func newDashboard() *dashboard {
	return &dashboard{}
}

func (d *dashboard) UpdateStats(stats jobStats, elapsed time.Duration) {
	d.stats = stats
	d.elapsedTime = elapsed
}

func (d *dashboard) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	return d, nil
}

func (d *dashboard) View() string {
	view := title(d.loc("TUIDashboardTitle")) + "\n\n"

	view += fmt.Sprintf("%-10s %d\n", d.loc("TUIDashTotal"), d.stats.Total)
	view += fmt.Sprintf("%-10s %s\n", d.loc("TUIDashRunning"), runningBadge.Render(fmt.Sprintf("%d", d.stats.Running)))
	view += fmt.Sprintf("%-10s %s\n", d.loc("TUIDashSuccess"), success(fmt.Sprintf("%d", d.stats.success)))
	view += fmt.Sprintf("%-10s %s\n", d.loc("TUIDashFailed"), errorStyled(fmt.Sprintf("%d", d.stats.Failed)))
	view += fmt.Sprintf("\n%-10s %.1f%%\n", d.loc("TUIDashProgress"), d.stats.OverallProgress*100)
	view += fmt.Sprintf("%-10s %v\n", d.loc("TUIDashElapsed"), d.elapsedTime.Round(time.Second))

	return view
}
