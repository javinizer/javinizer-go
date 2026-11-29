package libredmm

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func TestPayloadToResultFinal_FullPayload(t *testing.T) {
	now := time.Now()
	payload := &moviePayload{
		Code:           "ABC-123",
		BaseCode:       "ABC-123",
		Title:          "Test Movie Title",
		Description:    "Test description",
		ReleaseDate:    now.Format(time.RFC3339),
		RuntimeMinutes: 120,
		Cover: &coverPayload{
			URL:      "https://example.com/cover.jpg",
			ThumbURL: "https://example.com/thumb.jpg",
		},
		Directors: []namedEntity{{ID: 1, Name: "Director X"}},
		Makers:    []namedEntity{{ID: 2, Name: "Maker X"}},
		Labels:    []namedEntity{{ID: 3, Name: "Label X"}},
		Series:    []namedEntity{{ID: 4, Name: "Series X"}},
		Genres:    []namedEntity{{ID: 5, Name: "Genre1"}, {ID: 6, Name: "Genre2"}},
		Actresses: []actressPayload{
			{ID: 100, Name: "Actress A", ImageURL: "https://example.com/actress.jpg"},
		},
		SampleImages: []string{"https://example.com/sample1.jpg"},
		Review:       &reviewPayload{Average: 4.5, Count: 12},
	}
	result := payloadToResult(payload, "https://www.libredmm.com/api/v1/movies/ABC-123", "ABC-123", &http.Client{})
	if result.ID != "ABC-123" {
		t.Errorf("expected ID ABC-123, got %s", result.ID)
	}
	if result.Title != "Test Movie Title" {
		t.Errorf("expected Test Movie Title, got %s", result.Title)
	}
	if result.Runtime != 120 {
		t.Errorf("expected runtime 120, got %d", result.Runtime)
	}
	if result.Director != "Director X" {
		t.Errorf("expected Director X, got %s", result.Director)
	}
	if result.Maker != "Maker X" {
		t.Errorf("expected Maker X, got %s", result.Maker)
	}
	if result.Label != "Label X" {
		t.Errorf("expected Label X, got %s", result.Label)
	}
	if result.Series != "Series X" {
		t.Errorf("expected Series X, got %s", result.Series)
	}
	if len(result.Genres) != 2 {
		t.Errorf("expected 2 genres, got %d", len(result.Genres))
	}
	if len(result.Actresses) != 1 {
		t.Errorf("expected 1 actress, got %d", len(result.Actresses))
	}
	if result.ReleaseDate == nil {
		t.Error("expected release date")
	}
	if result.Rating == nil || result.Rating.Score != 4.5 || result.Rating.Votes != 12 {
		t.Errorf("expected rating score 4.5 / votes 12, got %v", result.Rating)
	}
	if result.SourceURL != "https://www.libredmm.com/movies/ABC-123" {
		t.Errorf("expected canonical web URL, got %s", result.SourceURL)
	}
}

func TestPayloadToResultFinal_NilPayload(t *testing.T) {
	result := payloadToResult(nil, "https://www.libredmm.com/movies/abc-123.json", "ABC-123", &http.Client{})
	if result.ID != "abc-123" {
		t.Errorf("expected ID from URL abc-123, got %s", result.ID)
	}
}

func TestPayloadToResultFinal_EmptyPayload(t *testing.T) {
	payload := &moviePayload{}
	result := payloadToResult(payload, "https://www.libredmm.com/movies/abc-123.json", "ABC-123", &http.Client{})
	if result.ID != "abc-123" {
		t.Errorf("expected normalized ID abc-123, got %s", result.ID)
	}
}

func TestParseReleaseDateFinal(t *testing.T) {
	tests := []struct {
		input string
		want  bool
	}{
		{time.Now().Format(time.RFC3339Nano), true},
		{time.Now().Format(time.RFC3339), true},
		{"2024-01-15", true},
		{"2024-01-15 10:30:00", true},
		{"invalid", false},
		{"", false},
	}
	for _, tt := range tests {
		result := parseReleaseDate(tt.input)
		if (result != nil) != tt.want {
			t.Errorf("parseReleaseDate(%q) non-nil=%v, want %v", tt.input, result != nil, tt.want)
		}
	}
}

func TestParseActressesFinal(t *testing.T) {
	entries := []actressPayload{
		{Name: "波多野結衣", ImageURL: "https://example.com/a.jpg"},
		{Name: "Jane Doe", ImageURL: "https://example.com/b.jpg"},
		{Name: "", ImageURL: ""},
	}
	result := parseActresses(entries, "https://www.libredmm.com")
	if len(result) != 2 {
		t.Fatalf("expected 2 actresses (empty skipped), got %d", len(result))
	}
	if result[0].JapaneseName != "波多野結衣" {
		t.Errorf("expected Japanese name, got %s", result[0].JapaneseName)
	}
	if result[1].FirstName != "Jane" {
		t.Errorf("expected FirstName Jane, got %s", result[1].FirstName)
	}
}

func TestDedupeResolvedURLsFinal(t *testing.T) {
	urls := []string{
		"https://example.com/1.jpg",
		"https://example.com/2.jpg",
		"https://example.com/1.jpg",
	}
	result := dedupeResolvedURLs(urls, "https://www.libredmm.com")
	if len(result) != 2 {
		t.Fatalf("expected 2 deduplicated URLs, got %d", len(result))
	}
}

func TestDedupeStringsFinal(t *testing.T) {
	values := []string{"A", "B", "A", "", "B", "C"}
	result := dedupeStrings(values)
	if len(result) != 3 {
		t.Fatalf("expected 3 deduplicated values, got %d: %v", len(result), result)
	}
}

