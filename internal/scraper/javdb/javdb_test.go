package javdb

import (
	"context"
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"
	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/ratelimit"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewScraper(t *testing.T) {
	scraper := newScraper(&models.ScraperSettings{Enabled: true}, &models.ProxyConfig{}, models.FlareSolverrConfig{})
	require.NotNil(t, scraper)
	assert.Equal(t, "javdb", scraper.Name())
	assert.True(t, scraper.IsEnabled())
}

func TestSearch_Disabled(t *testing.T) {
	scraper := newScraper(&models.ScraperSettings{Enabled: false}, &models.ProxyConfig{}, models.FlareSolverrConfig{})
	_, err := scraper.Search(context.Background(), "IPX-123")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "disabled")
}

func TestSearch_Success(t *testing.T) {
	searchHTML := `
<html>
	<body>
		<div class="movie-list">
			<div class="item">
				<a href="/v/abc123">
					<div class="video-title"><strong>IPX-123</strong> Test Movie Title</div>
					<div class="uid">IPX-123</div>
				</a>
			</div>
		</div>
	</body>
</html>
`
	detailHTML := `
<html>
	<head><title>IPX-123 Test Movie Title - JavDB</title></head>
	<body>
		<h2 class="title is-4"><strong>IPX-123</strong> Test Movie Title</h2>
		<div class="column-video-cover"><img class="video-cover" src="//img.example.com/cover.jpg" /></div>
		<div class="movie-panel-info">
			<div class="panel-block"><strong>番號:</strong><span class="value">IPX-123</span></div>
			<div class="panel-block"><strong>日期:</strong><span class="value">2024-01-02</span></div>
			<div class="panel-block"><strong>時長:</strong><span class="value">120分鐘</span></div>
			<div class="panel-block"><strong>導演:</strong><span class="value"><a>Director Name</a></span></div>
			<div class="panel-block"><strong>片商:</strong><span class="value"><a>Maker Name</a></span></div>
			<div class="panel-block"><strong>發行:</strong><span class="value"><a>Label Name</a></span></div>
			<div class="panel-block"><strong>系列:</strong><span class="value"><a>Series Name</a></span></div>
			<div class="panel-block"><strong>演員:</strong><span class="value"><a>Actress One</a><a>Actress Two</a></span></div>
			<div class="panel-block"><strong>類別:</strong><span class="value"><a>Drama</a><a>Schoolgirl</a></span></div>
			<div class="panel-block"><strong>評分:</strong><span class="value">4.1分 (123人評價)</span></div>
		</div>
		<span itemprop="description">This is a test description.</span>
		<div class="tile-images preview-images">
			<a href="//img.example.com/shot1.jpg"><img src="//img.example.com/thumb1.jpg" /></a>
			<a href="https://img.example.com/shot2.jpg"><img src="https://img.example.com/thumb2.jpg" /></a>
		</div>
		<video id="preview-video"><source src="//video.example.com/trailer.mp4" /></video>
	</body>
</html>
`

	client := resty.New()
	client.SetTransport(&staticRoundTripper{
		responses: map[string]string{
			"https://javdb.test/search?q=IPX-123&f=all": searchHTML,
			"https://javdb.test/v/abc123":               detailHTML,
		},
	})

	scraper := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      client,
			Enabled:     true,
			BaseURL:     "https://javdb.test",
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
	}

	result, err := scraper.Search(context.Background(), "IPX-123")
	require.NoError(t, err)
	require.NotNil(t, result)

	assert.Equal(t, "javdb", result.Source)
	assert.Equal(t, "IPX-123", result.ID)
	assert.Equal(t, "IPX-123", result.ContentID)
	assert.Equal(t, "Test Movie Title", result.Title)
	assert.Equal(t, "This is a test description.", result.Description)
	assert.Equal(t, 120, result.Runtime)
	assert.Equal(t, "Director Name", result.Director)
	assert.Equal(t, "Maker Name", result.Maker)
	assert.Equal(t, "Label Name", result.Label)
	assert.Equal(t, "Series Name", result.Series)
	assert.Equal(t, "https://img.example.com/cover.jpg", result.CoverURL)
	assert.True(t, result.ShouldCropPoster, "cover reused as poster must flag for cropping")
	assert.Equal(t, "https://video.example.com/trailer.mp4", result.TrailerURL)
	assert.Len(t, result.ScreenshotURL, 2)
	assert.Len(t, result.Genres, 2)
	assert.Len(t, result.Actresses, 2)
	assert.Zero(t, result.Actresses[0].DMMID)
	assert.Zero(t, result.Actresses[1].DMMID)
	require.NotNil(t, result.ReleaseDate)
	assert.Equal(t, "2024-01-02", result.ReleaseDate.Format("2006-01-02"))
	require.NotNil(t, result.Rating)
	assert.InDelta(t, 8.2, result.Rating.Score, 0.001)
	assert.Equal(t, 123, result.Rating.Votes)
}

