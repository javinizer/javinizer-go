package jav321

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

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