func TestFirstNamedEntityFinal(t *testing.T) {
	if v := firstNamedEntity([]namedEntity{{Name: ""}, {Name: ""}, {Name: "Hello"}, {Name: "World"}}); v != "Hello" {
		t.Errorf("expected Hello, got %q", v)
	}
	if v := firstNamedEntity([]namedEntity{{Name: ""}, {Name: ""}}); v != "" {
		t.Errorf("expected empty, got %q", v)
	}
}

func TestBuildSearchURLFinal(t *testing.T) {
	url := buildSearchURL("https://www.libredmm.com", "ABC-123")
	if url != "https://www.libredmm.com/api/v1/movies/ABC-123" {
		t.Errorf("unexpected API URL: %s", url)
	}
}

func TestExtractIDFromURLFinal(t *testing.T) {
	tests := []struct {
		url  string
		want string
	}{
		{"https://www.libredmm.com/movies/ABC-123.json", "ABC-123"},
		{"https://www.libredmm.com/movies/ABC-123", "ABC-123"},
		{"https://www.libredmm.com/cid/ABC-123.json", "ABC-123"},
		{"https://www.libredmm.com/search?q=ABC-123", ""}, // search URL doesn't have path-based ID
		{"https://www.libredmm.com/other", ""},
	}
	for _, tt := range tests {
		got := extractIDFromURL(tt.url)
		if got != tt.want {
			t.Errorf("extractIDFromURL(%q) = %q, want %q", tt.url, got, tt.want)
		}
	}
}

func TestStripANSICodesFinal(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"\x1b[31mHello\x1b[0m", "Hello"},
		{"normal text", "normal text"},
		{"\x1bGarbage{\"key\":\"val\"}", "{\"key\":\"val\"}"},
		{"prefix\x1b[0m{\"key\":\"val\"}", "{\"key\":\"val\"}"},
	}
	for _, tt := range tests {
		got := stripANSICodes(tt.input)
		if got != tt.want {
			t.Errorf("stripANSICodes() = %q, want %q", got, tt.want)
		}
	}
}

func TestStripJSONSuffixFinal(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"https://www.libredmm.com/movies/abc-123.json", "https://www.libredmm.com/movies/abc-123"},
		{"https://www.libredmm.com/movies/abc-123", "https://www.libredmm.com/movies/abc-123"},
	}
	for _, tt := range tests {
		got := stripJSONSuffix(tt.input)
		if got != tt.want {
			t.Errorf("stripJSONSuffix(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestToHTTPSFinal(t *testing.T) {
	if toHTTPS("http://example.com/image.jpg") != "https://example.com/image.jpg" {
		t.Error("expected http to be converted to https")
	}
	if toHTTPS("https://example.com/image.jpg") != "https://example.com/image.jpg" {
		t.Error("expected https to remain https")
	}
}

func TestNormalizeMovieURLFinal(t *testing.T) {
	tests := []struct {
		raw  string
		base string
		ok   bool
	}{
		{"https://www.libredmm.com/movies/abc-123.json", "https://www.libredmm.com", true},
		{"https://www.libredmm.com/search?q=ABC-123", "https://www.libredmm.com", true},
		{"https://www.libredmm.com/cid/abc-123", "https://www.libredmm.com", true},
		{"https://other.com/movies/abc-123", "https://www.libredmm.com", false},
		{"not-a-url", "https://www.libredmm.com", false},
	}
	for _, tt := range tests {
		_, ok := normalizeMovieURL(tt.raw, tt.base)
		if ok != tt.ok {
			t.Errorf("normalizeMovieURL(%q) ok=%v, want %v", tt.raw, ok, tt.ok)
		}
	}
}

func TestMoviePayloadJSONParsingFinal(t *testing.T) {
	data := `{
		"code": "ABC-123",
		"base_code": "ABC-123",
		"title": "Test Title",
		"actresses": [{"id": 100, "name": "Actress A", "image_url": "https://example.com/a.jpg"}],
		"cover": {"url": "https://example.com/cover.jpg", "thumb_url": "https://example.com/thumb.jpg"},
		"release_date": "2024-01-15",
		"directors": [{"id": 1, "name": "Dir"}],
		"genres": [{"id": 2, "name": "G1"}, {"id": 3, "name": "G2"}],
		"makers": [{"id": 4, "name": "M1"}],
		"labels": [{"id": 5, "name": "L1"}],
		"runtime_minutes": 120,
		"review": {"average": 4.5, "count": 10},
		"sample_images": ["https://example.com/s1.jpg"]
	}`
	var payload moviePayload
	if err := json.Unmarshal([]byte(data), &payload); err != nil {
		t.Fatalf("failed to parse JSON: %v", err)
	}
	if payload.BaseCode != "ABC-123" {
		t.Errorf("expected ABC-123, got %s", payload.BaseCode)
	}
	if payload.RuntimeMinutes != 120 {
		t.Errorf("expected 120, got %d", payload.RuntimeMinutes)
	}
}

func TestPayloadToResultFinal_ProductAsContentID(t *testing.T) {
	payload := &moviePayload{
		Code:     "ABC-123",
		BaseCode: "ABC-123",
		Title:    "Test",
		Products: []productPayload{
			{ContentID: "abc123", Preferred: false},
			{ContentID: "abc00123", Preferred: true},
		},
	}
	result := payloadToResult(payload, "https://www.libredmm.com/api/v1/movies/ABC-123", "ABC-123", &http.Client{})
	if result.ContentID != "abc00123" {
		t.Errorf("expected ContentID abc00123 (from preferred product), got %s", result.ContentID)
	}
}
