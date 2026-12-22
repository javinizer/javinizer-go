package tui

import (
	"os"
	"path/filepath"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestResolveMoveMode verifies the --move flag overrides config, otherwise config wins.
func TestResolveMoveMode(t *testing.T) {
	tests := []struct {
		name            string
		configMoveFiles bool
		moveFlagSet     bool
		moveFlagValue   bool
		want            bool
	}{
		{"config true, no flag", true, false, false, true},
		{"config false, no flag", false, false, false, false},
		{"flag overrides config to true", false, true, true, true},
		{"flag overrides config to false", true, true, false, false},
		{"flag set, config true, flag false -> false", true, true, false, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, ResolveMoveMode(tc.configMoveFiles, tc.moveFlagSet, tc.moveFlagValue))
		})
	}
}

// TestValidateMoveLinkMode verifies move mode and link mode are mutually exclusive,
// regardless of whether move mode came from config or the --move flag (issue #36).
func TestValidateMoveLinkMode(t *testing.T) {
	tests := []struct {
		name      string
		effective bool
		linkMode  organizer.LinkMode
		wantErr   bool
	}{
		{"move on, link none -> ok", true, organizer.LinkModeNone, false},
		{"move off, link hard -> ok", false, organizer.LinkModeHard, false},
		{"move off, link soft -> ok", false, organizer.LinkModeSoft, false},
		{"move on, link hard -> error", true, organizer.LinkModeHard, true},
		{"move on, link soft -> error", true, organizer.LinkModeSoft, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateMoveLinkMode(tc.effective, tc.linkMode)
			if tc.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

// TestSaveConfigNoOpWithoutPath verifies saveConfig is a no-op when no config path
// is set (e.g. config not yet written), so it never crashes the TUI.
func TestSaveConfigNoOpWithoutPath(t *testing.T) {
	m := New(TUIModelConfig{})
	// configPath is empty by default
	m.settingsMgr.snapshot.MoveFiles = true
	assert.NotPanics(t, func() { m.saveConfig() })
}

// TestSaveConfigNoOpWhenFileUnreadable verifies saveConfig logs and does not panic
// when the on-disk config cannot be reloaded, and leaves the file untouched.
func TestSaveConfigNoOpWhenFileUnreadable(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")

	// Write invalid YAML so config.Update's internal load fails
	invalid := []byte("output: [invalid\n  not: valid")
	require.NoError(t, os.WriteFile(configPath, invalid, 0o644))

	m := New(TUIModelConfig{})
	m.SetConfigPath(configPath)
	m.settingsMgr.snapshot.MoveFiles = true
	assert.NotPanics(t, func() { m.saveConfig() })

	// The corrupt file must be left as-is (no partial write)
	content, err := os.ReadFile(configPath)
	require.NoError(t, err)
	assert.Equal(t, string(invalid), string(content), "corrupt config must not be rewritten")
}

// TestHandleSettingsKeys_ToggleMoveFiles verifies the real TUI keypress path:
// a space at settings cursor 3 toggles moveFiles, syncs the processor, and persists.
func TestHandleSettingsKeys_ToggleMoveFiles(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	cfg := config.DefaultConfig(nil, nil)
	cfg.Output.Operation.MoveFiles = false
	require.NoError(t, config.Save(cfg, configPath))

	loaded, err := config.Load(configPath)
	require.NoError(t, err)
	m := New(TUIModelConfig{MoveFiles: loaded.Output.Operation.MoveFiles})
	m.SetConfigPath(configPath)
	m.viewMgr.switchTo(viewSettings)
	m.settingsMgr.cursor = 3 // "Move Files" row

	require.False(t, m.settingsMgr.snapshot.MoveFiles)

	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{' '}})
	m2 := updated.(*Model)

	assert.True(t, m2.settingsMgr.snapshot.MoveFiles, "space at cursor 3 should toggle moveFiles on")

	reloaded, err := config.Load(configPath)
	require.NoError(t, err)
	assert.True(t, reloaded.Output.Operation.MoveFiles, "toggle should persist move_files")

	// Toggle back off through the same keypress path (true -> false)
	updated2, _ := m2.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{' '}})
	m3 := updated2.(*Model)
	assert.False(t, m3.settingsMgr.snapshot.MoveFiles, "second space should toggle moveFiles off")
	reloaded2, err := config.Load(configPath)
	require.NoError(t, err)
	assert.False(t, reloaded2.Output.Operation.MoveFiles, "toggle-off should persist")
}

// TestHandleSettingsKeys_ToggleMoveFiles_RefusedWithLinkMode verifies the runtime
// guard: enabling move mode is refused while link mode is active, since move+link
// is mutually exclusive (ValidateMoveLinkMode rejects it at startup). The toggle
// must not change moveFiles, sync the processor, or persist.
func TestHandleSettingsKeys_ToggleMoveFiles_RefusedWithLinkMode(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	cfg := config.DefaultConfig(nil, nil)
	cfg.Output.Operation.MoveFiles = false
	require.NoError(t, config.Save(cfg, configPath))

	loaded, err := config.Load(configPath)
	require.NoError(t, err)
	m := New(TUIModelConfig{MoveFiles: loaded.Output.Operation.MoveFiles})
	m.SetConfigPath(configPath)
	m.SetLinkMode(organizer.LinkModeHard) // simulate --link-mode hard
	m.viewMgr.switchTo(viewSettings)
	m.settingsMgr.cursor = 3 // "Move Files" row

	svc := &processingCoordinator{}
	svc.opts.Store(ProcessorOptions{})
	m.SetSortService(svc)
	require.False(t, m.settingsMgr.snapshot.MoveFiles)

	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{' '}})
	m2 := updated.(*Model)

	assert.False(t, m2.settingsMgr.snapshot.MoveFiles, "move mode must NOT enable while link mode is active")
	assert.False(t, svc.LoadOptions().MoveFiles, "processor must remain in copy mode")

	reloaded, err := config.Load(configPath)
	require.NoError(t, err)
	assert.False(t, reloaded.Output.Operation.MoveFiles, "refused toggle must not persist move_files")

	require.NotEmpty(t, m2.logState.logs, "a warning should be logged when the toggle is refused")
	last := m2.logState.logs[len(m2.logState.logs)-1]
	assert.Equal(t, "warn", last.Level, "refused toggle should log a warning")
}
