package r18devdump

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

func (s *Store) hasContentFoldIndex(ctx context.Context) (bool, error) {
	s.contentIndexMu.Lock()
	known, indexed := s.contentIndexKnown, s.contentFoldIndexed
	s.contentIndexMu.Unlock()
	if known {
		return indexed, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT 1
 FROM pragma_index_list('videos') AS il
 JOIN pragma_index_xinfo(il.name) AS ix
 WHERE il.partial = 0 AND ix.seqno = 0 AND ix.key = 1
 AND ix.name = 'content_id' AND ix.coll COLLATE NOCASE = 'NOCASE'
 LIMIT 1`)
	if err != nil {
		return false, fmt.Errorf("dump content_id index probe failed: %w", err)
	}
	defer func() { _ = rows.Close() }()
	found := false
	for rows.Next() {
		found = true
		var one int
		if err := rows.Scan(&one); err != nil {
			return false, fmt.Errorf("dump content_id index probe failed: %w", err)
		}
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("dump content_id index probe failed: %w", err)
	}
	s.contentIndexMu.Lock()
	s.contentIndexKnown, s.contentFoldIndexed = true, found
	s.contentIndexMu.Unlock()
	return found, nil
}

const contentIDAliasSeeksPerID = 8
const extraContentIDAliasSeeks = 64

const contentIDAliasSeekSQL = `SELECT content_id FROM videos
 WHERE content_id COLLATE BINARY >= ? AND content_id COLLATE BINARY <= ?
 ORDER BY content_id COLLATE BINARY LIMIT 1`

func (s *Store) queryContentIDAliases(ctx context.Context, ids []string) ([]dumpDVDRow, error) {
	var rawIDs []string
	extraSeeks := extraContentIDAliasSeeks
	visited := make(map[string]bool)
	seen := make(map[string]bool)
	for _, id := range ids {
		high := foldContentID(id)
		if visited[high] {
			continue
		}
		visited[high] = true
		seeks := 0
		lowBytes := []byte(high)
		for i, c := range lowBytes {
			if c >= 'a' && c <= 'z' {
				lowBytes[i] = c - ('a' - 'A')
			}
		}
		low := string(lowBytes)
		probe := low
		for {
			if seeks >= contentIDAliasSeeksPerID {
				if extraSeeks == 0 {
					return s.queryContentIDsSQL(ctx, ids, true)
				}
				extraSeeks--
			}
			seeks++
			var raw string
			err := s.db.QueryRowContext(ctx, contentIDAliasSeekSQL, probe, high).Scan(&raw)
			if errors.Is(err, sql.ErrNoRows) {
				break
			}
			if err != nil {
				return nil, fmt.Errorf("dump content_id alias seek failed: %w", err)
			}
			if foldContentID(raw) == high && !seen[raw] {
				seen[raw] = true
				rawIDs = append(rawIDs, raw)
			}
			var more bool
			probe, more = nextContentIDAlias(low, high, raw)
			if !more {
				break
			}
		}
	}
	return s.queryContentIDs(ctx, rawIDs, false)
}

func nextContentIDAlias(low, high, after string) (string, bool) {
	next := []byte(low)
	for i := range next {
		if i >= len(after) || after[i] < low[i] {
			return string(next), true
		}
		if after[i] == low[i] {
			continue
		}
		if low[i] != high[i] && after[i] <= high[i] {
			next[i] = high[i]
			if after[i] < high[i] {
				return string(next), true
			}
			continue
		}
		return advanceContentIDAlias(next, low, high, i-1)
	}
	return advanceContentIDAlias(next, low, high, len(next)-1)
}

func advanceContentIDAlias(next []byte, low, high string, from int) (string, bool) {
	for i := from; i >= 0; i-- {
		if next[i] < high[i] {
			next[i] = high[i]
			copy(next[i+1:], low[i+1:])
			return string(next), true
		}
	}
	return "", false
}
