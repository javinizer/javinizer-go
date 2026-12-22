package tui

import (
	"context"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubActressRepoForDedup struct {
	database.ActressRepositoryInterface
}

func TestDedupPanelUpdateAndToggleBounds(t *testing.T) {
	hv := newHelpView()
	got, cmd := hv.Update(nil)
	assert.Equal(t, hv, got)
	assert.Nil(t, cmd)

	lv := newLogViewer()
	got, cmd = lv.Update(nil)
	assert.Equal(t, lv, got)
	assert.Nil(t, cmd)

	tl := newTaskList()
	got, cmd = tl.Update(nil)
	assert.Equal(t, tl, got)
	assert.Nil(t, cmd)

	sv := newSettingsView()
	got, cmd = sv.Update(nil)
	assert.Equal(t, sv, got)
	assert.Nil(t, cmd)
	assert.False(t, sv.toggleEnabled(-1))
	assert.False(t, sv.toggleEnabled(999))
}

func TestDedupActressMergeResolveInputsErrors(t *testing.T) {
	amNoRepo := newActressMergeModal(actressMergeDeps{
		AddLog:      func(string, string) {},
		ActressRepo: func() database.ActressRepositoryInterface { return nil },
		Width:       func() int { return 80 },
		Height:      func() int { return 24 },
	})
	previewMsg := amNoRepo.loadPreviewCmd()().(actressPreviewResultMsg)
	require.Error(t, previewMsg.err)
	applyMsg := amNoRepo.applyCmd()().(actressMergeResultMsg)
	require.Error(t, applyMsg.err)

	am := newActressMergeModal(actressMergeDeps{
		AddLog:      func(string, string) {},
		ActressRepo: func() database.ActressRepositoryInterface { return &stubActressRepoForDedup{} },
		Width:       func() int { return 80 },
		Height:      func() int { return 24 },
	})
	am.targetInput.SetValue("bad")
	am.sourceInput.SetValue("2")
	_, _, _, err := am.resolveMergeInputs("bad", "2")
	require.Error(t, err)
	_, _, _, err = am.resolveMergeInputs("1", "bad")
	require.Error(t, err)
}

func TestDedupBrowserKeysAndHelpFooter(t *testing.T) {
	m := New(TUIModelConfig{MaxWorkers: 2})
	m.SetSize(120, 40)
	m.SetSourcePath(t.TempDir())
	m.SetFiles([]fileItem{
		{Path: "/a/1.mp4", Name: "1.mp4"},
		{Path: "/a/2.mp4", Name: "2.mp4"},
	})

	_, _ = m.handleBrowserKeys(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'o'}})
	assert.True(t, m.folderPicker.showing)
	m.folderPicker.close()

	_, _ = m.handleBrowserKeys(tea.KeyMsg{Type: tea.KeySpace})
	assert.Equal(t, 1, m.browserState.selectedCount())

	_, _ = m.handleBrowserKeys(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
	assert.Equal(t, 2, m.browserState.selectedCount())

	_, _ = m.handleBrowserKeys(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'A'}})
	assert.Equal(t, 0, m.browserState.selectedCount())

	m.taskTracker.isProcessing.Store(true)
	_, _ = m.handleBrowserKeys(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'p'}})
	assert.True(t, m.state.IsPaused)
	_, _ = m.handleBrowserKeys(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'p'}})
	assert.False(t, m.state.IsPaused)

	_, cmd := m.handleBrowserKeys(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
	require.NotNil(t, cmd)
	msg := cmd()
	_, isRescan := msg.(rescanMsg)
	assert.True(t, isRescan)

	m.viewMgr.switchTo(viewHelp)
	footer := m.renderFooter()
	assert.NotEmpty(t, footer)
}

type closedSubStub struct{ ch chan SortEvent }

func (s closedSubStub) Events() <-chan SortEvent { return s.ch }
func (s closedSubStub) Done() <-chan struct{}    { return nil }
func (s closedSubStub) Close()                   {}

func TestDedupPatchCoveragePaths(t *testing.T) {
	m := New(TUIModelConfig{MaxWorkers: 1})
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'2'}})
	assert.Nil(t, cmd)
	assert.Equal(t, viewDashboard, m.viewMgr.currentView())
	m.viewMgr.switchTo(viewHelp)
	_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}})
	assert.Nil(t, cmd)
	_, cmd = m.Update(quitMsg{})
	assert.NotNil(t, cmd)
	assert.True(t, m.quitting)

	ch := make(chan SortEvent)
	close(ch)
	assert.Nil(t, waitForSortEvent(closedSubStub{ch: ch})())

	r := NewSimpleRunner(context.Background())
	require.NoError(t, r.Go(func() error { panic("boom") }))
	require.Error(t, r.Wait())
}
