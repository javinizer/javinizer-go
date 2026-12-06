package jav321

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSearch_RejectsRedirectToAnotherTitle(t *testing.T) {
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/search" {
			// The search jumps straight to the closest title.
			http.Redirect(w, r, server.URL+"/video/abf00342", http.StatusFound)
			return
		}
		_, _ = fmt.Fprint(w, `<html><body><h3>Other title</h3><b>品番</b>: ABF-342<br></body></html>`)
	}))
	defer server.Close()
	s := newScraper(&models.ScraperSettings{Enabled: true, BaseURL: server.URL}, nil, models.FlareSolverrConfig{})

	result, err := s.Search(context.Background(), "BF-342")

	require.Nil(t, result)
	se, ok := models.AsScraperError(err)
	require.True(t, ok, "error %v", err)
	assert.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
}

func TestGetURL_CardMatchIgnoresZeroPadding(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `<div><a href="/video/abp00001">ABP-001 Title</a></div><div><a href="/video/abp00010">ABP-010 Title</a></div>`)
	}))
	defer server.Close()
	s := newScraper(&models.ScraperSettings{Enabled: true, BaseURL: server.URL}, nil, models.FlareSolverrConfig{})

	got, err := s.GetURL(context.Background(), "ABP-1")

	require.NoError(t, err)
	assert.Equal(t, server.URL+"/video/abp00001", got)
}

func TestSearch_RejectsRedirectForBareNumber(t *testing.T) {
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/search" {
			http.Redirect(w, r, server.URL+"/video/adn00823", http.StatusFound)
			return
		}
		_, _ = fmt.Fprint(w, `<html><body><h3>Other title</h3><b>品番</b>: ADN-823<br></body></html>`)
	}))
	defer server.Close()
	s := newScraper(&models.ScraperSettings{Enabled: true, BaseURL: server.URL}, nil, models.FlareSolverrConfig{})

	result, err := s.Search(context.Background(), "82")

	require.Nil(t, result)
	se, ok := models.AsScraperError(err)
	require.True(t, ok, "error %v", err)
	assert.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
}

func TestGetURL_CardMatchUsesVideoPath(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `<div><a href="/video/118abp00001">タイトルのみ</a></div><div><a href="%zz">broken</a></div>`)
	}))
	defer server.Close()
	s := newScraper(&models.ScraperSettings{Enabled: true, BaseURL: server.URL}, nil, models.FlareSolverrConfig{})

	got, err := s.GetURL(context.Background(), "ABP-1")

	require.NoError(t, err)
	assert.Equal(t, server.URL+"/video/118abp00001", got)
}

func TestGetURL_DirectRedirectMustBeTheRequestedTitle(t *testing.T) {
	for _, tc := range []struct{ id, target string }{{"BF-342", "/video/abf00342"}, {"ABF-342", "/video/118abf00342"}} {
		var server *httptest.Server
		server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/search" {
				http.Redirect(w, r, server.URL+tc.target, http.StatusFound)
				return
			}
			_, _ = fmt.Fprint(w, `<html><body>detail</body></html>`)
		}))
		s := newScraper(&models.ScraperSettings{Enabled: true, BaseURL: server.URL}, nil, models.FlareSolverrConfig{})

		got, err := s.GetURL(context.Background(), tc.id)

		if tc.id == "BF-342" {
			se, ok := models.AsScraperError(err)
			require.True(t, ok, "error %v", err)
			assert.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
			assert.Empty(t, got)
		} else {
			require.NoError(t, err)
			assert.Equal(t, server.URL+tc.target, got)
		}
		server.Close()
	}
}

// The redirect path names the requested title, but the detail page itself
// reports another one; the page's own ID decides.
func TestSearch_RejectsDetailPageForAnotherTitle(t *testing.T) {
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/search" {
			http.Redirect(w, r, server.URL+"/video/bf00342", http.StatusFound)
			return
		}
		_, _ = fmt.Fprint(w, `<html><body><h3>Other title</h3><b>品番</b>: ABF-342<br></body></html>`)
	}))
	defer server.Close()
	s := newScraper(&models.ScraperSettings{Enabled: true, BaseURL: server.URL}, nil, models.FlareSolverrConfig{})

	result, err := s.Search(context.Background(), "BF-342")

	require.Nil(t, result)
	se, ok := models.AsScraperError(err)
	require.True(t, ok, "error %v", err)
	assert.Equal(t, models.ScraperErrorKindNotFound, se.Kind)
	assert.Contains(t, se.Message, "Jav321 page is ABF-342")
}

// IDs the generic ID pattern would truncate (series digits, two-letter
// suffix) still match the requested title.
func TestSearch_AcceptsFullLabeledID(t *testing.T) {
	for _, tc := range []struct{ id, target string }{{"T28-623", "/video/55t2800623"}, {"IPX-535HD", "/video/ipx00535hd"}} {
		var server *httptest.Server
		server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/search" {
				http.Redirect(w, r, server.URL+tc.target, http.StatusFound)
				return
			}
			_, _ = fmt.Fprintf(w, `<html><body><h3>Title</h3><b>品番</b>: %s<br></body></html>`, tc.id)
		}))
		s := newScraper(&models.ScraperSettings{Enabled: true, BaseURL: server.URL}, nil, models.FlareSolverrConfig{})

		result, err := s.Search(context.Background(), tc.id)

		require.NoError(t, err, tc.id)
		require.NotNil(t, result, tc.id)
		server.Close()
	}
}

// The ID the matcher takes from a file name finds the page that states it
// in the site's own spelling (HD for the folded H, a padded content ID).
func TestSearch_FindsPageForMatchedFileName(t *testing.T) {
	m, err := matcher.NewMatcher(&matcher.Config{})
	require.NoError(t, err)
	id := m.MatchString("IPX-535-HD-480p.mkv")
	require.Equal(t, "IPX-535H", id)
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/search" {
			http.Redirect(w, r, server.URL+"/video/ipx00535hd", http.StatusFound)
			return
		}
		_, _ = fmt.Fprint(w, `<html><body><h3>Title</h3><b>品番</b>: IPX-535HD<br></body></html>`)
	}))
	defer server.Close()
	s := newScraper(&models.ScraperSettings{Enabled: true, BaseURL: server.URL}, nil, models.FlareSolverrConfig{})

	result, err := s.Search(context.Background(), id)

	require.NoError(t, err)
	require.NotNil(t, result)
}

// Jav321 paths are DMM content IDs, which may carry a distribution tail
// (the r of a rental release); the redirect is the requested title.
func TestSearch_AcceptsContentIDWithDistributionTail(t *testing.T) {
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/search" {
			http.Redirect(w, r, server.URL+"/video/149rd245r", http.StatusFound)
			return
		}
		_, _ = fmt.Fprint(w, `<html><body><h3>Title</h3><b>品番</b>: RD-245<br></body></html>`)
	}))
	defer server.Close()
	s := newScraper(&models.ScraperSettings{Enabled: true, BaseURL: server.URL}, nil, models.FlareSolverrConfig{})

	result, err := s.Search(context.Background(), "RD-245")

	require.NoError(t, err)
	require.NotNil(t, result)
}
