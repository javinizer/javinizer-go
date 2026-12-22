package tui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/javinizer/javinizer-go/internal/tui/localization"
)

type logViewer struct {
	logs       []logEntry
	scroll     int
	autoScroll bool
	width      int
	height     int
	localizer  *localization.Localizer
}

func newLogViewer() *logViewer {
	return &logViewer{}
}

func (l *logViewer) SetSize(width, height int) {
	l.width = width
	l.height = height
}

func (l *logViewer) SetLocalizer(loc *localization.Localizer) {
	l.localizer = loc
}

func (l *logViewer) loc(id string, template ...map[string]any) string {
	if l.localizer == nil {
		return id
	}
	return l.localizer.Localize(id, template...)
}

func (l *logViewer) SetLogs(logs []logEntry, scroll int, autoScroll bool) {
	l.logs = logs
	l.scroll = scroll
	l.autoScroll = autoScroll
}

func (l *logViewer) Init() tea.Cmd {
	return nil
}

func (l *logViewer) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	return l, nil
}

func (l *logViewer) View() string {
	view := title(l.loc("TUILogsTitle")) + "\n\n"

	if len(l.logs) == 0 {
		return view + dimmed(l.loc("TUILogsEmpty"))
	}

	start := l.scroll - l.height + 4
	if start < 0 {
		start = 0
	}
	end := l.scroll + 1
	if end > len(l.logs) {
		end = len(l.logs)
	}

	for i := start; i < end; i++ {
		log := l.logs[i]
		timestamp := log.Timestamp.Format("15:04:05")

		var levelStyle lipgloss.Style
		switch log.Level {
		case "debug":
			levelStyle = logDebugStyle
		case "info":
			levelStyle = logInfoStyle
		case "warn":
			levelStyle = logWarnStyle
		case "error":
			levelStyle = logErrorStyle
		default:
			levelStyle = logInfoStyle
		}

		level := levelStyle.Render(fmt.Sprintf("[%-5s]", log.Level))

		maxMessageWidth := l.width - 17
		if maxMessageWidth < 40 {
			maxMessageWidth = 40
		}

		message := log.Message
		if len(message) > maxMessageWidth {
			words := strings.Fields(message)
			var lines []string
			currentLine := ""

			for _, word := range words {
				if len(currentLine)+len(word)+1 <= maxMessageWidth {
					if currentLine == "" {
						currentLine = word
					} else {
						currentLine += " " + word
					}
				} else {
					if currentLine != "" {
						lines = append(lines, currentLine)
					}
					currentLine = word
				}
			}
			if currentLine != "" {
				lines = append(lines, currentLine)
			}

			if len(lines) > 0 {
				view += fmt.Sprintf("%s %s %s\n", dimmed(timestamp), level, lines[0])
				for j := 1; j < len(lines); j++ {
					view += fmt.Sprintf("%s %s %s\n", strings.Repeat(" ", 8), strings.Repeat(" ", 7), lines[j])
				}
			}
		} else {
			view += fmt.Sprintf("%s %s %s\n", dimmed(timestamp), level, message)
		}
	}

	return view
}
