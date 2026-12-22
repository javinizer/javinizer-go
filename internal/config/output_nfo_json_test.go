package config

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOutputConfigUnmarshalJSON_NestedLegacy verifies the legacy nested shape
// ({"Template": {...}, ...}) produced before this fix is still accepted.
func TestOutputConfigUnmarshalJSON_NestedLegacy(t *testing.T) {
	raw := `{"Template":{"folder_format":"X","actress_delimiter":"; "},"Operation":{"rename_file":false},"MediaFormat":{"poster_format":"p.jpg"},"Download":{"download_cover":false,"download_poster":true,"download_extrafanart":true,"download_trailer":true,"download_actress":true,"download_timeout":30}}`
	var o OutputConfig
	require.NoError(t, json.Unmarshal([]byte(raw), &o))

	assert.Equal(t, "X", o.Template.FolderFormat)
	assert.Equal(t, "; ", o.Template.ActressDelimiter)
	assert.False(t, o.Operation.RenameFile)
	assert.Equal(t, "p.jpg", o.MediaFormat.PosterFormat)
	assert.False(t, o.Download.DownloadCover)
	assert.True(t, o.Download.DownloadPoster)
	assert.Equal(t, 30, o.Download.DownloadTimeout)
}

// TestOutputConfigUnmarshalJSON_LegacyDelimiterAlias verifies the bare legacy
// "delimiter" key is honored as an alias for actress_delimiter on JSON input,
// mirroring the YAML LegacyDelimiter behavior. Canonical wins on conflict.
func TestOutputConfigUnmarshalJSON_LegacyDelimiterAlias(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"legacy-only maps to canonical", `{"delimiter": "; "}`, "; "},
		{"canonical wins over legacy", `{"delimiter": "; ", "actress_delimiter": ", "}`, ", "},
		{"canonical-only", `{"actress_delimiter": " / "}`, " / "},
		{"neither leaves zero value", `{}`, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var o OutputConfig
			require.NoError(t, json.Unmarshal([]byte(c.raw), &o))
			assert.Equal(t, c.want, o.Template.ActressDelimiter)
		})
	}
}

// TestOutputConfigUnmarshalJSON_InvalidJSON verifies invalid input surfaces an
// error from UnmarshalJSON. Two cases: (1) syntactically invalid JSON is
// rejected by json.Unmarshal's own checkValid before UnmarshalJSON runs;
// (2) valid JSON of the wrong type (array) reaches UnmarshalJSON and fails
// the probe unmarshal into map[string]json.RawMessage, exercising the
// top-level error-return branch.
func TestOutputConfigUnmarshalJSON_InvalidJSON(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"malformed json", "{not json"},
		{"valid json wrong type (array)", "[]"},
		{"valid json wrong type (number)", "42"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var o OutputConfig
			assert.Error(t, json.Unmarshal([]byte(c.raw), &o))
		})
	}
}

// TestOutputConfigUnmarshalJSON_NestedPathError verifies a malformed nested
// payload (Template present but not an object) errors via the nested branch.
func TestOutputConfigUnmarshalJSON_NestedPathError(t *testing.T) {
	var o OutputConfig
	err := json.Unmarshal([]byte(`{"Template":"not-an-object"}`), &o)
	assert.Error(t, err)
}

// TestOutputConfigUnmarshalJSON_FlatSubStructErrors verifies type-mismatched
// values in each flat sub-struct field surface an error from every per-group
// unmarshal branch (Template/Operation/MediaFormat/Download).
func TestOutputConfigUnmarshalJSON_FlatSubStructErrors(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"template field wrong type", `{"max_title_length":"not-int"}`},
		{"operation field wrong type", `{"rename_file":"not-bool"}`},
		{"mediaformat field wrong type", `{"screenshot_padding":"not-int"}`},
		{"download field wrong type", `{"download_timeout":"not-int"}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var o OutputConfig
			err := json.Unmarshal([]byte(c.raw), &o)
			assert.Error(t, err)
		})
	}
}

// TestNFOConfigJSON_RoundTrip verifies marshal→unmarshal preserves all fields.
func TestNFOConfigJSON_RoundTrip(t *testing.T) {
	original := NFOConfig{
		Feature: NFOFeatureConfig{Enabled: true, PerFile: true, IncludeFanart: false, IncludeTrailer: true, IncludeStreamDetails: true, IncludeOriginalPath: true, ActressAsTag: false, AddGenericRole: true, AltNameRole: false, UseCreditedName: true},
		Format:  NFOFormatConfig{DisplayTitle: "<TITLE>", FilenameTemplate: "<ID>.nfo", FirstNameOrder: false, ActressLanguageJA: true, RatingSource: "dmm", Tagline: "", UnknownActressMode: "fallback", UnknownActressText: "Unknown Actress"},
		Extra:   NFOExtraConfig{Tag: []string{"tag1", "tag2"}, Credits: []string{"dir", "studio"}},
	}
	b, err := json.Marshal(&original)
	require.NoError(t, err)
	var restored NFOConfig
	require.NoError(t, json.Unmarshal(b, &restored))

	assert.Equal(t, original.Feature, restored.Feature)
	assert.Equal(t, original.Format, restored.Format)
	assert.Equal(t, original.Extra, restored.Extra)
}

// TestNFOConfigUnmarshalJSON_InvalidJSON verifies invalid input surfaces an
// error from UnmarshalJSON. The valid-JSON-wrong-type (array) case reaches
// UnmarshalJSON and fails the probe unmarshal into map[string]json.RawMessage,
// exercising the top-level error-return branch.
func TestNFOConfigUnmarshalJSON_InvalidJSON(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"malformed json", "}bad json{"},
		{"valid json wrong type (array)", "[]"},
		{"valid json wrong type (number)", "42"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var n NFOConfig
			assert.Error(t, json.Unmarshal([]byte(c.raw), &n))
		})
	}
}

// TestNFOConfigUnmarshalJSON_NestedPathError verifies a malformed nested
// payload (Feature present but not an object) errors via the nested branch.
func TestNFOConfigUnmarshalJSON_NestedPathError(t *testing.T) {
	var n NFOConfig
	err := json.Unmarshal([]byte(`{"Feature":"not-an-object"}`), &n)
	assert.Error(t, err)
}

// TestNFOConfigUnmarshalJSON_FlatSubStructErrors verifies type-mismatched
// values in each flat sub-struct field surface an error from every per-group
// unmarshal branch (Feature/Format/Extra).
func TestNFOConfigUnmarshalJSON_FlatSubStructErrors(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"feature field wrong type", `{"enabled":"not-bool"}`},
		{"format field wrong type", `{"first_name_order":"not-bool"}`},
		{"extra field wrong type", `{"tag":"not-an-array"}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var n NFOConfig
			err := json.Unmarshal([]byte(c.raw), &n)
			assert.Error(t, err)
		})
	}
}
