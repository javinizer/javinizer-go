package r18devdump

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/remasterid"

	_ "github.com/mattn/go-sqlite3"
)

const dmmCDNBase = "https://pics.dmm.co.jp/"

// Store is a read-only local lookup over a cached r18.dev dump.
type Store struct {
	db   *sql.DB
	path string

	contentIndexMu     sync.Mutex
	contentIndexKnown  bool
	contentFoldIndexed bool
}

// Open opens a read-only connection to the dump sidecar database.
func Open(path string) (*Store, error) {
	return OpenContext(context.Background(), path)
}

// Close releases the underlying database connection.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

type dumpDVDRow struct {
	contentID    string
	dvdID        string
	releaseDate  string
	serviceCode  string
	variantCount int64
}

func (s *Store) selectDVDRow(ctx context.Context, key, id string) (dumpDVDRow, bool, error) {
	queryIdentity := dumpMarkerDisplayKey(id)
	rawMarker := isRawDumpMarkerQuery(id)
	rows, err := s.db.QueryContext(ctx,
		`SELECT content_id, dvd_id, release_date, service_code,
		(SELECT COUNT(*) FROM videos AS all_variants WHERE all_variants.content_id = videos.content_id)
		FROM videos WHERE dvd_id_norm = ? ORDER BY content_id`,
		key,
	)
	if err != nil {
		return dumpDVDRow{}, false, fmt.Errorf("dump dvd_id lookup failed for %q: %w", key, err)
	}
	defer func() { _ = rows.Close() }()

	matches := make([]dumpDVDRow, 0)
	for rows.Next() {
		var row dumpDVDRow
		var dvdID, releaseDate, serviceCode sql.NullString
		var variants int64
		if err := rows.Scan(&row.contentID, &dvdID, &releaseDate, &serviceCode, &variants); err != nil {
			return dumpDVDRow{}, false, fmt.Errorf("dump dvd_id lookup failed for %q: scan: %w", key, err)
		}
		row.variantCount = variants
		row.dvdID = dvdID.String
		row.releaseDate = releaseDate.String
		row.serviceCode = serviceCode.String
		if !matchesMarkerIdentity(rawMarker, queryIdentity, row.contentID, id, row.dvdID) {
			continue
		}
		matches = append(matches, row)
	}
	if err := rows.Err(); err != nil {
		return dumpDVDRow{}, false, fmt.Errorf("dump dvd_id lookup failed for %q: %w", key, err)
	}
	if len(matches) == 0 {
		return dumpDVDRow{}, false, nil
	}

	buckets := contentIDBuckets(matches)
	literal := strings.TrimSpace(id)
	for _, row := range matches {
		if row.contentID == literal && row.variantCount == 1 {
			return row, true, nil
		}
	}
	for _, candidate := range ContentIDCandidatesWithMarker(id) {
		if row, ok := selectContentID(buckets[foldContentID(candidate)], candidate, false); ok {
			return row, true, nil
		}
	}
	for _, row := range matches {
		if len(buckets[foldContentID(row.contentID)]) == 1 && row.variantCount == 1 {
			return row, true, nil
		}
	}
	return dumpDVDRow{}, false, nil
}

// LookupByDVDID resolves a display dvd_id (e.g. "IPX-535") to its DMM content_id, provided that raw ID has only one service row.
func (s *Store) LookupByDVDID(ctx context.Context, dvdID string) (string, error) {
	if s == nil || dvdID == "" {
		return "", models.ErrDumpMiss
	}
	exact, err := s.queryContentIDs(ctx, []string{strings.TrimSpace(dvdID)}, false)
	if err != nil {
		return "", err
	}
	if len(exact) > 1 {
		return "", models.ErrDumpMiss
	}
	for _, key := range dumpNormKeys(dvdID) {
		row, found, err := s.selectDVDRow(ctx, key, dvdID)
		if err != nil {
			return "", err
		}
		if found {
			return row.contentID, nil
		}
	}
	return "", models.ErrDumpMiss
}

// LookupByContentID resolves a DMM content_id back to its display dvd_id.
func (s *Store) LookupByContentID(ctx context.Context, contentID string) (string, error) {
	if s == nil || contentID == "" {
		return "", models.ErrDumpMiss
	}
	rows, err := s.queryContentIDs(ctx, []string{contentID}, false)
	if err != nil {
		return "", err
	}
	if len(rows) == 0 {
		rows, err = s.queryContentIDs(ctx, []string{contentID}, true)
		if err != nil {
			return "", err
		}
	}
	row, found := selectContentID(rows, contentID, true)
	if !found {
		return "", models.ErrDumpMiss
	}
	if row.dvdID == "" {
		return "", models.ErrDumpNoDVDID
	}
	return row.dvdID, nil
}

