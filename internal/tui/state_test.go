package tui

import (
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestViewManager_SwitchTo(t *testing.T) {
	tests := []struct {
		name         string
		initialView  viewMode
		targetView   viewMode
		expectedView viewMode
	}{
		{
			name:         "switch from browser to dashboard",
			initialView:  viewBrowser,
			targetView:   viewDashboard,
			expectedView: viewDashboard,
		},
		{
			name:         "switch from dashboard to Logs",
			initialView:  viewDashboard,
			targetView:   viewLogs,
			expectedView: viewLogs,
		},
		{
			name:         "switch from Logs to Settings",
			initialView:  viewLogs,
			targetView:   viewSettings,
			expectedView: viewSettings,
		},
		{
			name:         "switch from Settings to Help",
			initialView:  viewSettings,
			targetView:   viewHelp,
			expectedView: viewHelp,
		},
		{
			name:         "switch from Help to browser",
			initialView:  viewHelp,
			targetView:   viewBrowser,
			expectedView: viewBrowser,
		},
		{
			name:         "stay on same view (browser)",
			initialView:  viewBrowser,
			targetView:   viewBrowser,
			expectedView: viewBrowser,
		},
		{
			name:         "stay on same view (dashboard)",
			initialView:  viewDashboard,
			targetView:   viewDashboard,
			expectedView: viewDashboard,
		},
		{
			name:         "invalid view (negative)",
			initialView:  viewBrowser,
			targetView:   viewMode(-1),
			expectedView: viewBrowser, // No change
		},
		{
			name:         "invalid view (too large)",
			initialView:  viewDashboard,
			targetView:   viewMode(10),
			expectedView: viewDashboard, // No change
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			vm := newViewManager()
			// Set initial view by switching from default browser
			if tt.initialView != viewBrowser {
				vm.switchTo(tt.initialView)
			}

			vm.switchTo(tt.targetView)
			assert.Equal(t, tt.expectedView, vm.currentView())
		})
	}
}

func TestViewManager_ToggleHelp(t *testing.T) {
	tests := []struct {
		name         string
		initialView  viewMode
		expectedView viewMode
	}{
		{
			name:         "toggle Help on from browser",
			initialView:  viewBrowser,
			expectedView: viewHelp,
		},
		{
			name:         "toggle Help on from dashboard",
			initialView:  viewDashboard,
			expectedView: viewHelp,
		},
		{
			name:         "toggle Help on from Logs",
			initialView:  viewLogs,
			expectedView: viewHelp,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			vm := newViewManager()
			if tt.initialView != viewBrowser {
				vm.switchTo(tt.initialView)
			}
			vm.toggleHelp()
			assert.Equal(t, tt.expectedView, vm.currentView())
		})
	}

	// Test toggle off: browser → Help → browser
	t.Run("toggle Help off to browser", func(t *testing.T) {
		vm := newViewManager()
		vm.toggleHelp() // browser → Help
		assert.Equal(t, viewHelp, vm.currentView())
		vm.toggleHelp() // Help → browser
		assert.Equal(t, viewBrowser, vm.currentView())
	})

	// Test toggle off: dashboard → Help → dashboard
	t.Run("toggle Help off to dashboard", func(t *testing.T) {
		vm := newViewManager()
		vm.switchTo(viewDashboard)
		vm.toggleHelp() // dashboard → Help
		assert.Equal(t, viewHelp, vm.currentView())
		vm.toggleHelp() // Help → dashboard
		assert.Equal(t, viewDashboard, vm.currentView())
	})

	// Test toggle off: logs → Help → logs
	t.Run("toggle Help off to logs", func(t *testing.T) {
		vm := newViewManager()
		vm.switchTo(viewLogs)
		vm.toggleHelp() // logs → Help
		assert.Equal(t, viewHelp, vm.currentView())
		vm.toggleHelp() // Help → logs
		assert.Equal(t, viewLogs, vm.currentView())
	})
}

func TestSettingsManager_MoveCursor(t *testing.T) {
	sm := newSettingsManager(settingsManagerDeps{}, false, false)

	sm.moveCursor(1)
	assert.Equal(t, 1, sm.cursorPos())

	sm.moveCursor(1)
	assert.Equal(t, 2, sm.cursorPos())

	sm.moveCursor(-1)
	assert.Equal(t, 1, sm.cursorPos())

	// Can't go below 0
	sm.moveCursor(-1)
	sm.moveCursor(-1)
	assert.Equal(t, 0, sm.cursorPos())

	// Can't go above maxSettings (10: 9 toggles + language choice row)
	for i := 0; i < 20; i++ {
		sm.moveCursor(1)
	}
	assert.Equal(t, 10, sm.cursorPos())
}