func TestSearch_Success_EnglishLabels(t *testing.T) {
	searchHTML := `
<html>
	<body>
		<div class="movie-list">
			<div class="item">
				<a href="/v/live123">
					<div class="video-title"><strong>SSNI-344</strong> Sample Title</div>
				</a>
			</div>
		</div>
	</body>
</html>
`
	detailHTML := `
<html>
	<body>
		<h2 class="title is-4"><strong>SSNI-344</strong> Sample Title</h2>
		<div class="column-video-cover"><img class="video-cover" src="https://img.example.com/cover.jpg" /></div>
		<nav class="panel movie-panel-info">
			<div class="panel-block"><strong>ID:</strong><span class="value"><a href="/video_codes/SSNI">SSNI</a>-344</span></div>
			<div class="panel-block"><strong>Released Date:</strong><span class="value">2018-11-19</span></div>
			<div class="panel-block"><strong>Duration:</strong><span class="value">150 minute(s)</span></div>
			<div class="panel-block"><strong>Maker:</strong><span class="value"><a>Maker Name</a></span></div>
			<div class="panel-block"><strong>Publisher:</strong><span class="value"><a>Publisher Name</a></span></div>
			<div class="panel-block"><strong>Tags:</strong><span class="value"><a>Big Tits</a><a>Rape</a></span></div>
			<div class="panel-block"><strong>Actor(s):</strong><span class="value"><a>Actress One</a></span></div>
		</nav>
	</body>
</html>
`

	client := resty.New()
	client.SetTransport(&staticRoundTripper{
		responses: map[string]string{
			"https://javdb.test/search?q=SSNI-344&f=all": searchHTML,
			"https://javdb.test/v/live123":               detailHTML,
		},
	})

	scraper := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      client,
			Enabled:     true,
			BaseURL:     "https://javdb.test",
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
	}

	result, err := scraper.Search(context.Background(), "SSNI-344")
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, "SSNI-344", result.ID)
	assert.Equal(t, 150, result.Runtime)
	assert.Equal(t, "Publisher Name", result.Label)
	assert.Equal(t, "Maker Name", result.Maker)
	assert.Equal(t, []string{"Big Tits", "Rape"}, result.Genres)
	assert.Len(t, result.Actresses, 1)
	assert.Zero(t, result.Actresses[0].DMMID)
}

func TestSearch_ActorNAIsIgnored(t *testing.T) {
	searchHTML := `
<html>
	<body>
		<div class="movie-list">
			<div class="item">
				<a href="/v/naact">
					<div class="video-title"><strong>GPTPJ-018</strong> Sample Title</div>
				</a>
			</div>
		</div>
	</body>
</html>
`
	detailHTML := `
<html>
	<body>
		<h2 class="title is-4"><strong>GPTPJ-018</strong> Sample Title</h2>
		<div class="movie-panel-info">
			<div class="panel-block"><strong>ID:</strong><span class="value">GPTPJ-018</span></div>
			<div class="panel-block"><strong>Actor(s):</strong><span class="value">N/A</span></div>
		</div>
	</body>
</html>
`

	client := resty.New()
	client.SetTransport(&staticRoundTripper{
		responses: map[string]string{
			"https://javdb.test/search?q=GPTPJ-018&f=all": searchHTML,
			"https://javdb.test/v/naact":                  detailHTML,
		},
	})

	scraper := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      client,
			Enabled:     true,
			BaseURL:     "https://javdb.test",
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
	}

	result, err := scraper.Search(context.Background(), "GPTPJ-018")
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Len(t, result.Actresses, 0)
}