// MatchByDisplayID resolves a display ID to matching dump rows in candidate priority order.
func (s *Store) MatchByDisplayID(ctx context.Context, id string) ([]models.DumpMatch, error) {
	if s == nil {
		return nil, models.ErrDumpMiss
	}
	literal := strings.TrimSpace(id)
	exact, err := s.queryContentIDs(ctx, []string{literal}, false)
	if err != nil {
		return nil, err
	}
	hasExact := len(exact) != 0
	norm := normalizeDVDID(id)
	if norm != "" && !hasExact {
		for _, key := range dumpNormKeys(id) {
			row, found, err := s.selectDVDRow(ctx, key, id)
			if err != nil {
				return nil, err
			}
			if found {
				return []models.DumpMatch{{
					ContentID:   row.contentID,
					DVDID:       row.dvdID,
					ReleaseDate: row.releaseDate,
					ServiceCode: row.serviceCode,
				}}, nil
			}
		}
	}
	if !hasExact {
		exact, err = s.queryContentIDs(ctx, []string{literal}, true)
		if err != nil {
			return nil, err
		}
	}
	if len(exact) > 1 {
		return nil, models.ErrDumpMiss
	}

	exactID := literal
	compacted := strings.NewReplacer("_", "", ".", "").Replace(normalizeDVDID(id))
	candidates := ContentIDCandidates(id)
	if remasterMarkerTailRgx.MatchString(compacted) {
		candidates = ContentIDCandidatesWithMarker(id)
	}

	seen := make(map[string]bool, len(candidates)+1)
	probe := make([]string, 0, len(candidates)+1)
	if exactID != "" {
		probe = appendUniqueBy(probe, seen, foldContentID, exactID)
	}
	probe = appendUniqueBy(probe, seen, foldContentID, candidates...)
	if len(probe) == 0 {
		return nil, models.ErrDumpMiss
	}

	rows, err := s.queryContentIDs(ctx, probe, true)
	if err != nil {
		return nil, fmt.Errorf("dump candidate lookup failed for %q: %w", id, err)
	}
	buckets := contentIDBuckets(rows)
	queryIdentity := dumpMarkerDisplayKey(id)
	rawMarker := isRawDumpMarkerQuery(id)
	matches := make([]models.DumpMatch, 0, len(rows))
	for _, candidate := range probe {
		row, ok := selectContentID(buckets[foldContentID(candidate)], candidate, candidate == exactID)
		if !ok {
			continue
		}
		if row.dvdID != "" && !matchesMarkerIdentity(rawMarker, queryIdentity, row.contentID, exactID, row.dvdID) {
			continue
		}
		matches = append(matches, models.DumpMatch{
			ContentID: row.contentID, DVDID: row.dvdID,
			ReleaseDate: row.releaseDate, ServiceCode: row.serviceCode,
		})
	}
	if len(matches) == 0 {
		return nil, models.ErrDumpMiss
	}
	return matches, nil
}

// LookupMovie resolves an exact raw content_id or a display dvd_id to a fully-populated DumpMovie with all related entities joined.
func (s *Store) LookupMovie(ctx context.Context, dvdID string) (*models.DumpMovie, error) {
	if s == nil || dvdID == "" {
		return nil, models.ErrDumpMiss
	}
	keys := dumpNormKeys(dvdID)
	exact, err := s.queryContentIDs(ctx, []string{strings.TrimSpace(dvdID)}, false)
	if err != nil {
		return nil, err
	}
	if len(exact) > 1 {
		return nil, models.ErrDumpMiss
	}
	if len(exact) != 0 {
		if exact[0].dvdID == "" {
			return nil, models.ErrDumpMiss
		}
		keys = dumpNormKeys(exact[0].dvdID)
	}
	if len(keys) == 0 {
		return nil, models.ErrDumpMiss
	}

	for _, key := range keys {
		var row dumpDVDRow
		if len(exact) != 0 {
			row = exact[0]
		} else {
			var rowFound bool
			var selectErr error
			row, rowFound, selectErr = s.selectDVDRow(ctx, key, dvdID)
			if selectErr != nil {
				return nil, selectErr
			}
			if !rowFound {
				continue
			}
		}
		movie, err := s.scanMovie(ctx, key, s.db.QueryRowContext(ctx, movieSelect+`
		WHERE dvd_id_norm = ? AND content_id = ? LIMIT 1`, key, row.contentID))
		if !errors.Is(err, models.ErrDumpMiss) {
			return movie, err
		}
	}
	return nil, models.ErrDumpMiss
}