func TestSettingsManager_Toggle(t *testing.T) {
	// Track apply calls
	var applyCount int
	sm := newSettingsManager(settingsManagerDeps{
		apply: func(s settingsSnapshot) { applyCount++ },
		log:   func(level, message string) {},
	}, false, false)

	// Toggle DryRun (cursor 0)
	sm.moveCursor(0)
	desc := sm.toggle()
	assert.Contains(t, desc, "Dry run mode enabled")
	assert.True(t, sm.get().DryRun)
	assert.Equal(t, 1, applyCount)

	// Toggle again to disable
	desc = sm.toggle()
	assert.Contains(t, desc, "Dry run mode disabled")
	assert.False(t, sm.get().DryRun)
	assert.Equal(t, 2, applyCount)
}

func TestSettingsManager_ToggleUpdateMode(t *testing.T) {
	_ = settingsSnapshot{} // verify type is usable
	sm := newSettingsManager(settingsManagerDeps{
		apply: func(s settingsSnapshot) {},
		log:   func(level, message string) {},
	}, false, false)

	// Toggle UpdateMode (cursor 9)
	sm.moveCursor(9)
	desc := sm.toggle()
	assert.Contains(t, desc, "Update mode enabled")
	assert.True(t, sm.get().UpdateMode)
	assert.False(t, sm.get().OrganizeEnabled, "Organize should be disabled when update mode is on")

	// Toggle again to disable
	desc = sm.toggle()
	assert.Contains(t, desc, "Update mode disabled")
	assert.False(t, sm.get().UpdateMode)
	assert.True(t, sm.get().OrganizeEnabled, "Organize should be re-enabled when update mode is off")
}

func TestSettingsManager_SetUpdateMode(t *testing.T) {
	sm := newSettingsManager(settingsManagerDeps{
		apply: func(s settingsSnapshot) {},
		log:   func(level, message string) {},
	}, false, false)

	sm.setUpdateMode(true)
	assert.True(t, sm.get().UpdateMode)
	assert.False(t, sm.get().OrganizeEnabled, "Organize should be disabled when update mode is on")

	sm.setUpdateMode(false)
	assert.False(t, sm.get().UpdateMode)
	assert.True(t, sm.get().OrganizeEnabled, "Organize should be re-enabled when update mode is off")
}

func TestSettingsManager_LanguageChoice(t *testing.T) {
	sm := newSettingsManager(settingsManagerDeps{}, false, false)
	assert.Equal(t, "auto", sm.languageValue(), "Language should default to auto")

	sm.setLanguage("en")
	assert.Equal(t, "en", sm.languageValue())

	sm.setLanguage("  Auto  ")
	assert.Equal(t, "auto", sm.languageValue(), "setLanguage should normalize empty/auto")

	sm.setLanguage("en")
	next, changed, desc := sm.cycleLanguage(1)
	assert.True(t, changed)
	assert.Equal(t, "ja", next, "Cycling forward from en goes to ja")
	assert.Contains(t, desc, "ja")

	sm.setLanguage("zh-Hant")
	wrapped, changedWrap, _ := sm.cycleLanguage(1)
	assert.True(t, changedWrap)
	assert.Equal(t, "auto", wrapped, "Cycling forward past zh-Hant wraps to auto")

	sm.setLanguage("auto")
	prev, changed2, _ := sm.cycleLanguage(-1)
	assert.True(t, changed2)
	assert.Equal(t, "zh-Hant", prev, "Cycling backward from auto wraps to zh-Hant")
}

func TestHeader_View(t *testing.T) {
	h := newHeader()
	view := h.View()
	assert.Contains(t, view, "Javinizer")
}

func TestBrowser_CursorUp(t *testing.T) {
	b := newBrowser()
	b.SetItems([]fileItem{
		{Path: "/a"}, {Path: "/b"}, {Path: "/c"},
	})
	b.cursor = 2
	b.CursorUp()
	assert.Equal(t, 1, b.cursor)
	// Can't go above 0
	b.cursor = 0
	b.CursorUp()
	assert.Equal(t, 0, b.cursor)
}

func TestBrowser_CursorDown(t *testing.T) {
	b := newBrowser()
	b.SetItems([]fileItem{
		{Path: "/a"}, {Path: "/b"}, {Path: "/c"},
	})
	b.CursorDown()
	assert.Equal(t, 1, b.cursor)
	b.CursorDown()
	assert.Equal(t, 2, b.cursor)
	// Can't go beyond last item
	b.CursorDown()
	assert.Equal(t, 2, b.cursor)
}

