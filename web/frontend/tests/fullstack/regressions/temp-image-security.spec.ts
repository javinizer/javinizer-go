import { expect, test } from '@playwright/test';
import { BACKEND_BASE, loginAgainstRealBackend } from '../helpers';

const cases = [
	[
		'GET /temp/posters/:jobId/:filename rejects path traversal in jobId',
		'/api/v1/temp/posters/../poster.jpg',
		404,
	],
	[
		'GET /temp/posters/:jobId/:filename rejects path traversal in filename',
		'/api/v1/temp/posters/validjob/..%2Fetc%2Fpasswd',
		404,
	],
	[
		'GET /temp/posters/:jobId/:filename rejects non-.jpg extensions',
		'/api/v1/temp/posters/validjob/poster.png',
		404,
	],
	['GET /posters/:filename rejects path traversal', '/api/v1/posters/..%2Fsecret.jpg', 404],
	['GET /posters/:filename rejects non-.jpg extensions', '/api/v1/posters/poster.txt', 404],
	['GET /temp/image without a url param returns 400', '/api/v1/temp/image', 400, 'url'],
	[
		'GET /temp/image with a non-http(s) scheme returns 400',
		'/api/v1/temp/image?url=file:///etc/passwd',
		400,
	],
	['GET /temp/image with a malformed URL returns 400', '/api/v1/temp/image?url=not-a-url', 400],
	[
		'GET /temp/image with a localhost URL is rejected by SSRF guard (403)',
		'/api/v1/temp/image?url=http://127.0.0.1:18080/api/v1/health',
		403,
	],
] as const;

test.describe('Temp image API: security guards reject path traversal + invalid URLs', () => {
	for (const [name, path, status, errorSubstring] of cases) {
		test(name, async ({ request }) => {
			await loginAgainstRealBackend(request);
			const resp = await request.get(`${BACKEND_BASE}${path}`);
			expect(resp.status()).toBe(status);
			if (errorSubstring) expect((await resp.json()).error).toContain(errorSubstring);
		});
	}
});
