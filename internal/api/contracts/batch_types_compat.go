package contracts

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/javinizer/javinizer-go/internal/models"
)

// UnmarshalJSON supports backward compatibility with the legacy "data" JSON field that was renamed to "movie".
func (r *BatchFileResult) UnmarshalJSON(data []byte) error {
	type Alias BatchFileResult
	aux := &struct {
		Movie json.RawMessage `json:"movie"`
		Data  json.RawMessage `json:"data"`
		*Alias
	}{
		Alias: (*Alias)(r),
	}
	if err := json.Unmarshal(data, aux); err != nil {
		return err
	}
	if rawJSONPresent(aux.Movie) {
		var m models.Movie
		if err := json.Unmarshal(aux.Movie, &m); err != nil {
			return fmt.Errorf("movie field: %w", err)
		}
		r.Movie = MovieViewFromModel(&m)
		return nil
	}
	if rawJSONPresent(aux.Data) {
		var m models.Movie
		if err := json.Unmarshal(aux.Data, &m); err != nil {
			return fmt.Errorf("legacy data field: %w", err)
		}
		r.Movie = MovieViewFromModel(&m)
	}
	return nil
}

func rawJSONPresent(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}
