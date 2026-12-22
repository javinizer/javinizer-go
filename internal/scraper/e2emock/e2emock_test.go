package e2emock

import (
	"context"
	"strings"
	"testing"
)

func TestScraper_Search(t *testing.T) {
	s := &Scraper{}
	ctx := context.Background()

	testCases := []struct {
		name       string
		id         string
		wantErr    bool
		errSubstr  string
		wantID     string
		wantTitle  string
		wantActrJP string
	}{
		{"good prefix success", "GOOD-001", false, "", "GOOD-001", "E2E Movie GOOD-001", ""},
		{"good prefix lowercased", "good-002", false, "", "good-002", "E2E Movie good-002", ""},
		{"multi prefix success", "MULTI-001", false, "", "MULTI-001", "E2E Movie MULTI-001", ""},
		{"path prefix returns long title + original title", "PATH-001", false, "", "PATH-001", strings.Repeat("Long ", 40) + "PATH-001", ""},
		{"fail prefix returns verbose error", "FAIL-002", true, "e2emock:", "", "", ""},
		{"fail error mentions id", "FAIL-003", true, "FAIL-003", "", "", ""},
		{"alias prefix success with seeded japanese name", "ALIAS-001", false, "", "ALIAS-001", "E2E Alias Movie ALIAS-001", "朝日芹奈"},
		{"alias prefix lowercased", "alias-009", false, "", "alias-009", "E2E Alias Movie alias-009", "朝日芹奈"},
		{"unrecognized id errors loud", "UNKNOWN-001", true, "unrecognized ID", "", "", ""},
		{"whitespace trimmed", "  GOOD-001  ", false, "", "GOOD-001", "E2E Movie GOOD-001", ""},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := s.Search(ctx, tc.id)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for id %q, got nil", tc.id)
				}
				if tc.errSubstr != "" && !strings.Contains(err.Error(), tc.errSubstr) {
					t.Errorf("error %q must contain %q", err.Error(), tc.errSubstr)
				}
				if res != nil {
					t.Errorf("expected nil result on error, got %+v", res)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error for id %q: %v", tc.id, err)
			}
			if res == nil {
				t.Fatalf("expected result for id %q, got nil", tc.id)
			}
			if res.ID != tc.wantID {
				t.Errorf("ID = %q, want %q", res.ID, tc.wantID)
			}
			if res.Title != tc.wantTitle {
				t.Errorf("Title = %q, want %q", res.Title, tc.wantTitle)
			}
			if res.Source != Name {
				t.Errorf("Source = %q, want %q", res.Source, Name)
			}
			if len(res.Actresses) != 1 {
				t.Fatalf("expected 1 actress, got %d", len(res.Actresses))
			}
			if res.Actresses[0].JapaneseName != tc.wantActrJP {
				t.Errorf("actress JapaneseName = %q, want %q", res.Actresses[0].JapaneseName, tc.wantActrJP)
			}
		})
	}
}

func TestScraper_GetURL(t *testing.T) {
	s := &Scraper{}
	got, err := s.GetURL(context.Background(), "GOOD-001")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(got, "GOOD-001") {
		t.Errorf("GetURL = %q, must contain the id", got)
	}
}

func TestScraper_Name_IsEnabled_Close(t *testing.T) {
	s := &Scraper{}
	if s.Name() != Name {
		t.Errorf("Name() = %q, want %q", s.Name(), Name)
	}
	if !s.IsEnabled() {
		t.Error("IsEnabled() must be true — the e2e binary registers only this scraper")
	}
	if err := s.Close(); err != nil {
		t.Errorf("Close() returned error: %v", err)
	}
	if cfg := s.Config(); cfg == nil || !cfg.Enabled {
		t.Error("Config() must return enabled settings")
	}
}

func TestScraper_Search_NilResult(t *testing.T) {
	s := &Scraper{}
	res, err := s.Search(context.Background(), "NIL-001")
	if err != nil {
		t.Fatalf("unexpected error for NIL-* id: %v", err)
	}
	if res != nil {
		t.Fatalf("expected nil result for NIL-* id, got %+v", res)
	}
}
