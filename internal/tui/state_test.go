package tui

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestViewAndSettingsManagers(t *testing.T) {
	for _, tc := range []struct{ init, target, want viewMode }{
		{viewBrowser, viewDashboard, viewDashboard}, {viewDashboard, viewLogs, viewLogs},
		{viewLogs, viewSettings, viewSettings}, {viewSettings, viewHelp, viewHelp},
		{viewHelp, viewBrowser, viewBrowser}, {viewBrowser, viewBrowser, viewBrowser},
		{viewDashboard, viewDashboard, viewDashboard}, {viewBrowser, viewMode(-1), viewBrowser},
		{viewDashboard, viewMode(10), viewDashboard},
	} {
		vm := newViewManager()
		if tc.init != viewBrowser {
			vm.switchTo(tc.init)
		}
		vm.switchTo(tc.target)
		assert.Equal(t, tc.want, vm.currentView())
	}
	for _, start := range []viewMode{viewBrowser, viewDashboard, viewLogs} {
		vm := newViewManager()
		if start != viewBrowser {
			vm.switchTo(start)
		}
		vm.toggleHelp()
		assert.Equal(t, viewHelp, vm.currentView())
		vm.toggleHelp()
		assert.Equal(t, start, vm.currentView())
	}

	var applyCount int
	sm := newSettingsManager(settingsManagerDeps{
		apply: func(settingsSnapshot) { applyCount++ },
		log:   func(string, string) {},
	}, false, false)
	sm.moveCursor(1)
	sm.moveCursor(1)
	assert.Equal(t, 2, sm.cursorPos())
	sm.moveCursor(-1)
	sm.moveCursor(-5)
	assert.Equal(t, 0, sm.cursorPos())
	for range 15 {
		sm.moveCursor(1)
	}
	assert.Equal(t, 10, sm.cursorPos())

	sm.moveCursor(-10)
	assert.Contains(t, sm.toggle(), "Dry run mode enabled")
	assert.True(t, sm.get().DryRun)
	assert.Contains(t, sm.toggle(), "Dry run mode disabled")
	assert.False(t, sm.get().DryRun)
	assert.Equal(t, 2, applyCount)

	sm.moveCursor(9)
	assert.Contains(t, sm.toggle(), "Update mode enabled")
	assert.True(t, sm.get().UpdateMode && !sm.get().OrganizeEnabled)
	assert.Contains(t, sm.toggle(), "Update mode disabled")
	assert.True(t, !sm.get().UpdateMode && sm.get().OrganizeEnabled)
	sm.setUpdateMode(true)
	assert.True(t, sm.get().UpdateMode && !sm.get().OrganizeEnabled)
	sm.setUpdateMode(false)
	assert.True(t, !sm.get().UpdateMode && sm.get().OrganizeEnabled)

	assert.Equal(t, "auto", sm.languageValue())
	sm.setLanguage("en")
	assert.Equal(t, "en", sm.languageValue())
	sm.setLanguage("  Auto  ")
	assert.Equal(t, "auto", sm.languageValue())
	sm.setLanguage("en")
	next, changed, desc := sm.cycleLanguage(1)
	assert.True(t, changed && next == "ja")
	assert.Contains(t, desc, "ja")
	sm.setLanguage("zh-Hant")
	wrapped, _, _ := sm.cycleLanguage(1)
	assert.Equal(t, "auto", wrapped)
	prev, _, _ := sm.cycleLanguage(-1)
	assert.Equal(t, "zh-Hant", prev)
}

