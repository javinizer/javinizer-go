package challengedetect

import "testing"

func TestIsCloudflareChallengePage(t *testing.T) {
	tests := []struct {
		name string
		body string
		want bool
	}{
		{
			name: "empty body",
			body: "",
			want: false,
		},
		{
			name: "whitespace only",
			body: "   \n\t  ",
			want: false,
		},
		{
			name: "normal page without cloudflare markers",
			body: `<html><head><title>ATID-712 | JavDB</title></head><body><h1>ATID-712</h1></body></html>`,
			want: false,
		},
		{
			name: "real javdb search page with insights beacon cdn-cgi and captcha",
			body: `<!DOCTYPE html><html><head><title>ATID-712 搜尋結果 | JavDB 成人影片數據庫</title></head><body>` +
				`<div class="movie-list"><div class="item"><a href="/v/abc123"><strong>ATID-712</strong></a></div></div>` +
				`<a href="/cdn-cgi/l/email-protection">support</a>` +
				`<div class="modal"><input name="captcha" placeholder="Enter captcha"></div>` +
				`<script defer src="https://static.cloudflareinsights.com/beacon.min.js" data-cf-beacon='{"token":"abc"}'></script>` +
				`</body></html>`,
			want: false,
		},
		{
			name: "normal page with cloudflare jsd invisible script turnstile captcha and cf-ray",
			body: `<!DOCTYPE html><html><head><title>EYAN-172 Detail | JavDB</title></head><body>` +
				`<form><div class="cf-turnstile" data-sitekey="0x123"></div><input name="captcha"></form>` +
				`<span data-debug="cf-ray:12345">ok</span>` +
				`<script src="https://challenges.cloudflare.com/turnstile/v0/api.js"></script>` +
				`<script>_cpo.src='/cdn-cgi/challenge-platform/scripts/invisible.js';</script>` +
				`<script src="/cdn-cgi/challenge-platform/scripts/jsd/main.js"></script>` +
				`</body></html>`,
			want: false,
		},
		{
			name: "normal page with movie title containing just a moment and body containing attention required",
			body: `<html><head><title>IPX-123 Just a moment | JavDB</title></head><body>` +
				`<p>Attention required: please check subtitles. Just a moment before playback.</p>` +
				`<script src="https://static.cloudflareinsights.com/beacon.min.js"></script>` +
				`<a href="/cdn-cgi/l/email-protection">contact</a>` +
				`</body></html>`,
			want: false,
		},
		{
			name: "non-cloudflare spa with just a moment title",
			body: `<html><head><title>Just a moment...</title></head><body><div id="app">Loading dashboard...</div></body></html>`,
			want: false,
		},
		{
			name: "non-cloudflare access denied title",
			body: `<html><head><title>Access denied | Example App</title></head><body><p>Forbidden</p></body></html>`,
			want: false,
		},
		{
			name: "cloudflare docs title without challenge prefix",
			body: `<html><head><title>Cloudflare Docs - Getting Started</title></head><body><p>Guide</p></body></html>`,
			want: false,
		},
		{
			name: "malformed title tag and titlebar tag",
			body: `<html><head><titlebar>Just a moment...</titlebar><title` + ``,
			want: false,
		},
		{
			name: "unclosed title opening tag",
			body: `<html><head><title lang="en"`,
			want: false,
		},
		{
			name: "missing closing title tag",
			body: `<html><head><title>Just a moment...`,
			want: false,
		},
		{
			name: "cf-error-details without cloudflare or ray id",
			body: `<div id="cf-error-details">Contact form error</div>`,
			want: false,
		},
		{
			name: "cloudflare ray id without block text",
			body: `<footer>Cloudflare Ray ID: 8a1b2c3d4e5f6789</footer>`,
			want: false,
		},
		{
			name: "high confidence orchestrate chl_page h/b",
			body: `<html><body><script src="/cdn-cgi/challenge-platform/h/b/orchestrate/chl_page/v1?ray=abc"></script></body></html>`,
			want: true,
		},
		{
			name: "high confidence orchestrate chl_page h/g after benign jsd script",
			body: `<html><body><script src="/cdn-cgi/challenge-platform/scripts/jsd/main.js"></script>` +
				`<script src="/cdn-cgi/challenge-platform/h/g/orchestrate/chl_page/v1?ray=abc"></script></body></html>`,
			want: true,
		},
		{
			name: "high confidence orchestrate chl_hr without trailing delimiter",
			body: `/cdn-cgi/challenge-platform/h/b/orchestrate/chl_hr/v1`,
			want: true,
		},
		{
			name: "high confidence orchestrate jsch",
			body: `<script src="/cdn-cgi/challenge-platform/h/g/orchestrate/jsch/v1"></script>`,
			want: true,
		},
		{
			name: "high confidence orchestrate managed",
			body: `<script src="/cdn-cgi/challenge-platform/h/b/orchestrate/managed/v1"></script>`,
			want: true,
		},
		{
			name: "high confidence localized managed challenge with cf_chl_",
			body: `<!DOCTYPE html><html lang="zh-CN"><head><title>请稍候…</title></head><body>` +
				`<script>window._cf_chl_opt={cvId:'3',cZone:'javdb.com'};</script></body></html>`,
			want: true,
		},
		{
			name: "high confidence cf-browser-verification",
			body: `<html><body><div class="cf-browser-verification"></div></body></html>`,
			want: true,
		},
		{
			name: "high confidence cf-challenge",
			body: `<html><body><div id="cf-challenge-running"></div></body></html>`,
			want: true,
		},
		{
			name: "high confidence cf-please-wait",
			body: `<html><body><div id="cf-please-wait"></div></body></html>`,
			want: true,
		},
		{
			name: "high confidence cf-captcha-container",
			body: `<html><body><div class="cf-captcha-container"></div></body></html>`,
			want: true,
		},
		{
			name: "high confidence chk_jschl",
			body: `<html><body><form action="/cdn-cgi/l/chk_jschl"></form></body></html>`,
			want: true,
		},
		{
			name: "high confidence checking your browser",
			body: `<html><title>Just a moment...</title><body>Checking your browser before accessing example.com</body></html>`,
			want: true,
		},
		{
			name: "high confidence enable javascript and cookies",
			body: `<html><body><noscript>Enable JavaScript and cookies to continue</noscript></body></html>`,
			want: true,
		},
		{
			name: "high confidence ddos protection by cloudflare",
			body: `<html><body>DDoS protection by Cloudflare</body></html>`,
			want: true,
		},
		{
			name: "just a moment title with challenge-platform corroboration",
			body: `<html><head><title>Just a moment...</title><script>challenge-platform</script></head><body>Please enable JavaScript</body></html>`,
			want: true,
		},
		{
			name: "just a moment title with attributes whitespace and ellipsis",
			body: `<html><head><titlebar>ignored</titlebar><title dir="ltr">  Just   a   moment…  </title></head><body><div id="turnstile-wrapper"></div></body></html>`,
			want: true,
		},
		{
			name: "attention required cloudflare title",
			body: `<html><head><title>Attention Required! | Cloudflare</title></head><body><h1>Sorry, you have been blocked</h1></body></html>`,
			want: true,
		},
		{
			name: "attention required exact title with ray id",
			body: `<html><head><title>Attention Required!</title></head><body><p>Ray ID: 1234567890abcdef</p></body></html>`,
			want: true,
		},
		{
			name: "access denied cloudflare title",
			body: `<html><head><title>Access denied | javdb.com used Cloudflare to restrict access</title></head><body><p>Error 1020</p></body></html>`,
			want: true,
		},
		{
			name: "please wait cloudflare title",
			body: `<html><head><title>Please Wait... | Cloudflare</title></head><body><p>Redirecting</p></body></html>`,
			want: true,
		},
		{
			name: "one more step title with captcha",
			body: `<html><head><title>One more step</title></head><body><p>Complete captcha</p></body></html>`,
			want: true,
		},
		{
			name: "one more step cloudflare title",
			body: `<html><head><title>One more step | Cloudflare</title></head><body><p>Verify</p></body></html>`,
			want: true,
		},
		{
			name: "titleless waf block with cf-error-details and ray id",
			body: `<div id="cf-wrapper"><div id="cf-error-details"><h1>Error 1020</h1><p>Ray ID: 8a1b2c3d4e5f6789</p></div></div>`,
			want: true,
		},
		{
			name: "titleless waf block with cloudflare ray id and blocked message",
			body: `<div><h1>Sorry, you have been blocked</h1><p>You are unable to access javdb.com</p><p>Cloudflare Ray ID: <strong>8a1b2c3d4e5f6789</strong></p></div>`,
			want: true,
		},
		{
			name: "titleless rate limit block with cloudflare ray id",
			body: `<div><p>You are being rate limited</p><p>Cloudflare Ray ID: 8a1b2c3d4e5f6789</p></div>`,
			want: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := IsCloudflareChallengePage(tc.body)
			if got != tc.want {
				t.Fatalf("IsCloudflareChallengePage() = %v, want %v", got, tc.want)
			}
		})
	}
}