const movieSelect = `SELECT
		content_id, dvd_id, title_en, title_ja, comment_en, comment_ja,
		runtime_mins, release_date, sample_url,
		maker_id, label_id, series_id,
		jacket_full_url, jacket_thumb_url,
		gallery_full_first, gallery_full_last,
		gallery_thumb_first, gallery_thumb_last,
		site_id, service_code
		FROM videos`

// LookupMovieByContentID resolves an exact raw content_id even without a dvd_id.
func (s *Store) LookupMovieByContentID(ctx context.Context, contentID string) (*models.DumpMovie, error) {
	if s == nil || contentID == "" {
		return nil, models.ErrDumpMiss
	}
	return s.scanMovie(ctx, contentID, s.db.QueryRowContext(ctx, movieSelect+`
		WHERE content_id COLLATE BINARY = ?
		GROUP BY content_id COLLATE BINARY HAVING COUNT(*) = 1`, contentID))
}

func (s *Store) scanMovie(ctx context.Context, key string, row *sql.Row) (*models.DumpMovie, error) {
	var m models.DumpMovie
	var makerID, labelID, seriesID, dvdIDCol sql.NullString
	var titleEn, titleJa, commentEn, commentJa, sampleURL sql.NullString
	var jacketFull, jacketThumb, galleryFirst, galleryLast sql.NullString
	var thumbFirst, thumbLast sql.NullString
	var siteID, serviceCode, releaseDate sql.NullString
	var runtime sql.NullInt64
	err := row.Scan(
		&m.ContentID, &dvdIDCol, &titleEn, &titleJa, &commentEn, &commentJa,
		&runtime, &releaseDate, &sampleURL,
		&makerID, &labelID, &seriesID,
		&jacketFull, &jacketThumb,
		&galleryFirst, &galleryLast,
		&thumbFirst, &thumbLast,
		&siteID, &serviceCode,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, models.ErrDumpMiss
	}
	if err != nil {
		return nil, fmt.Errorf("dump lookup movie %q: %w", key, err)
	}

	m.DVDID = dvdIDCol.String
	m.TitleEn = titleEn.String
	m.TitleJa = titleJa.String
	m.CommentEn = commentEn.String
	m.CommentJa = commentJa.String
	m.Runtime = int(runtime.Int64)
	m.ReleaseDate = releaseDate.String
	m.SampleURL = sampleURL.String
	m.JacketFullURL = jacketFull.String
	m.JacketThumbURL = jacketThumb.String
	m.GalleryFirst = galleryFirst.String
	m.GalleryLast = galleryLast.String
	if m.GalleryFirst == "" || m.GalleryLast == "" {
		m.GalleryFirst = thumbFirst.String
		m.GalleryLast = thumbLast.String
	}
	m.SiteID = siteID.String
	m.ServiceCode = serviceCode.String

	namedJoin := func(table string, id sql.NullString, dst **models.DumpNamedEntity) func() error {
		return func() error {
			return runJoin(func() (*models.DumpNamedEntity, error) {
				return s.lookupNamedEntity(ctx, table, id)
			}, dst)
		}
	}
	for _, j := range []struct {
		name string
		fn   func() error
	}{
		{"maker", namedJoin("makers", makerID, &m.Maker)},
		{"label", namedJoin("labels", labelID, &m.Label)},
		{seriesTable, namedJoin(seriesTable, seriesID, &m.Series)},
		{"director", func() error {
			return runJoin(func() (*models.DumpDirector, error) { return s.lookupDirector(ctx, m.ContentID) }, &m.Director)
		}},
		{"actresses", func() error {
			return runJoin(func() ([]models.DumpActress, error) { return s.lookupActresses(ctx, m.ContentID) }, &m.Actresses)
		}},
		{"categories", func() error {
			return runJoin(func() ([]models.DumpNamedEntity, error) { return s.lookupCategories(ctx, m.ContentID) }, &m.Categories)
		}},
		{"trailer", func() error {
			return runJoin(func() (string, error) { return s.lookupTrailer(ctx, m.ContentID) }, &m.TrailerURL)
		}},
	} {
		if err := j.fn(); err != nil {
			s.logJoinDegraded(m.ContentID, j.name, err)
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return nil, err
			}
		}
	}

	return &m, nil
}

