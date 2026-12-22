package tui

import (
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/javinizer/javinizer-go/internal/tui/localization"
)

type panelBase struct {
	width     int
	height    int
	localizer *localization.Localizer
}

func (p *panelBase) SetSize(width, height int)              { p.width, p.height = width, height }
func (p *panelBase) SetLocalizer(l *localization.Localizer) { p.localizer = l }
func (p *panelBase) Init() tea.Cmd                          { return nil }

//nolint:unparam // variadic for API consistency with other components
func (p *panelBase) loc(id string, template ...map[string]any) string {
	return localizeOrKey(p.localizer, id, template...)
}

func localizeOrKey(loc *localization.Localizer, id string, template ...map[string]any) string {
	if loc == nil {
		return id
	}
	return loc.Localize(id, template...)
}

func fgStyle(c lipgloss.Color) lipgloss.Style { return lipgloss.NewStyle().Foreground(c) }
func fgBoldStyle(c lipgloss.Color) lipgloss.Style {
	return lipgloss.NewStyle().Foreground(c).Bold(true)
}

var (
	colorPrimary    = lipgloss.Color("#8B5CF6")
	colorSuccess    = lipgloss.Color("#22C55E")
	colorWarning    = lipgloss.Color("#FBBF24")
	colorError      = lipgloss.Color("#EF4444")
	colorInfo       = lipgloss.Color("#60A5FA")
	colorMuted      = lipgloss.Color("#9CA3AF")
	colorBorder     = lipgloss.Color("#6B7280")
	colorBackground = lipgloss.Color("#111827")
	colorForeground = lipgloss.Color("#F9FAFB")
	colorTab        = lipgloss.Color("#4B5563")
	colorTabActive  = lipgloss.Color("#8B5CF6")
)

var (
	headerStyle         = fgBoldStyle(colorPrimary).Background(colorBackground).Padding(0, 1)
	statusStyle         = fgStyle(colorMuted).Padding(0, 1)
	borderStyle         = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(colorBorder).Padding(0, 1)
	panelStyle          = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(colorBorder).Padding(1, 2)
	titleStyle          = fgBoldStyle(colorPrimary).MarginBottom(1)
	selectedItemStyle   = fgBoldStyle(colorPrimary).PaddingLeft(2)
	unselectedItemStyle = fgStyle(colorForeground).PaddingLeft(2)
	progressBarStyle    = fgStyle(colorPrimary)
	progressEmptyStyle  = fgStyle(colorMuted)

	successBadge       = fgBoldStyle(colorSuccess)
	errorBadge         = fgBoldStyle(colorError)
	warningBadge       = fgBoldStyle(colorWarning)
	infoBadge          = fgBoldStyle(colorInfo)
	runningBadge       = fgBoldStyle(colorPrimary)
	logDebugStyle      = fgStyle(colorMuted)
	logInfoStyle       = fgStyle(colorInfo)
	logWarnStyle       = fgStyle(colorWarning)
	logErrorStyle      = errorBadge
	helpKeyStyle       = runningBadge
	helpDescStyle      = logDebugStyle
	helpSeparatorStyle = fgStyle(colorBorder)
	dimmedStyle        = logDebugStyle
	highlightStyle     = runningBadge
	errorStyle         = errorBadge
	successStyle       = successBadge

	tabStyle       = fgStyle(colorMuted).Background(colorTab).Padding(0, 2).MarginRight(1)
	activeTabStyle = fgBoldStyle(colorForeground).Background(colorTabActive).Padding(0, 2).MarginRight(1)
)

func success(text string) string     { return successStyle.Render(text) }
func errorStyled(text string) string { return errorStyle.Render(text) }
func warning(text string) string     { return warningBadge.Render(text) }
func dimmed(text string) string      { return dimmedStyle.Render(text) }
func highlight(text string) string   { return highlightStyle.Render(text) }
func title(text string) string       { return titleStyle.Render(text) }
