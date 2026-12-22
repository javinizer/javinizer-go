package models

import "encoding/json"

// MarshalLedgerJSON is the single place a GeneratedFilesJSON blob is compacted.
func MarshalLedgerJSON(gf GeneratedFilesJSON) string {
	data, _ := json.Marshal(gf)
	return string(data)
}
