package tui

import (
	"context"
	"errors"
	"strconv"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func keyRune(r rune) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}} }

func newActressMergeSetup(t *testing.T, target, source *models.Actress) (*Model, *database.ActressRepository) {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	repo := database.NewActressRepository(db)
	require.NoError(t, repo.Create(t.Context(), target))
	require.NoError(t, repo.Create(t.Context(), source))
	model := New(TUIModelConfig{})
	model.SetActressRepo(repo)
	model.actressMerge.open()
	model.actressMerge.targetInput.SetValue(strconv.FormatUint(uint64(target.ID), 10))
	model.actressMerge.sourceInput.SetValue(strconv.FormatUint(uint64(source.ID), 10))
	return model, repo
}

func TestTUI_ActressMergeConflictSelectionAndApply(t *testing.T) {
	updated, _ := New(TUIModelConfig{}).Update(keyRune('M'))
	assert.False(t, updated.(*Model).actressMerge.showing)

	target := &models.Actress{DMMID: 74001, FirstName: "Target", LastName: "Actress", JapaneseName: "ターゲット"}
	source := &models.Actress{DMMID: 74002, FirstName: "Source", LastName: "Actress", JapaneseName: "ソース"}
	model, repo := newActressMergeSetup(t, target, source)

	updated, _ = model.Update(model.actressMerge.loadPreviewCmd()())
	model = updated.(*Model)
	require.Empty(t, model.actressMerge.err)
	require.Equal(t, actressMergeStepConflict, model.actressMerge.step)

	idx := -1
	for i, c := range model.actressMerge.preview.Conflicts {
		if c.Field == "first_name" {
			idx = i
			break
		}
	}
	require.NotEqual(t, -1, idx)
	model.actressMerge.conflictCursor = idx
	updated, _ = model.Update(keyRune('s'))
	model = updated.(*Model)
	assert.Equal(t, "source", model.actressMerge.resolutions["first_name"])

	updated, cmd := model.Update(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(*Model)
	if cmd != nil {
		updated, _ = model.Update(cmd())
		model = updated.(*Model)
	}
	assert.Equal(t, actressMergeStepResult, model.actressMerge.step)
	require.NotNil(t, model.actressMerge.result)
	merged, err := repo.FindByID(t.Context(), target.ID)
	require.NoError(t, err)
	assert.Equal(t, "Source", merged.FirstName)
	_, err = repo.FindByID(t.Context(), source.ID)
	require.Error(t, err)
}

func TestActressMergeHelpers(t *testing.T) {
	for _, tc := range []struct {
		in      string
		want    uint
		wantErr bool
	}{
		{"123", 123, false}, {"  456  ", 456, false}, {"999999", 999999, false},
		{"0", 0, true}, {"-1", 0, true}, {"", 0, true}, {"   ", 0, true}, {"abc", 0, true},
	} {
		id, err := parseActressMergeID(tc.in)
		if tc.wantErr {
			assert.Error(t, err)
			assert.Zero(t, id)
		} else {
			assert.NoError(t, err)
			assert.Equal(t, tc.want, id)
		}
	}
	for _, tc := range []struct {
		in   any
		want string
	}{
		{nil, "(empty)"}, {"", "(empty)"}, {"   ", "(empty)"},
		{"Test Value", "Test Value"}, {123, "123"}, {3.14, "3.14"}, {true, "true"}, {"日本語名", "日本語名"},
	} {
		assert.Equal(t, tc.want, formatConflictValue(tc.in))
	}
	for _, tc := range []struct {
		err  error
		want string
	}{
		{nil, ""},
		{database.ErrActressMergeSameID, "target and source must be different actress IDs"},
		{database.ErrActressMergeInvalidID, "target and source must be positive actress IDs"},
		{errors.New("db fail"), "db fail"},
		{errors.Join(database.ErrActressMergeSameID, errors.New("extra")), "target and source must be different actress IDs"},
	} {
		assert.Equal(t, tc.want, normalizeActressMergeError(tc.err))
	}
}

func TestTUIMergePoliciesPreviewAndApply(t *testing.T) {
	model, _ := newActressMergeSetup(t, &models.Actress{FirstName: "桜"}, &models.Actress{FirstName: "Source", LastName: "Example", DMMID: 881})
	am := &model.actressMerge
	_, cmd := am.Update(keyRune('p'))
	require.Nil(t, cmd)
	require.Equal(t, database.MergePolicyPreserveTarget, am.policy)
	am.Update(am.loadPreviewCmd()())
	require.Empty(t, am.err)
	require.Len(t, am.previewFields(), 5)
	require.Empty(t, am.preview.ProposedMerged.LastName)
	require.Zero(t, am.preview.ProposedMerged.DMMID)
	am.conflictCursor = 2
	require.Equal(t, "last_name", am.currentConflict().Field)
	require.Contains(t, am.View(), "(empty)")
	am.Update(keyRune('s'))
	require.Equal(t, "source", am.resolutions["last_name"])
	am.Update(keyRune('d'))
	require.Empty(t, am.resolutions)
	_, cmd = am.Update(keyRune('p'))
	require.NotNil(t, cmd)
	require.True(t, am.busy)
	_, ignored := am.Update(tea.KeyMsg{Type: tea.KeyEnter})
	require.Nil(t, ignored)
	am.Update(cmd())
	require.False(t, am.busy)
	require.Equal(t, database.MergePolicyFillEmpty, am.policy)
	require.Equal(t, "Example", am.preview.ProposedMerged.LastName)
	_, cmd = am.Update(keyRune('p'))
	stale := cmd()
	am.close()
	am.open()
	am.Update(stale)
	require.Nil(t, am.preview)
	require.Equal(t, actressMergeStepInput, am.step)

	m2, _ := newActressMergeSetup(t, &models.Actress{FirstName: "桜"}, &models.Actress{FirstName: "Source", LastName: "Example", DMMID: 882})
	am2 := &m2.actressMerge
	am2.policy = database.MergePolicyPreserveTarget
	am2.Update(am2.loadPreviewCmd()())
	am2.Update(am2.applyCmd()())
	require.NotNil(t, am2.result)
	require.Empty(t, am2.result.MergedActress.LastName)
	require.Zero(t, am2.result.MergedActress.DMMID)
	am2.Update(keyRune('r'))
	require.Nil(t, am2.preview)

	m3, _ := newActressMergeSetup(t, &models.Actress{FirstName: "桜"}, &models.Actress{FirstName: "Source", LastName: "Example", DMMID: 883})
	am3 := &m3.actressMerge
	am3.Update(am3.loadPreviewCmd()())
	am3.conflictCursor = 2
	am3.Update(tea.KeyMsg{Type: tea.KeySpace})
	require.Equal(t, "target", am3.resolutions["last_name"])
	am3.resolutions["last_name"] = "source"
	_, cmd = am3.Update(keyRune('p'))
	am3.Update(cmd())
	require.Equal(t, database.MergePolicyPreserveTarget, am3.policy)
	require.Equal(t, "source", am3.resolutions["last_name"])
	require.Equal(t, "Example", am3.preview.ProposedMerged.LastName)
	require.Zero(t, am3.preview.ProposedMerged.DMMID)

	am4 := &New(TUIModelConfig{}).actressMerge
	require.Nil(t, am4.previewFields())
	am4.preview = &database.ActressMergePreview{Conflicts: []database.ActressMergeConflict{{Field: "last_name", DefaultResolution: "target", TargetValue: "", SourceValue: " Source "}}}
	am4.conflictCursor = 9
	require.NotNil(t, am4.currentConflict())
	require.Zero(t, am4.conflictCursor)
	am4.step = actressMergeStepConflict
	am4.resolutions = map[string]string{"last_name": "source"}
	require.Contains(t, am4.View(), "Source")
	am4.Update(tea.KeyMsg{Type: tea.KeyDown})
	am4.Update(keyRune('r'))
	require.Nil(t, am4.preview)
	am4.step = actressMergeStepConflict
	am4.preview = &database.ActressMergePreview{Fields: []database.ActressMergeField{{Field: "dmm_id", TargetValue: uint(0), SourceValue: uint(123), DefaultResolution: "source", ResultValue: uint(123)}}}
	_, cmd = am4.Update(keyRune('p'))
	require.NotNil(t, cmd)
	am4.Update(actressPreviewResultMsg{err: errors.New("temporary preview failure"), token: am4.mergeReqToken})
	_, apply := am4.Update(tea.KeyMsg{Type: tea.KeyEnter})
	require.Nil(t, apply)
}
