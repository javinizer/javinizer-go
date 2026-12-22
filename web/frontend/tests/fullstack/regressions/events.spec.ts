import { test, expect, type APIRequestContext } from '@playwright/test';

import {
	BACKEND_BASE,
	loginAgainstRealBackend,
	submitScrape,
	submitOrganize,
	waitForJobCompletion,
	DEFAULT_INPUT_DIR,
	DEFAULT_OUTPUT_DIR,
} from '../helpers';

test.describe('/events: real EventRepository.List surfaces emitted system + scrape events', () => {
	test('GET /events returns at least the server-initialization system event', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const resp = await request.get(`${BACKEND_BASE}/api/v1/events?limit=50`);
		expect(resp.ok()).toBeTruthy();
		const body = await resp.json();
		const events = Array.isArray(body) ? body : (body.events ?? []);
		expect(
			Array.isArray(events),
			'/events response must be / contain an events array',
		).toBeTruthy();
		expect(events.length, '/events must contain at least the server-init event').toBeGreaterThan(0);

		const serverInit = events.find(
			(e: { source?: string; source_type?: string; message?: string }) =>
				(e.source === 'server' || e.source_type === 'server') &&
				(e.message ?? '').toLowerCase().includes('initialized'),
		);
		expect(serverInit, '/events must include the server-initialization system event').toBeTruthy();
	});

	test('after a real scrape + organize, /events contains entries referencing the operation', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		await waitForJobCompletion(request, job_id);
		await submitOrganize(request, job_id, `${DEFAULT_OUTPUT_DIR}/events-${Date.now()}`);
		await waitForJobCompletion(request, job_id, { timeoutMs: 30_000 });

		const resp = await request.get(`${BACKEND_BASE}/api/v1/events?limit=100`);
		expect(resp.ok()).toBeTruthy();
		const body = await resp.json();
		const events = Array.isArray(body) ? body : (body.events ?? []);

		const matchingEvents = events.filter((e: { message?: string }) =>
			(e.message ?? '').includes('GOOD-001'),
		);
		expect(
			matchingEvents.length,
			'/events must contain at least one entry referencing the scraped MovieID',
		).toBeGreaterThan(0);
	});

	test('GET /events?limit=1 returns at most 1 entry + respects offset', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const page1 = await request.get(`${BACKEND_BASE}/api/v1/events?limit=1&offset=0`);
		expect(page1.ok()).toBeTruthy();
		const page1Body = await page1.json();
		const page1Events = Array.isArray(page1Body) ? page1Body : (page1Body.events ?? []);
		expect(page1Events, 'limit=1 must return at most 1 event').toHaveLength(1);

		const page2 = await request.get(`${BACKEND_BASE}/api/v1/events?limit=1&offset=1`);
		expect(page2.ok()).toBeTruthy();
		const page2Body = await page2.json();
		const page2Events = Array.isArray(page2Body) ? page2Body : (page2Body.events ?? []);
		expect(page2Events, 'offset=1 must return the next event').toHaveLength(1);

		const e1Id = page1Events[0]?.id ?? page1Events[0]?.event_id;
		const e2Id = page2Events[0]?.id ?? page2Events[0]?.event_id;
		if (e1Id && e2Id) {
			expect(e2Id, 'page 2 must return a different event than page 1').not.toBe(e1Id);
		}
	});
});
