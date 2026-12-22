package e2emock

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestScraper(t *testing.T) {
	s := &Scraper{}
	ctx := context.Background()
	assert.Equal(t, Name, s.Name())
	assert.True(t, s.IsEnabled())
	assert.NoError(t, s.Close())
	require.NotNil(t, s.Config())
	assert.True(t, s.Config().Enabled)

	gotURL, err := s.GetURL(ctx, "GOOD-001")
	require.NoError(t, err)
	assert.Contains(t, gotURL, "GOOD-001")

	res, err := s.Search(ctx, "NIL-001")
	require.NoError(t, err)
	assert.Nil(t, res)

	for _, tc := range []struct {
		name, id, errSubstr, wantID, wantTitle, wantActrJP string
	}{
		{"good prefix", "GOOD-001", "", "GOOD-001", "E2E Movie GOOD-001", ""},
		{"good lower", "good-002", "", "good-002", "E2E Movie good-002", ""},
		{"multi prefix", "MULTI-001", "", "MULTI-001", "E2E Movie MULTI-001", ""},
		{"path prefix", "PATH-001", "", "PATH-001", strings.Repeat("Long ", 40) + "PATH-001", ""},
		{"fail prefix", "FAIL-002", "e2emock:", "", "", ""},
		{"fail mentions id", "FAIL-003", "FAIL-003", "", "", ""},
		{"alias prefix", "ALIAS-001", "", "ALIAS-001", "E2E Alias Movie ALIAS-001", "朝日芹奈"},
		{"alias lower", "alias-009", "", "alias-009", "E2E Alias Movie alias-009", "朝日芹奈"},
		{"unrecognized", "UNKNOWN-001", "unrecognized ID", "", "", ""},
		{"trimmed", "  GOOD-001  ", "", "GOOD-001", "E2E Movie GOOD-001", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := s.Search(ctx, tc.id)
			if tc.errSubstr != "" {
				require.ErrorContains(t, err, tc.errSubstr)
				assert.Nil(t, res)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, res)
			assert.Equal(t, tc.wantID, res.ID)
			assert.Equal(t, tc.wantTitle, res.Title)
			assert.Equal(t, Name, res.Source)
			require.Len(t, res.Actresses, 1)
			assert.Equal(t, tc.wantActrJP, res.Actresses[0].JapaneseName)
		})
	}
}
