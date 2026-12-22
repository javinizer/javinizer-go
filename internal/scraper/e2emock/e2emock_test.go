package e2emock

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestScraper(t *testing.T) {
	s, ctx := &Scraper{}, context.Background()
	assert.Equal(t, Name, s.Name())
	assert.True(t, s.IsEnabled() && s.Config() != nil && s.Config().Enabled)
	assert.NoError(t, s.Close())
	gotURL, err := s.GetURL(ctx, "GOOD-001")
	require.NoError(t, err)
	assert.Contains(t, gotURL, "GOOD-001")
	res, err := s.Search(ctx, "NIL-001")
	require.NoError(t, err)
	assert.Nil(t, res)
	for _, tc := range []struct{ id, errSub, wantID, wantTitle, wantActrJP string }{
		{"GOOD-001", "", "GOOD-001", "E2E Movie GOOD-001", ""},
		{"good-002", "", "good-002", "E2E Movie good-002", ""},
		{"MULTI-001", "", "MULTI-001", "E2E Movie MULTI-001", ""},
		{"PATH-001", "", "PATH-001", strings.Repeat("Long ", 40) + "PATH-001", ""},
		{"FAIL-002", "e2emock:", "", "", ""},
		{"FAIL-003", "FAIL-003", "", "", ""},
		{"ALIAS-001", "", "ALIAS-001", "E2E Alias Movie ALIAS-001", "朝日芹奈"},
		{"alias-009", "", "alias-009", "E2E Alias Movie alias-009", "朝日芹奈"},
		{"UNKNOWN-001", "unrecognized ID", "", "", ""},
		{"  GOOD-001  ", "", "GOOD-001", "E2E Movie GOOD-001", ""},
	} {
		got, err := s.Search(ctx, tc.id)
		if tc.errSub != "" {
			require.ErrorContains(t, err, tc.errSub, tc.id)
			assert.Nil(t, got)
			continue
		}
		require.NoError(t, err, tc.id)
		require.NotNil(t, got)
		assert.Equal(t, []string{tc.wantID, tc.wantTitle, Name}, []string{got.ID, got.Title, got.Source})
		require.Len(t, got.Actresses, 1)
		assert.Equal(t, tc.wantActrJP, got.Actresses[0].JapaneseName)
	}
}
