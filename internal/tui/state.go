package tui

type state struct {
	Cursor      int
	FileCount   int
	SelectedIdx int

	EditingPath bool

	IsProcessing       bool
	IsPaused           bool
	ProcessingComplete bool
}

func newState() *state {
	return &state{
		Cursor:             0,
		FileCount:          0,
		SelectedIdx:        0,
		EditingPath:        false,
		IsProcessing:       false,
		IsPaused:           false,
		ProcessingComplete: false,
	}
}

func isValidView(view viewMode) bool {
	return view >= viewBrowser && view <= viewHelp
}