func TestSearch_ScreenshotSkipsLoginLink(t *testing.T) {
	searchHTML := `
<html><body><div class="movie-list"><div class="item"><a href="/v/img123"><div class="video-title"><strong>ABC-123</strong> Movie</div></a></div></div></body></html>
`
	detailHTML := `
<html>
	<body>
		<h2 class="title is-4"><strong>ABC-123</strong> Movie</h2>
		<div class="movie-panel-info">
			<div class="panel-block"><strong>ID:</strong><span class="value">ABC-123</span></div>
		</div>
		<div class="tile-images preview-images">
			<a class="preview-video-container" href="/login"><img src="https://img.example.com/trailer-thumb.jpg" /></a>
			<a class="tile-item" href="https://img.example.com/shot1.jpg"><img src="https://img.example.com/thumb1.jpg" /></a>
		</div>
	</body>
</html>
`

	client := resty.New()
	client.SetTransport(&staticRoundTripper{
		responses: map[string]string{
			"https://javdb.test/search?q=ABC-123&f=all": searchHTML,
			"https://javdb.test/v/img123":               detailHTML,
		},
	})

	scraper := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      client,
			Enabled:     true,
			BaseURL:     "https://javdb.test",
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
	}

	result, err := scraper.Search(context.Background(), "ABC-123")
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, result.ScreenshotURL, 1)
	assert.Equal(t, "https://img.example.com/shot1.jpg", result.ScreenshotURL[0])
}

func TestSearch_PrefersExactIDOverVariant(t *testing.T) {
	searchHTML := `
<html>
	<body>
		<div class="movie-list">
			<div class="item">
				<a href="/v/variant">
					<div class="video-title"><strong>ABP-880A</strong> Variant Title</div>
					<div class="uid">ABP-880A</div>
				</a>
			</div>
			<div class="item">
				<a href="/v/exact">
					<div class="video-title"><strong>ABP-880</strong> Exact Title</div>
					<div class="uid">ABP-880</div>
				</a>
			</div>
		</div>
	</body>
</html>
`
	variantDetailHTML := `
<html>
	<body>
		<h2 class="title is-4"><strong>ABP-880A</strong> Variant Title</h2>
		<div class="movie-panel-info">
			<div class="panel-block"><strong>演員:</strong><span class="value"><a>Wrong Actress 1</a><a>Wrong Actress 2</a></span></div>
		</div>
	</body>
</html>
`
	exactDetailHTML := `
<html>
	<body>
		<h2 class="title is-4"><strong>ABP-880</strong> Exact Title</h2>
		<div class="movie-panel-info">
			<div class="panel-block"><strong>演員:</strong><span class="value"><a>Correct Actress</a></span></div>
		</div>
	</body>
</html>
`

	client := resty.New()
	client.SetTransport(&staticRoundTripper{
		responses: map[string]string{
			"https://javdb.test/search?q=ABP-880&f=all": searchHTML,
			"https://javdb.test/v/variant":              variantDetailHTML,
			"https://javdb.test/v/exact":                exactDetailHTML,
		},
	})

	scraper := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      client,
			Enabled:     true,
			BaseURL:     "https://javdb.test",
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
	}

	result, err := scraper.Search(context.Background(), "ABP-880")
	require.NoError(t, err)
	require.NotNil(t, result)

	assert.Equal(t, "ABP-880", result.ID)
	assert.Equal(t, "Exact Title", result.Title)
	require.Len(t, result.Actresses, 1)
	assert.Equal(t, "Correct Actress", result.Actresses[0].JapaneseName)
}

