import { test, expect, type APIRequestContext } from '@playwright/test';
import { BACKEND_BASE, loginAgainstRealBackend } from '../helpers';

test.describe('Temp image API: security guards reject path traversal + invalid URLs', () => {
	test('GET /temp/posters/:jobId/:filename rejects path traversal in jobId', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const resp = await request.get(`${BACKEND_BASE}/api/v1/temp/posters/../poster.jpg`);
		expect(resp.status(), 'jobId=".." must be rejected (404, not 200/500)').toBe(404);
	});

	test('GET /temp/posters/:jobId/:filename rejects path traversal in filename', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const resp = await request.get(
			`${BACKEND_BASE}/api/v1/temp/posters/validjob/..%2Fetc%2Fpasswd`,
		);
		expect(resp.status(), 'filename with path separators must be rejected').toBe(404);
	});

	test('GET /temp/posters/:jobId/:filename rejects non-.jpg extensions', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const resp = await request.get(`${BACKEND_BASE}/api/v1/temp/posters/validjob/poster.png`);
		expect(resp.status(), 'non-.jpg extensions must be rejected').toBe(404);
	});

	test('GET /posters/:filename rejects path traversal', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const resp = await request.get(`${BACKEND_BASE}/api/v1/posters/..%2Fsecret.jpg`);
		expect(resp.status(), 'path traversal in /posters/:filename must be rejected').toBe(404);
	});

	test('GET /posters/:filename rejects non-.jpg extensions', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const resp = await request.get(`${BACKEND_BASE}/api/v1/posters/poster.txt`);
		expect(resp.status(), 'non-.jpg extensions in /posters must be rejected').toBe(404);
	});

	test('GET /temp/image without a url param returns 400', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const resp = await request.get(`${BACKEND_BASE}/api/v1/temp/image`);
		expect(resp.status(), 'missing url param must 400').toBe(400);
		const body = await resp.json();
		expect(body.error, 'the 400 must explain the required param').toContain('url');
	});

	test('GET /temp/image with a non-http(s) scheme returns 400', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const resp = await request.get(`${BACKEND_BASE}/api/v1/temp/image?url=file:///etc/passwd`);
		expect(resp.status(), 'non-http(s) schemes must 400').toBe(400);
	});

	test('GET /temp/image with a malformed URL returns 400', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const resp = await request.get(`${BACKEND_BASE}/api/v1/temp/image?url=not-a-url`);
		expect(resp.status(), 'malformed URLs must 400').toBe(400);
	});

	test('GET /temp/image with a localhost URL is rejected by SSRF guard (403)', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const resp = await request.get(
			`${BACKEND_BASE}/api/v1/temp/image?url=http://127.0.0.1:18080/api/v1/health`,
		);
		expect(resp.status(), 'localhost URLs must be rejected by the SSRF guard').toBe(403);
	});
});