func (s *Store) logJoinDegraded(contentID, join string, err error) {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		logging.Debugf("r18.dev dump: %s lookup cancelled for %q: %v", join, contentID, err)
		return
	}
	logging.Warnf("r18.dev dump: %s lookup failed for %q (degraded): %v", join, contentID, err)
}

func (s *Store) lookupNamedEntity(ctx context.Context, table string, id sql.NullString) (*models.DumpNamedEntity, error) {
	if !id.Valid || id.String == "" {
		return nil, nil
	}
	var e models.DumpNamedEntity
	var nameEn, nameJa sql.NullString
	err := s.db.QueryRowContext(ctx,
		fmt.Sprintf("SELECT name_en, name_ja FROM %s WHERE id = ?", table),
		id.String,
	).Scan(&nameEn, &nameJa)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("lookup %s %q: %w", table, id.String, err)
	}
	e.NameEn = nameEn.String
	e.NameJa = nameJa.String
	return &e, nil
}

func (s *Store) lookupDirector(ctx context.Context, contentID string) (*models.DumpDirector, error) {
	var dirID string
	err := s.db.QueryRowContext(ctx,
		"SELECT director_id FROM video_directors WHERE content_id = ? ORDER BY director_id LIMIT 1",
		contentID,
	).Scan(&dirID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("lookup director join for %q: %w", contentID, err)
	}
	var d models.DumpDirector
	var kanji, kana, romaji sql.NullString
	err = s.db.QueryRowContext(ctx,
		"SELECT name_kanji, name_kana, name_romaji FROM directors WHERE id = ?",
		dirID,
	).Scan(&kanji, &kana, &romaji)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("lookup director %q: %w", dirID, err)
	}
	d.NameKanji = kanji.String
	d.NameKana = kana.String
	d.NameRomaji = romaji.String
	return &d, nil
}

func runJoin[T any](load func() (T, error), dst *T) error {
	val, err := load()
	if err == nil {
		*dst = val
	}
	return err
}

func queryRows[T any](
	ctx context.Context,
	s *Store,
	label, singular, contentID, query string,
	scan func(*sql.Rows, ...any) error,
	read func(func(...any) error) (T, error),
) ([]T, error) {
	rows, err := s.db.QueryContext(ctx, query, contentID)
	if err != nil {
		return nil, fmt.Errorf("lookup %s for %q: %w", label, contentID, err)
	}
	defer func() { _ = rows.Close() }()
	var out []T
	for rows.Next() {
		item, err := read(func(dest ...any) error { return scan(rows, dest...) })
		if err != nil {
			return nil, fmt.Errorf("scan %s for %q: %w", singular, contentID, err)
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate %s for %q: %w", label, contentID, err)
	}
	return out, nil
}

func (s *Store) lookupActresses(ctx context.Context, contentID string) ([]models.DumpActress, error) {
	return s.lookupActressesWithScan(ctx, contentID, (*sql.Rows).Scan)
}

func (s *Store) lookupActressesWithScan(ctx context.Context, contentID string, scan func(*sql.Rows, ...any) error) ([]models.DumpActress, error) {
	return queryRows(ctx, s, "actresses", "actress", contentID,
		`SELECT a.id, a.name_romaji, a.image_url, a.name_kanji, a.name_kana
		FROM video_actresses va JOIN actresses a ON va.actress_id = a.id
		WHERE va.content_id = ? ORDER BY COALESCE(va.ordinality, 999999999), a.id`,
		scan,
		func(scanRow func(...any) error) (models.DumpActress, error) {
			var a models.DumpActress
			var romaji, imageURL, kanji, kana sql.NullString
			if err := scanRow(&a.ID, &romaji, &imageURL, &kanji, &kana); err != nil {
				return models.DumpActress{}, err
			}
			a.NameRomaji, a.ImageURL, a.NameKanji, a.NameKana = romaji.String, imageURL.String, kanji.String, kana.String
			return a, nil
		},
	)
}

func (s *Store) lookupCategories(ctx context.Context, contentID string) ([]models.DumpNamedEntity, error) {
	return s.lookupCategoriesWithScan(ctx, contentID, (*sql.Rows).Scan)
}

func (s *Store) lookupCategoriesWithScan(ctx context.Context, contentID string, scan func(*sql.Rows, ...any) error) ([]models.DumpNamedEntity, error) {
	return queryRows(ctx, s, "categories", "category", contentID,
		`SELECT c.name_en, c.name_ja
		FROM video_categories vc JOIN categories c ON vc.category_id = c.id
		WHERE vc.content_id = ? ORDER BY c.id`,
		scan,
		func(scanRow func(...any) error) (models.DumpNamedEntity, error) {
			var c models.DumpNamedEntity
			var nameEn, nameJa sql.NullString
			if err := scanRow(&nameEn, &nameJa); err != nil {
				return models.DumpNamedEntity{}, err
			}
			c.NameEn, c.NameJa = nameEn.String, nameJa.String
			return c, nil
		},
	)
}

func (s *Store) lookupTrailer(ctx context.Context, contentID string) (string, error) {
	var url sql.NullString
	err := s.db.QueryRowContext(ctx,
		"SELECT url FROM trailers WHERE content_id = ?", contentID,
	).Scan(&url)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("lookup trailer for %q: %w", contentID, err)
	}
	return url.String, nil
}

