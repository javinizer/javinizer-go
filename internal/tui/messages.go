package tui

import (
	"time"
)

type sortEventMsg struct {
	Event SortEvent
}

type logMsg struct {
	Level     string
	Message   string
	Timestamp time.Time
}

type errorMsg struct {
	Error error
}

type tickMsg time.Time

type quitMsg struct{}

type rescanMsg struct {
	Path string
}
