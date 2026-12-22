package r18devdump

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"fmt"
	"io"
	"strings"
)

//go:generate python3 scripts/generate_content_id_prefixes.py /tmp/r18dev_dump.sql content_id_prefixes.tsv.gz

//go:embed content_id_prefixes.tsv.gz
var contentIDPrefixesGZ []byte

// ContentIDPrefixLookup maps series names (lowercase) to their known DMM content_id prefixes.
// Built from r18.dev database dump. Regenerate with: go generate ./internal/r18devdump/...
var ContentIDPrefixLookup = mustLoadContentIDPrefixLookup(contentIDPrefixesGZ)

func mustLoadContentIDPrefixLookup(compressed []byte) map[string][]string {
	lookup, err := loadContentIDPrefixLookup(compressed)
	if err != nil {
		panic(fmt.Sprintf("r18devdump: failed to load embedded content ID prefixes: %v", err))
	}
	return lookup
}

func loadContentIDPrefixLookup(compressed []byte) (map[string][]string, error) {
	gr, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return nil, err
	}
	defer func() { _ = gr.Close() }()

	raw, err := io.ReadAll(gr)
	if err != nil {
		return nil, err
	}

	lines := strings.Split(string(raw), "\n")
	lookup := make(map[string][]string, len(lines))
	for _, line := range lines {
		if line == "" {
			continue
		}
		series, prefixes, ok := strings.Cut(line, "\t")
		if !ok {
			return nil, fmt.Errorf("malformed content ID prefix entry: %q", line)
		}
		lookup[series] = strings.Split(prefixes, ",")
	}
	return lookup, nil
}
