package operationmode

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseAndProperties(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want OperationMode
	}{
		{"organize", OperationModeOrganize}, {"in-place", OperationModeInPlace},
		{"in-place-norenamefolder", OperationModeInPlaceNoRenameFolder}, {"metadata-artwork", OperationModeMetadataArtwork},
		{"preview", OperationModePreview}, {"", OperationModeOrganize}, {"ORGANIZE", OperationModeOrganize},
		{"  organize  ", OperationModeOrganize}, {"IN-PLACE", OperationModeInPlace}, {"  preview  ", OperationModePreview},
	} {
		got, err := ParseOperationMode(tc.in)
		require.NoError(t, err)
		assert.Equal(t, tc.want, got)
	}
	_, err := ParseOperationMode("invalid")
	assert.ErrorContains(t, err, "invalid operation mode")

	for _, tc := range []struct {
		mode     OperationMode
		str      string
		valid    bool
		organize bool
	}{
		{OperationModeOrganize, "organize", true, true},
		{OperationModeInPlace, "in-place", true, true},
		{OperationModeInPlaceNoRenameFolder, "in-place-norenamefolder", true, true},
		{OperationModeMetadataArtwork, "metadata-artwork", true, false},
		{OperationModePreview, "preview", true, false},
		{OperationMode("unknown"), "unknown", false, false},
		{OperationMode(""), "", false, false},
	} {
		assert.Equal(t, tc.str, tc.mode.String())
		assert.Equal(t, tc.valid, tc.mode.IsValid())
		assert.Equal(t, tc.organize, tc.mode.RequiresOrganize())
	}
}

func TestOperationMode_JSONAndSQL(t *testing.T) {
	data, err := json.Marshal(OperationModeInPlace)
	require.NoError(t, err)
	assert.Equal(t, `"in-place"`, string(data))

	var m OperationMode
	require.NoError(t, json.Unmarshal([]byte(`"metadata-artwork"`), &m))
	assert.Equal(t, OperationModeMetadataArtwork, m)
	assert.Error(t, json.Unmarshal([]byte(`123`), &m))

	require.NoError(t, m.Scan(nil))
	assert.Equal(t, OperationMode(""), m)
	require.NoError(t, m.Scan([]byte("preview")))
	assert.Equal(t, OperationModePreview, m)

	val, err := OperationModeOrganize.Value()
	require.NoError(t, err)
	assert.Equal(t, "organize", val)
}