// Stats reports row count and stored dump metadata.
func (s *Store) Stats(ctx context.Context) (models.DumpStats, error) {
	if s == nil {
		return models.DumpStats{}, fmt.Errorf("dump store is nil")
	}
	var rowCount int64
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM videos").Scan(&rowCount); err != nil {
		return models.DumpStats{}, fmt.Errorf("count videos: %w", err)
	}
	meta, err := s.loadMeta(ctx)
	if err != nil {
		return models.DumpStats{}, err
	}
	return models.DumpStats{
		RowCount:   rowCount,
		SourceURL:  meta["source_url"],
		SourceDate: meta["source_date"],
		ImportedAt: meta["imported_at"],
		Path:       s.path,
	}, nil
}

func (s *Store) loadMeta(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT key, value FROM dump_meta")
	if err != nil {
		return nil, fmt.Errorf("query dump_meta: %w", err)
	}
	defer func() { _ = rows.Close() }()
	meta := map[string]string{}
	for rows.Next() {
		var k string
		var v sql.NullString
		if err := rows.Scan(&k, &v); err != nil {
			return nil, fmt.Errorf("scan dump_meta: %w", err)
		}
		meta[k] = v.String
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate dump_meta: %w", err)
	}
	return meta, nil
}

// ExpandGallery expands a dump gallery range into individual relative paths.
func ExpandGallery(first, last string) []string {
	if first == "" || last == "" {
		return nil
	}
	i := strings.LastIndexByte(first, '-')
	j := strings.LastIndexByte(last, '-')
	if i < 0 || j < 0 {
		return nil
	}
	prefix := first[:i+1]
	lastPrefix := last[:j+1]
	if prefix != lastPrefix {
		return nil
	}
	startStr := first[i+1:]
	endStr := last[j+1:]
	start, err1 := strconv.Atoi(startStr)
	end, err2 := strconv.Atoi(endStr)
	if err1 != nil || err2 != nil || start > end || start < 0 {
		return nil
	}
	if count := end - start + 1; count > 1000 {
		return nil
	}
	urls := make([]string, 0, end-start+1)
	for n := start; n <= end; n++ {
		urls = append(urls, prefix+strconv.Itoa(n))
	}
	return urls
}

// NormalizeDumpURL converts a relative dump image path (e.g. "digital/video/118abw00013/118abw00013pl") into an absolute DMM CDN URL with a .jpg extension.
func NormalizeDumpURL(rel string) string {
	rel = strings.TrimSpace(rel)
	if rel == "" {
		return ""
	}
	if strings.HasPrefix(rel, "http://") || strings.HasPrefix(rel, "https://") {
		return rel
	}
	if !strings.HasSuffix(rel, ".jpg") && !strings.HasSuffix(rel, ".jpeg") {
		rel += ".jpg"
	}
	return dmmCDNBase + rel
}

func normalizeDVDID(id string) string {
	id = strings.ToUpper(id)
	id = strings.ReplaceAll(id, "-", "")
	id = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, id)
	return id
}

var dumpPaddedMarkerRegex = regexp.MustCompile(`^((?:T28|[A-Z]+))([0-9]+)([EZ]?)(HD|H|AI)$`)

var dumpMarkerTailRegex = regexp.MustCompile(`^((?:T28|[A-Z]+)[0-9]+[EZ]?)(H|AI)$`)

