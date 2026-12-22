package database

import (
	"context"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestApiTokenRepository(t *testing.T) {
	ctx := context.TODO()
	db := openTestDB(t)
	repo := NewApiTokenRepository(db)
	tokens, err := repo.ListActive(ctx)
	require.NoError(t, err)
	assert.Empty(t, tokens)
	assert.NoError(t, repo.UpdateLastUsed(ctx, "nonexistent-id"))
	assert.ErrorIs(t, repo.Revoke(ctx, "nonexistent-id"), ErrNotFound)
	_, err = repo.FindByID(ctx, "nonexistent-id")
	assert.Error(t, err)
	_, err = repo.Regenerate(ctx, "nonexistent-id", "newhash", "newpref1")
	assert.Error(t, err)
	tok := &models.ApiToken{ID: "test-id-001", Name: "test-token", TokenHash: "abc123hash456def789ghi012jkl345mno678pqr901stu234vwx567yz890ab", TokenPrefix: "abcd1234"}
	require.NoError(t, repo.Create(ctx, tok))
	assert.Error(t, repo.Create(ctx, &models.ApiToken{ID: "test-id-001", Name: "dup", TokenHash: "diff-hash", TokenPrefix: "zzzz9999"}))
	found, err := repo.FindByID(ctx, tok.ID)
	require.NoError(t, err)
	assert.Equal(t, tok.Name, found.Name)
	assert.Nil(t, found.RevokedAt)
	byHash, err := repo.FindByTokenHash(ctx, tok.TokenHash)
	require.NoError(t, err)
	assert.Equal(t, tok.ID, byHash.ID)
	_, err = repo.FindByTokenHash(ctx, "nonexistent-hash")
	assert.Error(t, err)
	byPrefix, err := repo.FindByPrefix(ctx, tok.TokenPrefix)
	require.NoError(t, err)
	assert.Equal(t, tok.ID, byPrefix.ID)
	_, err = repo.FindByPrefix(ctx, "notexist")
	assert.Error(t, err)
	regen, err := repo.Regenerate(ctx, tok.ID, "newhash-newhash-newhash-newhash-newhash-newhash-newhash-newhash-n", "newp0001")
	require.NoError(t, err)
	assert.Equal(t, "newp0001", regen.TokenPrefix)
	require.NoError(t, repo.Revoke(ctx, tok.ID))
	_, err = repo.Regenerate(ctx, tok.ID, "newhash", "newpref1")
	assert.Error(t, err)
}