func TestHeaderBrowserAndBuildFileItems(t *testing.T) {
	assert.Contains(t, newHeader().View(), "Javinizer")

	b := newBrowser()
	b.SetItems([]fileItem{{Path: "/a"}, {Path: "/b"}, {Path: "/c"}})
	b.cursor = 2
	b.CursorUp()
	assert.Equal(t, 1, b.cursor)
	b.cursor = 0
	b.CursorUp()
	assert.Equal(t, 0, b.cursor)
	b.CursorDown()
	b.CursorDown()
	b.CursorDown()
	assert.Equal(t, 2, b.cursor)

	b.SetItems([]fileItem{
		{Path: "/dir", Name: "dir", IsDir: true},
		{Path: "/dir/file1.mp4", Name: "file1.mp4"},
		{Path: "/dir/file2.mp4", Name: "file2.mp4"},
	})
	b.ToggleSelection("/dir")
	assert.True(t, b.selected["/dir"] && b.selected["/dir/file1.mp4"] && b.selected["/dir/file2.mp4"])
	b.ToggleSelection("/dir")
	assert.False(t, b.selected["/dir"] || b.selected["/dir/file1.mp4"])
	b.ToggleSelection("/nonexistent")
	assert.False(t, b.selected["/nonexistent"])
	b.SelectAll()
	assert.True(t, b.selected["/dir/file1.mp4"] && b.selected["/dir/file2.mp4"])

	base := t.TempDir()
	sub := filepath.Join(base, "sub")
	nested := filepath.Join(sub, "nested")
	rootB, rootA := filepath.Join(base, "b.mp4"), filepath.Join(base, "a.mp4")
	subZ, subA := filepath.Join(sub, "z.mp4"), filepath.Join(sub, "a.mp4")
	outside := filepath.Join(filepath.Dir(base), "outside.mp4")
	items := buildFileItems(base, map[string][]models.FileMatchInfo{
		base: {{Path: rootB, Name: "b.mp4", Size: 20}, {Path: rootA, Name: "a.mp4", Size: 10}},
		sub:  {{Path: subZ, Name: "z.mp4", Size: 30}, {Path: filepath.ToSlash(subA), Name: "a.mp4", Size: 40}},
	}, []string{base, sub, nested, filepath.Dir(outside)}, map[string]models.FileMatchInfo{rootA: {MovieID: "IPX-001"}, subA: {MovieID: "IPX-002"}})
	require.Len(t, items, 10)
	for i, w := range []struct {
		isDir, matched bool
		name, id       string
		depth          int
	}{
		{true, false, "", "", 0}, {false, true, "a.mp4", "IPX-001", 1}, {false, false, "b.mp4", "", 1},
		{true, false, "", "", 0}, {false, true, "a.mp4", "IPX-002", 1}, {false, false, "z.mp4", "", 1},
		{true, false, "", "", 1}, {true, false, "", "", 0},
		{false, true, "a.mp4", "IPX-001", 0}, {false, false, "b.mp4", "", 0},
	} {
		assert.Equal(t, w.isDir, items[i].IsDir, i)
		assert.Equal(t, w.depth, items[i].Depth, i)
		if !w.isDir {
			assert.Equal(t, w.name, items[i].Name, i)
			assert.Equal(t, w.matched, items[i].Matched, i)
			assert.Equal(t, w.id, items[i].ID, i)
		}
	}
}