var dumpMarkerPinnedTailRegex = regexp.MustCompile(`^([0-9]+)([EZ]?)(HD|H|AI)$`)

func dumpMarkerDisplayKey(id string) string {
	lower := strings.ToLower(strings.TrimSpace(id))
	var series, number, suffix, marker string
	if seg, rest, ok := remasterid.SplitSeparatorSeriesTail(lower); ok {
		if m := dumpMarkerPinnedTailRegex.FindStringSubmatch(strings.ToUpper(rest)); m != nil {
			series, number, suffix, marker = strings.ToUpper(seg), m[1], m[2], m[3]
		}
	}
	if series == "" {
		m := dumpPaddedMarkerRegex.FindStringSubmatch(strings.ToUpper(remasterid.CompactSeparators(lower)))
		if m == nil {
			return ""
		}
		series, number, suffix, marker = m[1], m[2], m[3], m[4]
		if series == "T28" && remasterid.T28TailDecodesTSeries(number) {
			series, number = "T", "28"+number
		}
	}
	return series + "/" + remasterid.TrimNumberZeros(number) + "/" + suffix + "/" + remasterid.FoldMarker(marker)
}

var dumpRawMarkerRegex = regexp.MustCompile(`^(\d*)((?:t28|[a-z]+))(\d+)([ez]?)(hd|ai|h)$`)

func dumpRawMarkerEqual(left, right string) bool {
	if strings.EqualFold(strings.TrimSpace(left), strings.TrimSpace(right)) {
		return true
	}
	key := dumpRawMarkerKey(left)
	return key != "" && key == dumpRawMarkerKey(right)
}

func dumpRawMarkerKey(id string) string {
	raw := strings.ToLower(strings.TrimSpace(id))
	channel := ""
	if len(raw) > 2 && raw[1] == '_' {
		channel, raw = raw[:2], raw[2:]
	}
	m := dumpRawMarkerRegex.FindStringSubmatch(raw)
	if m == nil {
		return ""
	}
	series, number := m[2], m[3]
	if series == remasterid.T28Series {
		if m[1] != "" {
			if !remasterid.IsProvenT28Prefix(channel + m[1]) {
				return ""
			}
		} else if remasterid.T28TailDecodesTSeries(number) {
			series, number = "t", "28"+number
		}
	}
	return channel + m[1] + "/" + series + "/" + strings.TrimLeft(number, "0") + "/" + m[4] + "/" + m[5]
}

func isRawDumpMarkerQuery(id string) bool {
	raw := strings.ToLower(strings.TrimSpace(id))
	parts := remasterMarkerTailRgx.FindStringSubmatch(raw)
	if parts == nil {
		return false
	}
	if underscoreContentIDRegex.FindString(parts[1]) == parts[1] {
		return true
	}
	if strings.ContainsAny(strings.Join(strings.Fields(raw), " "), "-_. ") {
		return false
	}
	return (looksLikeContentID(raw) && contentIDFullRegex.MatchString(raw)) || wideNumericCIDRegex.MatchString(raw)
}

func matchesMarkerIdentity(rawMarker bool, queryIdentity, rowContentID, queryID, rowDVDID string) bool {
	if rawMarker && dumpRawMarkerEqual(rowContentID, queryID) {
		return true
	}
	if !rawMarker && queryIdentity == "" {
		return true
	}
	return queryIdentity != "" && dumpMarkerDisplayKey(rowDVDID) == queryIdentity
}

func dumpNormKeys(id string) []string {
	n := normalizeDVDID(id)
	if compacted := strings.NewReplacer(".", "", "_", "").Replace(n); dumpPaddedMarkerRegex.MatchString(compacted) {
		n = compacted
	}
	if n == "" {
		return nil
	}
	keys := []string{n}
	if m := dumpPaddedMarkerRegex.FindStringSubmatch(n); m != nil {
		number := strings.TrimLeft(m[2], "0")
		if number == "" {
			number = "0"
		}
		for _, digits := range []string{number, strings.Repeat("0", max(0, 3-len(number))) + number} {
			if key := m[1] + digits + m[3] + m[4]; key != n && key != keys[len(keys)-1] {
				keys = append(keys, key)
			}
		}
	}
	for _, key := range slices.Clone(keys) {
		if m := dumpMarkerTailRegex.FindStringSubmatch(key); m != nil && m[2] == "H" {
			keys = append(keys, m[1]+"HD")
		}
	}
	return keys
}
