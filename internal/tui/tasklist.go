package tui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

type taskList struct {
	panelBase
	tasks map[string]*taskState
	order []string
}

func newTaskList() *taskList { return &taskList{} }

func (t *taskList) SetTasks(tasks map[string]*taskState, order []string) {
	t.tasks = tasks
	t.order = order
}

func (t *taskList) Update(msg tea.Msg) (tea.Model, tea.Cmd) { return t, nil }

func (t *taskList) View() string {
	view := title(t.loc("TUITasksTitle")) + "\n\n"

	if len(t.tasks) == 0 {
		return view + dimmed(t.loc("TUIEmptyTasks"))
	}

	start := len(t.order) - (t.height - 4)
	if start < 0 {
		start = 0
	}

	for i := start; i < len(t.order); i++ {
		taskID := t.order[i]
		task := t.tasks[taskID]
		if task == nil {
			continue
		}

		status := ""
		switch task.Step {
		case taskStepComplete:
			status = successBadge.Render(t.loc("TUITaskOK"))
		case taskStepFailed:
			status = errorBadge.Render(t.loc("TUITaskErr"))
		default:
			if task.Progress > 0 {
				status = runningBadge.Render(t.loc("TUITaskRun"))
			} else {
				status = infoBadge.Render(t.loc("TUITaskPending"))
			}
		}

		progress := renderProgressBar(task.Progress, 20)
		view += fmt.Sprintf("%s %s %s\n", status, progress, task.ID)
	}

	return view
}

func renderProgressBar(progress float64, width int) string {
	filled := int(progress * float64(width))
	if filled > width {
		filled = width
	}
	if filled < 0 {
		filled = 0
	}
	empty := width - filled

	bar := progressBarStyle.Render(strings.Repeat("█", filled))
	bar += progressEmptyStyle.Render(strings.Repeat("░", empty))

	return fmt.Sprintf("[%s] %3.0f%%", bar, progress*100)
}