func TestHandleSortEventAndStats(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		tasks map[string]*taskState
		event SortEvent
		want  *taskState
	}{
		{
			map[string]*taskState{"IPX-123": {ID: "IPX-123", Message: "Starting", Step: sortStepScrape, Phase: SortEventPhaseScrape}},
			SortEvent{MovieID: "IPX-123", Progress: 0.5, Message: "Halfway", Step: sortStepScrape, Phase: SortEventPhaseScrape, Timestamp: now},
			&taskState{ID: "IPX-123", Progress: 0.5, Message: "Halfway", Step: sortStepScrape},
		},
		{
			map[string]*taskState{},
			SortEvent{MovieID: "IPX-456", Message: "Queued", Step: sortStepQueued, Phase: SortEventPhaseScrape, Timestamp: now},
			&taskState{ID: "IPX-456", Message: "Queued", Step: sortStepQueued},
		},
		{
			map[string]*taskState{"IPX-123": {ID: "IPX-123", Progress: 0.9, Step: sortStepScrape}},
			SortEvent{MovieID: "IPX-123", Progress: 1.0, Step: sortStepComplete, Message: "Complete"},
			&taskState{ID: "IPX-123", Progress: 1.0, Step: sortStepComplete, Message: "Complete"},
		},
		{
			map[string]*taskState{"IPX-123": {ID: "IPX-123", Progress: 0.3, Message: "T1"}, "IPX-456": {ID: "IPX-456", Progress: 0.7, Message: "T2"}},
			SortEvent{MovieID: "IPX-123", Progress: 0.6, Message: "Updated"},
			&taskState{ID: "IPX-123", Progress: 0.6, Message: "Updated"},
		},
		{
			map[string]*taskState{"IPX-123": {ID: "IPX-123", Progress: 0.5, Step: sortStepScrape}},
			SortEvent{MovieID: "IPX-123", Progress: 0.5, Step: sortStepFailed, Message: "Failed"},
			&taskState{ID: "IPX-123", Progress: 0.5, Step: sortStepFailed, Message: "Failed"},
		},
		{map[string]*taskState{"IPX-123": {ID: "IPX-123"}}, SortEvent{Message: "orphan"}, nil},
	} {
		var origCopy *taskState
		if orig, ok := tc.tasks[tc.event.MovieID]; ok {
			cp := *orig
			origCopy = &cp
		}
		got := handleSortEvent(tc.tasks, tc.event)
		if tc.want == nil {
			assert.Len(t, got, len(tc.tasks))
			continue
		}
		task := got[tc.event.MovieID]
		require.NotNil(t, task)
		assert.Equal(t, tc.want.ID, task.ID)
		assert.InDelta(t, tc.want.Progress, task.Progress, 0.001)
		assert.Equal(t, tc.want.Message, task.Message)
		assert.Equal(t, tc.want.Step, task.Step)
		if origCopy != nil {
			assert.Equal(t, origCopy.Progress, tc.tasks[tc.event.MovieID].Progress)
		}
		for id, orig := range tc.tasks {
			if id != tc.event.MovieID {
				assert.Same(t, orig, got[id])
			}
		}
	}

	for _, tc := range []struct {
		tasks map[string]*taskState
		want  jobStats
	}{
		{map[string]*taskState{}, jobStats{}},
		{map[string]*taskState{"1": {Step: "queued"}, "2": {Step: "queued"}}, jobStats{Total: 2, Pending: 2}},
		{map[string]*taskState{"1": {Step: sortStepScrape, Progress: 0.5}, "2": {Step: sortStepApply, Progress: 0.3}}, jobStats{Total: 2, Running: 2}},
		{map[string]*taskState{"1": {Step: sortStepComplete, Progress: 1}, "2": {Step: sortStepComplete, Progress: 1}}, jobStats{Total: 2, success: 2, OverallProgress: 1}},
		{map[string]*taskState{"1": {Step: sortStepFailed, Progress: 0.5}, "2": {Step: sortStepFailed, Progress: 0.3}}, jobStats{Total: 2, Failed: 2, OverallProgress: 1}},
		{map[string]*taskState{"1": {Step: sortStepComplete, Progress: 1}, "2": {Step: sortStepFailed, Progress: 0.5}, "3": {Step: sortStepScrape, Progress: 0.3}, "4": {Step: "queued"}}, jobStats{Total: 4, success: 1, Failed: 1, Running: 1, Pending: 1, OverallProgress: 0.5}},
	} {
		assert.Equal(t, tc.want, calculateStats(tc.tasks))
	}
}

