// Package r18devdump provides a local lookup over a cached r18.dev database dump.
package r18devdump

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

func integerText(s string) bool {
	_, err := strconv.ParseInt(s, 10, 64)
	return err == nil
}

// ErrTruncatedDump marks input that ends inside an open COPY block: pg_dump streams that terminate without their . terminator are silently partial data otherwise, and a truncated hand-built dump must never look importable.
var ErrTruncatedDump = errors.New("truncated dump")

const nullSentinel = "\x00__r18devdump_null__\x00"

// DumpRow is one row from any COPY block in the pg_dump, with its table name, column names (parsed from the COPY header), and tab-delimited values.
type DumpRow struct {
	Table   string
	Columns []string
	Values  []string
}

// IsNull reports whether a valid field index contains a COPY SQL NULL.
func (r DumpRow) IsNull(index int) bool {
	return index >= 0 && index < len(r.Values) && r.Values[index] == nullSentinel
}

// ParseDump streams a PostgreSQL pg_dump and emits DumpRows from every COPY block to the provided callback.
func ParseDump(r io.Reader, emit func(DumpRow) error) error {
	return parseDump(r, nil, emit)
}

// ParseDumpWithBlocks streams a pg_dump like ParseDump and additionally invokes onBlock for every recognized COPY header — including empty blocks, whose presence is the only signal Import's production-scale completeness check can use without straining memory.
func ParseDumpWithBlocks(r io.Reader, onBlock func(table string), emit func(DumpRow) error) error {
	return parseDump(r, onBlock, emit)
}

func parseDump(r io.Reader, onBlock func(table string), emit func(DumpRow) error) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	var columns []string
	inCopy := false
	table := ""
	lineNum := 0

	for scanner.Scan() {
		lineNum++
		line := scanner.Text()

		if !inCopy {
			if copyInfo, ok := parseCopyHeader(line); ok {
				table = copyInfo.table
				columns = copyInfo.columns
				inCopy = true
				if onBlock != nil {
					onBlock(table)
				}
			}
			continue
		}

		if line == "\\." {
			inCopy = false
			table = ""
			columns = nil
			continue
		}

		values := strings.Split(line, "\t")
		for i, v := range values {
			if v == "\\N" {
				values[i] = nullSentinel
			} else {
				values[i] = decodeCopyField(v)
			}
		}
		if err := emit(DumpRow{Table: table, Columns: columns, Values: values}); err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("scanning dump: %w", err)
	}
	if inCopy {
		return fmt.Errorf("%w: EOF inside COPY block for %s (missing \\. terminator)", ErrTruncatedDump, table)
	}
	return nil
}

type copyHeader struct {
	table   string
	columns []string
}

func parseCopyHeader(line string) (copyHeader, bool) {
	if !strings.HasPrefix(line, "COPY ") {
		return copyHeader{}, false
	}
	rest := strings.TrimPrefix(line, "COPY ")

	table := ""
	switch {
	case strings.HasPrefix(rest, "public."):
		table = strings.TrimPrefix(rest, "public.")
	case strings.HasPrefix(rest, `"public".`):
		table = strings.TrimPrefix(rest, `"public".`)
	default:
		return copyHeader{}, false
	}
	if strings.HasPrefix(table, `"`) {
		if end := strings.Index(table, `".`); end >= 0 {
			table = table[1:end]
		} else if end := strings.Index(table, `" `); end >= 0 {
			table = table[1:end]
		}
	} else {
		if sp := strings.IndexAny(table, " ("); sp >= 0 {
			table = table[:sp]
		}
	}

	open := strings.IndexByte(line, '(')
	closeIdx := strings.LastIndexByte(line, ')')
	if open < 0 || closeIdx < 0 || closeIdx < open {
		return copyHeader{table: table, columns: nil}, true
	}
	body := line[open+1 : closeIdx]
	cols := strings.Split(body, ",")
	for i, c := range cols {
		c = strings.TrimSpace(c)
		c = strings.Trim(c, `"`)
		cols[i] = c
	}
	return copyHeader{table: table, columns: cols}, true
}

const derivedVideoTable = "derived_video"

const trailerTable = "source_dmm_trailer"

const (
	derivedVideoActressTable  = "derived_video_actress"
	derivedVideoCategoryTable = "derived_video_category"
	derivedVideoDirectorTable = "derived_video_director"
)

func decodeCopyField(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' {
			b.WriteByte(s[i])
			continue
		}
		if i+1 >= len(s) {
			b.WriteByte('\\')
			continue
		}
		switch s[i+1] {
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		case 'r':
			b.WriteByte('\r')
		case 'b':
			b.WriteByte('\b')
		case 'f':
			b.WriteByte('\f')
		case 'v':
			b.WriteByte('\v')
		case '\\':
			b.WriteByte('\\')
		default:
			b.WriteByte('\\')
			b.WriteByte(s[i+1])
		}
		i++
	}
	return b.String()
}
