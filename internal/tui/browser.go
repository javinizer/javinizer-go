package tui

import (
	"path/filepath"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/javinizer/javinizer-go/internal/tui/localization"
)

// browser component
type browser struct {
	items       []fileItem
	cursor      int
	width       int
	height      int
	selected    map[string]bool
	sourcePath  string // Current scan path
	destPath    string // Destination path for organized files
	pathDisplay string // Formatted path display for the view
	localizer   *localization.Localizer
}

func newBrowser() *browser {
	return &browser{
		items:    make([]fileItem, 0),
		selected: make(map[string]bool),
	}
}

func (b *browser) SetSize(width, height int) {
	b.width = width
	b.height = height
}

func (b *browser) SetItems(items []fileItem) {
	b.items = items
	if len(items) == 0 {
		b.cursor = 0
	} else if b.cursor >= len(items) {
		b.cursor = len(items) - 1
	}
	if len(b.selected) > 0 {
		valid := make(map[string]struct{}, len(items))
		for _, item := range items {
			valid[item.Path] = struct{}{}
		}
		for path := range b.selected {
			if _, ok := valid[path]; !ok {
				delete(b.selected, path)
			}
		}
	}
}

func (b *browser) SetSourcePath(path string) {
	b.sourcePath = path
	b.pathDisplay = path
}

func (b *browser) SetDestPath(path string) {
	b.destPath = path
}

func (b *browser) SetPathDisplay(display string) {
	b.pathDisplay = display
}

func (b *browser) SetLocalizer(l *localization.Localizer) {
	b.localizer = l
}

func (b *browser) loc(id string, template ...map[string]any) string {
	if b.localizer == nil {
		return id
	}
	return b.localizer.Localize(id, template...)
}

func (b *browser) CursorUp() {
	if b.cursor > 0 {
		b.cursor--
	}
}

func (b *browser) CursorDown() {
	if b.cursor < len(b.items)-1 {
		b.cursor++
	}
}

func (b *browser) ToggleSelection(path string) {
	// Find the item
	var targetItem *fileItem
	for i := range b.items {
		if b.items[i].Path == path {
			targetItem = &b.items[i]
			break
		}
	}

	if targetItem == nil {
		return
	}

	// If it's a directory, toggle all files within it
	if targetItem.IsDir {
		isCurrentlySelected := b.selected[path]
		newState := !isCurrentlySelected

		// Normalize the directory path so that child matching is consistent
		// cross-platform. filepath.Dir returns OS-native separators
		// (backslash on Windows); the input path must be normalized the same
		// way for the equality to succeed when callers pass forward-slash paths.
		normPath := filepath.Clean(path)

		// Toggle all files in this directory
		for i := range b.items {
			if !b.items[i].IsDir && filepath.Dir(b.items[i].Path) == normPath {
				b.selected[b.items[i].Path] = newState
			}
		}

		// Toggle the folder marker itself
		b.selected[path] = newState
	} else {
		// Regular file toggle
		b.selected[path] = !b.selected[path]
	}
}

func (b *browser) SelectAll() {
	for _, item := range b.items {
		b.selected[item.Path] = true
	}
}

func (b *browser) DeselectAll() {
	b.selected = make(map[string]bool)
}

func (b *browser) Init() tea.Cmd {
	return nil
}

func (b *browser) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	return b, nil
}

func (b *browser) View() string {
	// title
	view := title(b.loc("TUIBrowserFilesTitle")) + " " + dimmed(b.loc("TUIBrowserFilesHint")) + "\n"

	sourceDisplay := b.sourcePath
	if sourceDisplay == "" {
		sourceDisplay = "."
	}
	sourceDisplay = truncateStartRunes(sourceDisplay, 40)
	view += dimmed(b.loc("TUIBrowserFrom")+" ") + highlight(sourceDisplay) + "\n"

	destDisplay := b.destPath
	if destDisplay == "" {
		destDisplay = sourceDisplay
	}
	destDisplay = truncateStartRunes(destDisplay, 40)
	view += dimmed(b.loc("TUIBrowserTo")+"   ") + highlight(destDisplay) + "\n\n"

	if len(b.items) == 0 {
		return view + dimmed(b.loc("TUIEmptyBrowser"))
	}

	// Show items around cursor
	start := b.cursor - 5
	if start < 0 {
		start = 0
	}
	end := start + b.height - 4
	if end > len(b.items) {
		end = len(b.items)
	}

	for i := start; i < end; i++ {
		item := b.items[i]
		cursor := "  "
		if i == b.cursor {
			cursor = "> "
		}

		// Tree indentation based on depth
		indent := strings.Repeat("  ", item.Depth)

		// Determine checkbox state
		checkbox := "☐ "
		if item.IsDir {
			// For folders, check if all children are selected
			allChildrenSelected := true
			hasChildren := false
			normPath := filepath.Clean(item.Path)
			for j := range b.items {
				if !b.items[j].IsDir && filepath.Dir(b.items[j].Path) == normPath {
					hasChildren = true
					if !b.selected[b.items[j].Path] {
						allChildrenSelected = false
						break
					}
				}
			}
			if hasChildren && allChildrenSelected {
				checkbox = success("☑ ")
			}
		} else {
			// For files, check direct selection
			if b.selected[item.Path] {
				checkbox = success("☑ ")
			}
		}

		// Add folder icon for directories
		icon := ""
		if item.IsDir {
			icon = "📁 "
		}

		name := truncateEndRunes(item.Name, 30)

		// Show matched status for files
		matchIndicator := ""
		if !item.IsDir && item.Matched {
			matchIndicator = " " + dimmed("["+item.ID+"]")
		}

		view += cursor + indent + checkbox + icon + name + matchIndicator + "\n"
	}

	view += "\n" + b.loc("TUIBrowserFileCount", map[string]any{
		"Current": b.cursor + 1,
		"Total":   len(b.items),
	})
	return view
}

func truncateStartRunes(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes <= 3 {
		return string(runes[len(runes)-maxRunes:])
	}
	return "..." + string(runes[len(runes)-(maxRunes-3):])
}

func truncateEndRunes(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes <= 3 {
		return string(runes[:maxRunes])
	}
	return string(runes[:maxRunes-3]) + "..."
}
