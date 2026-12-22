package config

import (
	"encoding/json"
)

// MarshalJSON flattens the four output sub-structs into one JSON object.
func (o OutputConfig) MarshalJSON() ([]byte, error) {
	type flat struct {
		OutputTemplateConfig
		OutputOperationConfig
		OutputMediaFormatConfig
		OutputDownloadConfig
	}
	return json.Marshal(flat{
		OutputTemplateConfig:    o.Template,
		OutputOperationConfig:   o.Operation,
		OutputMediaFormatConfig: o.MediaFormat,
		OutputDownloadConfig:    o.Download,
	})
}

func unmarshalJSONTargets(data []byte, targets ...any) error {
	for _, target := range targets {
		if err := json.Unmarshal(data, target); err != nil {
			return err
		}
	}
	return nil
}

// UnmarshalJSON accepts the flat JSON shape emitted by MarshalJSON (and used by the WebUI).
func (o *OutputConfig) UnmarshalJSON(data []byte) error {
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(data, &probe); err != nil {
		return err
	}

	if _, nested := probe["Template"]; nested {
		type nestedForm struct {
			Template    OutputTemplateConfig    `json:"Template"`
			Operation   OutputOperationConfig   `json:"Operation"`
			MediaFormat OutputMediaFormatConfig `json:"MediaFormat"`
			Download    OutputDownloadConfig    `json:"Download"`
		}
		var n nestedForm
		if err := json.Unmarshal(data, &n); err != nil {
			return err
		}
		*o = OutputConfig(n)
		return nil
	}

	if _, hasCanonical := probe["actress_delimiter"]; !hasCanonical {
		if raw, hasLegacy := probe["delimiter"]; hasLegacy {
			probe["actress_delimiter"] = raw
			delete(probe, "delimiter")
			data, _ = json.Marshal(probe)
		}
	}

	return unmarshalJSONTargets(data, &o.Template, &o.Operation, &o.MediaFormat, &o.Download)
}
