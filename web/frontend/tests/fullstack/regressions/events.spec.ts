import { expect, test } from '@playwright/test';
import {
	BACKEND_BASE,
	DEFAULT_INPUT_DIR,
	DEFAULT_OUTPUT_DIR,
	loginAgainstRealBackend,
	submitOrganize,
	submitScrape,
	waitForJobCompletion,
} from '../helpers';

const fetchEvents = async (request: Parameters<typeof submitScrape>[0], query: string) => {
	const resp = await request.get(`${BACKEND_BASE}/api/v1/events?${query}`);
	expect(resp.ok()).toBeTruthy();
	const body = await resp.json();
	return Array.isArray(body) ? body : (body.events ?? []);
};

test.describe('/events: real EventRepository.List surfaces emitted system + scrape events', () => {
	test('GET /events returns at least the server-initialization system event', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const events = await fetchEvents(request, 'limit=50');
		expect(events.length).toBeGreaterThan(0);
		expect(
			events.find(
				(e: { source?: string; source_type?: string; message?: string }) =>
					(e.source === 'server' || e.source_type === 'server') &&
					(e.message ?? '').toLowerCase().includes('initialized'),
			),
		).toBeTruthy();
	});

	test('after a real scrape + organize, /events contains entries referencing the operation', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const jobId = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		await waitForJobCompletion(request, jobId);
		await submitOrganize(request, jobId, `${DEFAULT_OUTPUT_DIR}/events-${Date.now()}`);
		await waitForJobCompletion(request, jobId, { timeoutMs: 30_000 });
		const events = await fetchEvents(request, 'limit=100');
		expect(
			events.filter((e: { message?: string }) => (e.message ?? '').includes('GOOD-001')).length,
		).toBeGreaterThan(0);
	});

	test('GET /events?limit=1 returns at most 1 entry + respects offset', async ({ request }) => {
		await loginAgainstRealBackend(request);
		const [p1, p2] = [
			await fetchEvents(request, 'limit=1&offset=0'),
			await fetchEvents(request, 'limit=1&offset=1'),
		];
		expect(p1).toHaveLength(1);
		expect(p2).toHaveLength(1);
		const id1 = p1[0]?.id ?? p1[0]?.event_id,
			id2 = p2[0]?.id ?? p2[0]?.event_id;
		if (id1 && id2) expect(id2).not.toBe(id1);
	});
});