func TestBrowser_ToggleSelection_Directory(t *testing.T) {
	b := newBrowser()
	b.SetItems([]fileItem{
		{Path: "/dir", Name: "dir", IsDir: true},
		{Path: "/dir/file1.mp4", Name: "file1.mp4", IsDir: false},
		{Path: "/dir/file2.mp4", Name: "file2.mp4", IsDir: false},
	})
	b.ToggleSelection("/dir")
	assert.True(t, b.selected["/dir"])
	assert.True(t, b.selected["/dir/file1.mp4"])
	assert.True(t, b.selected["/dir/file2.mp4"])
	// Toggle off
	b.ToggleSelection("/dir")
	assert.False(t, b.selected["/dir"])
	assert.False(t, b.selected["/dir/file1.mp4"])
}

func TestBrowser_ToggleSelection_NonexistentPath(t *testing.T) {
	b := newBrowser()
	b.SetItems([]fileItem{{Path: "/a.mp4", Name: "a.mp4"}})
	// Should not panic on unknown path
	b.ToggleSelection("/nonexistent")
	assert.Len(t, b.selected, 0)
}

func TestBrowser_SelectAll(t *testing.T) {
	b := newBrowser()
	b.SetItems([]fileItem{
		{Path: "/a.mp4", Name: "a.mp4"},
		{Path: "/b.mp4", Name: "b.mp4"},
	})
	b.SelectAll()
	assert.True(t, b.selected["/a.mp4"])
	assert.True(t, b.selected["/b.mp4"])
}

func TestBuildFileItemsAndAppendDirFiles(t *testing.T) {
	base := t.TempDir()
	sub := filepath.Join(base, "sub")
	nested := filepath.Join(sub, "nested")
	rootB := filepath.Join(base, "b.mp4")
	rootA := filepath.Join(base, "a.mp4")
	subZ := filepath.Join(sub, "z.mp4")
	subA := filepath.Join(sub, "a.mp4")
	outside := filepath.Join(filepath.Dir(base), "outside.mp4")

	dirFiles := map[string][]models.FileMatchInfo{
		base: {
			{Path: rootB, Name: "b.mp4", Size: 20},
			{Path: rootA, Name: "a.mp4", Size: 10},
		},
		sub: {
			{Path: subZ, Name: "z.mp4", Size: 30},
			{Path: filepath.ToSlash(subA), Name: "a.mp4", Size: 40},
		},
	}
	matchMap := map[string]models.FileMatchInfo{
		rootA: {MovieID: "IPX-001"},
		subA:  {MovieID: "IPX-002"},
	}

	items := buildFileItems(base, dirFiles, []string{base, sub, nested, filepath.Dir(outside)}, matchMap)
	require.Len(t, items, 10)

	assert.True(t, items[0].IsDir)
	assert.Equal(t, base, items[0].Path)
	assert.Equal(t, 0, items[0].Depth)

	assert.Equal(t, "a.mp4", items[1].Name)
	assert.Equal(t, 1, items[1].Depth)
	assert.True(t, items[1].Matched)
	assert.Equal(t, "IPX-001", items[1].ID)

	assert.Equal(t, "b.mp4", items[2].Name)
	assert.False(t, items[2].Matched)

	assert.True(t, items[3].IsDir)
	assert.Equal(t, sub, items[3].Path)
	assert.Equal(t, 0, items[3].Depth)

	assert.Equal(t, "a.mp4", items[4].Name)
	assert.Equal(t, 1, items[4].Depth)
	assert.True(t, items[4].Matched)
	assert.Equal(t, "IPX-002", items[4].ID)

	assert.Equal(t, "z.mp4", items[5].Name)
	assert.False(t, items[5].Matched)

	assert.True(t, items[6].IsDir)
	assert.Equal(t, nested, items[6].Path)
	assert.Equal(t, 1, items[6].Depth)

	assert.True(t, items[7].IsDir)
	assert.Equal(t, 0, items[7].Depth)

	assert.Equal(t, "a.mp4", items[8].Name)
	assert.Equal(t, 0, items[8].Depth)
	assert.True(t, items[8].Matched)
	assert.Equal(t, "IPX-001", items[8].ID)

	assert.Equal(t, "b.mp4", items[9].Name)
	assert.Equal(t, 0, items[9].Depth)
	assert.False(t, items[9].Matched)
}
