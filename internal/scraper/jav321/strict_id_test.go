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
