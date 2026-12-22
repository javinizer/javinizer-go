package config

import (
	"encoding/json"
	"strings"
)

// MarshalJSON flattens the three NFO sub-structs into one JSON object.
func (n NFOConfig) MarshalJSON() ([]byte, error) {
	type flat struct {
		NFOFeatureConfig
		NFOFormatConfig
		NFOExtraConfig
	}
	return json.Marshal(flat{
		NFOFeatureConfig: n.Feature,
		NFOFormatConfig:  n.Format,
		NFOExtraConfig:   n.Extra,
	})
}

// UnmarshalJSON accepts the flat JSON shape emitted by MarshalJSON (and used by the WebUI).
func (n *NFOConfig) UnmarshalJSON(data []byte) error {
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(data, &probe); err != nil {
		return err
	}

	if _, nested := probe["Feature"]; nested {
		type nestedForm struct {
			Feature NFOFeatureConfig `json:"Feature"`
			Format  NFOFormatConfig  `json:"Format"`
			Extra   NFOExtraConfig   `json:"Extra"`
		}
		var v nestedForm
		if err := json.Unmarshal(data, &v); err != nil {
			return err
		}
		*n = NFOConfig(v)
		n.applyDocumentedTrueDefaults(probe)
		return nil
	}

	if err := json.Unmarshal(data, &n.Feature); err != nil {
		return err
	}
	if err := json.Unmarshal(data, &n.Format); err != nil {
		return err
	}
	if err := json.Unmarshal(data, &n.Extra); err != nil {
		return err
	}
	n.applyDocumentedTrueDefaults(probe)
	return nil
}

var documentedTrueFeatureDefaults = []struct {
	key    string
	target func(*NFOFeatureConfig) *bool
}{
	{key: "include_fanart", target: func(f *NFOFeatureConfig) *bool { return &f.IncludeFanart }},
	{key: "include_trailer", target: func(f *NFOFeatureConfig) *bool { return &f.IncludeTrailer }},
	{key: "include_actress_images", target: func(f *NFOFeatureConfig) *bool { return &f.IncludeActressImages }},
}

func (n *NFOConfig) applyDocumentedTrueDefaults(probe map[string]json.RawMessage) {
	for _, entry := range documentedTrueFeatureDefaults {
		if jsonPayloadHasKey(probe, entry.key) {
			continue
		}
		*entry.target(&n.Feature) = true
	}
}

func jsonPayloadHasKey(probe map[string]json.RawMessage, key string) bool {
	if raw, ok := probe[key]; ok && !isJSONNull(raw) {
		return true
	}
	for _, raw := range probe {
		var nested map[string]json.RawMessage
		if err := json.Unmarshal(raw, &nested); err != nil {
			continue
		}
		if nestedRaw, ok := nested[key]; ok && !isJSONNull(nestedRaw) {
			return true
		}
	}
	return false
}

func isJSONNull(raw json.RawMessage) bool {
	return strings.TrimSpace(string(raw)) == "null"
}