func TestSearch_FiltersMaleActorsFromActresses(t *testing.T) {
	searchHTML := `
<html>
	<body>
		<div class="movie-list">
			<div class="item">
				<a href="/v/mixcast">
					<div class="video-title"><strong>ABP-880</strong> Mix Cast</div>
					<div class="uid">ABP-880</div>
				</a>
			</div>
		</div>
	</body>
</html>
`
	detailHTML := `
<html>
	<body>
		<h2 class="title is-4"><strong>ABP-880</strong> Mix Cast</h2>
		<div class="movie-panel-info">
			<div class="panel-block">
				<strong>Actor(s):</strong>
				<span class="value">
					<span><a title="female">Correct Actress</a> ♀</span>
					<span><a title="male">Wrong Male 1</a> ♂</span>
					<span><a class="gender-male">Wrong Male 2</a></span>
				</span>
			</div>
		</div>
	</body>
</html>
`

	client := resty.New()
	client.SetTransport(&staticRoundTripper{
		responses: map[string]string{
			"https://javdb.test/search?q=ABP-880&f=all": searchHTML,
			"https://javdb.test/v/mixcast":              detailHTML,
		},
	})

	scraper := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      client,
			Enabled:     true,
			BaseURL:     "https://javdb.test",
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
	}

	result, err := scraper.Search(context.Background(), "ABP-880")
	require.NoError(t, err)
	require.NotNil(t, result)

	require.Len(t, result.Actresses, 1)
	assert.Equal(t, "Correct Actress", result.Actresses[0].JapaneseName)
}

func TestSearch_ExtractsActressAvatarFromActorLink(t *testing.T) {
	searchHTML := `
<html>
	<body>
		<div class="movie-list">
			<div class="item">
				<a href="/v/avatartest">
					<div class="video-title"><strong>IPX-123</strong> Avatar Test</div>
					<div class="uid">IPX-123</div>
				</a>
			</div>
		</div>
	</body>
</html>
`
	detailHTML := `
<html>
	<body>
		<h2 class="title is-4"><strong>IPX-123</strong> Avatar Test</h2>
		<div class="movie-panel-info">
			<div class="panel-block"><strong>演員:</strong><span class="value">
				<a href="/actors/A5yq">葵つかさ</a><strong class="symbol female">♀</strong>&nbsp;
				<a href="/actors/AGR0">乙白さやか</a><strong class="symbol female">♀</strong>&nbsp;
				<a href="/actors/8VNb9">平田司</a><strong class="symbol male">♂</strong>&nbsp;
			</span></div>
		</div>
	</body>
</html>
`

	client := resty.New()
	client.SetTransport(&staticRoundTripper{
		responses: map[string]string{
			"https://javdb.test/search?q=IPX-123&f=all": searchHTML,
			"https://javdb.test/v/avatartest":           detailHTML,
		},
	})

	scraper := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      client,
			Enabled:     true,
			BaseURL:     "https://javdb.test",
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
	}

	result, err := scraper.Search(context.Background(), "IPX-123")
	require.NoError(t, err)
	require.NotNil(t, result)

	require.Len(t, result.Actresses, 2)
	assert.Equal(t, "葵つかさ", result.Actresses[0].JapaneseName)
	assert.Equal(t, "https://c0.jdbstatic.com/avatars/a5/A5yq.jpg", result.Actresses[0].ThumbURL)
	assert.Equal(t, "乙白さやか", result.Actresses[1].JapaneseName)
	assert.Equal(t, "https://c0.jdbstatic.com/avatars/ag/AGR0.jpg", result.Actresses[1].ThumbURL)
}

func TestJavdbActorAvatarURL(t *testing.T) {
	testCases := []struct {
		name    string
		actorID string
		want    string
	}{
		{"standard", "A5yq", "https://c0.jdbstatic.com/avatars/a5/A5yq.jpg"},
		{"uppercase-prefix-lowercased", "AGR0", "https://c0.jdbstatic.com/avatars/ag/AGR0.jpg"},
		{"numeric-prefix", "8VNb9", "https://c0.jdbstatic.com/avatars/8v/8VNb9.jpg"},
		{"too-short", "A", ""},
		{"empty", "", ""},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, javdbActorAvatarURL(tc.actorID))
		})
	}
}

