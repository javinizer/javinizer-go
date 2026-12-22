package tui

import (
	"fmt"
	"strings"
)

type settingsManager struct {
	snapshot settingsSnapshot
	cursor   int
	language string

	deps settingsManagerDeps
}

type settingsManagerDeps struct {
	apply func(snapshot settingsSnapshot)
	log   func(level, message string)
}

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

func (sm *settingsManager) get() settingsSnapshot {
	return sm.snapshot
}

func (sm *settingsManager) cursorPos() int {
	return sm.cursor
}

func (sm *settingsManager) languageValue() string {
	return sm.language
}

func (sm *settingsManager) setLanguage(lang string) {
	lang = strings.TrimSpace(lang)
	if lang == "" || strings.EqualFold(lang, autoSettingValue) {
		lang = autoSettingValue
	}
	sm.language = lang
}

func (sm *settingsManager) moveCursor(delta int) {
	maxSettings := settingLanguageRow
	sm.cursor += delta
	if sm.cursor < 0 {
		sm.cursor = 0
	} else if sm.cursor > maxSettings {
		sm.cursor = maxSettings
	}
}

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

func (sm *settingsManager) setDryRun(dryRun bool) {
	sm.snapshot.DryRun = dryRun
	sm.apply()
	if dryRun && sm.deps.log != nil {
		sm.deps.log("info", "DRY RUN mode enabled - no changes will be made")
	}
}

func (sm *settingsManager) setMoveFiles(moveFiles bool) {
	sm.snapshot.MoveFiles = moveFiles
	sm.apply()
}

func (sm *settingsManager) setUpdateMode(updateMode bool) {
	sm.snapshot.UpdateMode = updateMode
	if updateMode {
		sm.snapshot.OrganizeEnabled = false
	} else {
		sm.snapshot.OrganizeEnabled = true
	}
	sm.apply()
}

func (sm *settingsManager) apply() {
	if sm.deps.apply != nil {
		sm.deps.apply(sm.snapshot)
	}
}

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
