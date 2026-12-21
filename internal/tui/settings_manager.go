package tui

import (
	"fmt"
	"strings"
)

// settingsManager manages the TUI settings snapshot and cursor.
// Extracted from Model to localize all settings-related state and mutations.
// Holds a narrow deps struct for pushing settings to the processingCoordinator
// instead of a *Model back-reference.
type settingsManager struct {
	snapshot settingsSnapshot
	cursor   int
	language string

	// Narrow deps — set once during construction
	deps settingsManagerDeps
}

// settingsManagerDeps holds the narrow interface the settingsManager needs
// to push settings changes to the processing pipeline and log changes.
// Replaces a full *Model back-reference.
type settingsManagerDeps struct {
	// apply pushes the full settings snapshot to the processor.
	apply func(snapshot settingsSnapshot)
	// log records a user-visible message about a settings change.
	log func(level, message string)
}

// newSettingsManager creates a settingsManager with default settings.
func newSettingsManager(deps settingsManagerDeps, extrafanartCfg bool, moveFilesCfg bool) settingsManager {
	return settingsManager{
		snapshot: settingsSnapshot{
			ScrapeEnabled:       true,
			DownloadEnabled:     true,
			DownloadExtrafanart: extrafanartCfg,
			OrganizeEnabled:     true,
			NFOEnabled:          true,
			MoveFiles:           moveFilesCfg,
		},
		cursor:   0,
		language: autoSettingValue,
		deps:     deps,
	}
}

// get returns the current settings snapshot (value copy).
func (sm *settingsManager) get() settingsSnapshot {
	return sm.snapshot
}

// cursorPos returns the current cursor position in the settings view.
func (sm *settingsManager) cursorPos() int {
	return sm.cursor
}

// languageValue returns the current ui.language selection ("auto" or an
// explicit BCP 47 tag). It is a presentation preference, not a processing
// option, so it is tracked separately from settingsSnapshot.
func (sm *settingsManager) languageValue() string {
	return sm.language
}

// setLanguage records the resolved ui.language preference (e.g. from cfg at
// startup or after a live change).
func (sm *settingsManager) setLanguage(lang string) {
	lang = strings.TrimSpace(lang)
	if lang == "" || strings.EqualFold(lang, autoSettingValue) {
		lang = autoSettingValue
	}
	sm.language = lang
}

// moveCursor moves the settings cursor up or down, clamped to [0, maxSettings].
func (sm *settingsManager) moveCursor(delta int) {
	maxSettings := settingLanguageRow // 0-10: 10 toggles + 1 language choice
	sm.cursor += delta
	if sm.cursor < 0 {
		sm.cursor = 0
	} else if sm.cursor > maxSettings {
		sm.cursor = maxSettings
	}
}

// toggle flips the setting at the current cursor position and pushes
// the full snapshot to the processor. Returns a human-readable description
// of the change for logging.
type settingToggle struct {
	field   func(*settingsSnapshot) *bool
	onDesc  string
	offDesc string
}

var settingToggles = [...]settingToggle{
	{func(s *settingsSnapshot) *bool { return &s.DryRun }, "Dry run mode enabled", "Dry run mode disabled"},
	{func(s *settingsSnapshot) *bool { return &s.ForceUpdate }, "Force update enabled - will replace existing files", "Force update disabled"},
	{func(s *settingsSnapshot) *bool { return &s.ForceRefresh }, "Force refresh enabled - will clear DB and rescrape", "Force refresh disabled"},
	{func(s *settingsSnapshot) *bool { return &s.MoveFiles }, "Move mode enabled - files will be moved instead of copied", "Copy mode enabled - files will be copied"},
	{func(s *settingsSnapshot) *bool { return &s.ScrapeEnabled }, "Metadata scraping enabled", "Metadata scraping disabled"},
	{func(s *settingsSnapshot) *bool { return &s.DownloadEnabled }, "Media downloads enabled", "Media downloads disabled"},
	{func(s *settingsSnapshot) *bool { return &s.DownloadExtrafanart }, "Extrafanart downloads enabled", "Extrafanart downloads disabled"},
	{func(s *settingsSnapshot) *bool { return &s.OrganizeEnabled }, "File organization enabled", "File organization disabled"},
	{func(s *settingsSnapshot) *bool { return &s.NFOEnabled }, "NFO generation enabled", "NFO generation disabled"},
	{func(s *settingsSnapshot) *bool { return &s.UpdateMode }, "Update mode enabled - files will remain in place, only metadata updated", "Update mode disabled - file organization re-enabled"},
}

func (sm *settingsManager) toggle() string {
	var desc string
	if sm.cursor >= 0 && sm.cursor < len(settingToggles) {
		t := settingToggles[sm.cursor]
		field := t.field(&sm.snapshot)
		*field = !*field
		if sm.cursor == len(settingToggles)-1 {
			sm.snapshot.OrganizeEnabled = !*field
		}
		if *field {
			desc = t.onDesc
		} else {
			desc = t.offDesc
		}
	}

	sm.apply()

	return desc
}

// setDryRun sets the dry-run mode and pushes the snapshot.
func (sm *settingsManager) setDryRun(dryRun bool) {
	sm.snapshot.DryRun = dryRun
	sm.apply()
	if dryRun && sm.deps.log != nil {
		sm.deps.log("info", "DRY RUN mode enabled - no changes will be made")
	}
}

// setMoveFiles sets the move-files mode and pushes the snapshot.
func (sm *settingsManager) setMoveFiles(moveFiles bool) {
	sm.snapshot.MoveFiles = moveFiles
	sm.apply()
}

// setUpdateMode sets update mode and pushes the snapshot.
// When update mode is enabled, file organization is automatically disabled.
// When update mode is disabled, file organization is automatically re-enabled.
func (sm *settingsManager) setUpdateMode(updateMode bool) {
	sm.snapshot.UpdateMode = updateMode
	if updateMode {
		sm.snapshot.OrganizeEnabled = false
	} else {
		sm.snapshot.OrganizeEnabled = true
	}
	sm.apply()
}

// apply pushes the full snapshot to the processor via deps.
// This is the centralized push method — callers should use this after
// any direct mutation of sm.snapshot (e.g., from manualSearchDeps).
func (sm *settingsManager) apply() {
	if sm.deps.apply != nil {
		sm.deps.apply(sm.snapshot)
	}
}

// cycleLanguage advances the language choice row by delta (typically ±1) and
// wraps within the supported locale list. It returns the new language tag, a
// flag indicating whether the selection actually changed, and a
// human-readable description for logging. Language is a presentation
// preference, so the processing snapshot is untouched.
func (sm *settingsManager) cycleLanguage(delta int) (string, bool, string) {
	choices := supportedLanguages()
	idx := 0
	for i, c := range choices {
		if strings.EqualFold(c, sm.language) {
			idx = i
			break
		}
	}
	n := len(choices)
	newIdx := (idx + delta) % n
	if newIdx < 0 {
		newIdx += n
	}
	next := choices[newIdx]
	if strings.EqualFold(next, sm.language) {
		return sm.language, false, ""
	}
	sm.language = next
	return next, true, fmt.Sprintf("Interface language set to %s", next)
}