func TestJavdbActorIDFromLink(t *testing.T) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(`
		<a href="/actors/A5yq">name</a>
		<a href="/actors/AGR0?f=all">name</a>
		<a href="/tags/foo">tag</a>
		<a>no href</a>
	`))
	require.NoError(t, err)

	tests := []struct {
		selector string
		want     string
	}{
		{"a[href='/actors/A5yq']", "A5yq"},
		{"a[href='/actors/AGR0?f=all']", "AGR0"},
		{"a[href='/tags/foo']", ""},
		{"a:last-child", ""},
	}
	for _, tt := range tests {
		t.Run(tt.selector, func(t *testing.T) {
			got := javdbActorIDFromLink(doc.Find(tt.selector).First())
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestSearch_PrefersFemaleActressRowOverGenericCast(t *testing.T) {
	searchHTML := `
<html>
	<body>
		<div class="movie-list">
			<div class="item">
				<a href="/v/femalefirst">
					<div class="video-title"><strong>ABP-880</strong> Mix Cast</div>
					<div class="uid">ABP-880</div>
				</a>
			</div>
		</div>
	</body>
</html>
`
	detailHTML := `
<html>
	<body>
		<h2 class="title is-4"><strong>ABP-880</strong> Mix Cast</h2>
		<div class="movie-panel-info">
			<div class="panel-block"><strong>女優:</strong><span class="value"><a>河合あすな</a></span></div>
			<div class="panel-block"><strong>演員:</strong><span class="value"><a>タツ</a><a>小田切ジュン</a><a>石川サダフミ</a><a>河合あすな</a></span></div>
		</div>
	</body>
</html>
`

	client := resty.New()
	client.SetTransport(&staticRoundTripper{
		responses: map[string]string{
			"https://javdb.test/search?q=ABP-880&f=all": searchHTML,
			"https://javdb.test/v/femalefirst":          detailHTML,
		},
	})

	scraper := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      client,
			Enabled:     true,
			BaseURL:     "https://javdb.test",
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
	}

	result, err := scraper.Search(context.Background(), "ABP-880")
	require.NoError(t, err)
	require.NotNil(t, result)

	require.Len(t, result.Actresses, 1)
	assert.Equal(t, "河合あすな", result.Actresses[0].JapaneseName)
}

func TestSearch_UsesSymbolGenderMarkersForCast(t *testing.T) {
	searchHTML := `
<html>
	<body>
		<div class="movie-list">
			<div class="item">
				<a href="/v/symbolcast">
					<div class="video-title"><strong>ABP-880</strong> Symbol Cast</div>
					<div class="uid">ABP-880</div>
				</a>
			</div>
		</div>
	</body>
</html>
`
	detailHTML := `
<html>
	<body>
		<h2 class="title is-4"><strong>ABP-880</strong> Symbol Cast</h2>
		<div class="movie-panel-info">
			<div class="panel-block">
				<strong>演員:</strong>
				<span class="value">
					<a>タツ</a><strong class="symbol male">♂</strong>
					<a>小田切ジュン</a><strong class="symbol male">♂</strong>
					<a>石川サダフミ</a><strong class="symbol male">♂</strong>
					<a>河合あすな</a><strong class="symbol female">♀</strong>
				</span>
			</div>
		</div>
	</body>
</html>
`

	client := resty.New()
	client.SetTransport(&staticRoundTripper{
		responses: map[string]string{
			"https://javdb.test/search?q=ABP-880&f=all": searchHTML,
			"https://javdb.test/v/symbolcast":           detailHTML,
		},
	})

	scraper := &scraper{
		BaseScraper: scraperutil.BaseScraper{
			Client:      client,
			Enabled:     true,
			BaseURL:     "https://javdb.test",
			RateLimiter: ratelimit.NewLimiter(0),
			Settings:    models.ScraperSettings{Enabled: true},
		},
	}

	result, err := scraper.Search(context.Background(), "ABP-880")
	require.NoError(t, err)
	require.NotNil(t, result)

	require.Len(t, result.Actresses, 1)
	assert.Equal(t, "河合あすな", result.Actresses[0].JapaneseName)
}