func TestMoveModeConfigAndNavigation(t *testing.T) {
	for _, tc := range []struct{ cfg, set, val, want bool }{
		{true, false, false, true}, {false, false, false, false}, {false, true, true, true}, {true, true, false, false},
	} {
		assert.Equal(t, tc.want, ResolveMoveMode(tc.cfg, tc.set, tc.val))
	}
	for _, tc := range []struct {
		eff     bool
		mode    organizer.LinkMode
		wantErr bool
	}{
		{true, organizer.LinkModeNone, false}, {false, organizer.LinkModeHard, false},
		{false, organizer.LinkModeSoft, false}, {true, organizer.LinkModeHard, true}, {true, organizer.LinkModeSoft, true},
	} {
		if tc.wantErr {
			assert.Error(t, ValidateMoveLinkMode(tc.eff, tc.mode))
		} else {
			assert.NoError(t, ValidateMoveLinkMode(tc.eff, tc.mode))
		}
	}

	m := New(TUIModelConfig{})
	m.settingsMgr.snapshot.MoveFiles = true
	assert.NotPanics(t, func() { m.saveConfig() })
	corruptPath := filepath.Join(t.TempDir(), "corrupt.yaml")
	invalid := []byte("output: [invalid\n  not: valid")
	require.NoError(t, os.WriteFile(corruptPath, invalid, 0o644))
	m.SetConfigPath(corruptPath)
	assert.NotPanics(t, func() { m.saveConfig() })
	got, err := os.ReadFile(corruptPath)
	require.NoError(t, err)
	assert.Equal(t, invalid, got)

	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	cfg := config.DefaultConfig(nil, nil)
	cfg.Output.Operation.MoveFiles = false
	require.NoError(t, config.Save(cfg, cfgPath))
	newToggleModel := func() *Model {
		tm := New(TUIModelConfig{})
		tm.SetConfigPath(cfgPath)
		tm.viewMgr.switchTo(viewSettings)
		tm.settingsMgr.cursor = 3
		return tm
	}

	tm := newToggleModel()
	u, _ := tm.Update(keyRune(' '))
	tm = u.(*Model)
	assert.True(t, tm.settingsMgr.snapshot.MoveFiles)
	reloaded, err := config.Load(cfgPath)
	require.NoError(t, err)
	assert.True(t, reloaded.Output.Operation.MoveFiles)
	u, _ = tm.Update(keyRune(' '))
	assert.False(t, u.(*Model).settingsMgr.snapshot.MoveFiles)
	reloaded, err = config.Load(cfgPath)
	require.NoError(t, err)
	assert.False(t, reloaded.Output.Operation.MoveFiles)

	tm2 := newToggleModel()
	tm2.SetLinkMode(organizer.LinkModeHard)
	svc := &processingCoordinator{}
	svc.opts.Store(ProcessorOptions{})
	tm2.SetSortService(svc)
	u, _ = tm2.Update(keyRune(' '))
	tm2 = u.(*Model)
	assert.False(t, tm2.settingsMgr.snapshot.MoveFiles || svc.LoadOptions().MoveFiles)
	require.NotEmpty(t, tm2.logState.logs)
	assert.Equal(t, "warn", tm2.logState.logs[len(tm2.logState.logs)-1].Level)

	nav := New(TUIModelConfig{})
	nav.browserState.files = []fileItem{{Name: "IPX-100.mp4"}, {Name: "IPX-101.mp4"}, {Name: "IPX-102.mp4"}}
	u, _ = nav.Update(keyRune('j'))
	nav = u.(*Model)
	assert.Equal(t, 1, nav.state.Cursor)
	u, _ = nav.Update(keyRune('k'))
	nav = u.(*Model)
	assert.Equal(t, 0, nav.state.Cursor)
	for _, want := range []viewMode{viewDashboard, viewLogs, viewSettings, viewBrowser} {
		u, _ = nav.Update(tea.KeyMsg{Type: tea.KeyTab})
		nav = u.(*Model)
		assert.Equal(t, want, nav.viewMgr.currentView())
	}
	nav.taskTracker.tasks = map[string]*taskState{"IPX-456": {ID: "IPX-456", Progress: 0.5, Step: sortStepScrape}}
	nav.taskTracker.taskOrder = []string{"IPX-456"}
	u, _ = nav.Update(sortEventMsg{Event: SortEvent{MovieID: "IPX-456", Step: sortStepComplete, Progress: 1.0, Message: "Complete"}})
	task := u.(*Model).taskTracker.tasks["IPX-456"]
	assert.Equal(t, SortEventStep(sortStepComplete), task.Step)
	assert.Equal(t, 1.0, task.Progress)
}
