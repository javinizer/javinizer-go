import { expect, test, type APIRequestContext } from '@playwright/test';
import {
	BACKEND_BASE,
	DEFAULT_INPUT_DIR,
	loginAgainstRealBackend,
	seedInputFiles,
	submitOrganize,
	submitScrape,
	waitForJobCompletion,
} from '../helpers';

interface HistoryList {
	records: Array<Record<string, unknown>>;
	total: number;
	limit: number;
	offset: number;
}
interface HistoryStats {
	total: number;
	success: number;
	failed: number;
	reverted: number;
	by_operation: Record<'scrape' | 'organize' | 'download' | 'nfo', number>;
}

const qs = (params: Record<string, string | number> = {}) => {
	const entries = Object.entries(params);
	return entries.length ? `?${new URLSearchParams(entries.map(([k, v]) => [k, String(v)]))}` : '';
};
async function getHistory(
	api: APIRequestContext,
	params?: Record<string, string | number>,
): Promise<HistoryList> {
	const resp = await api.get(`${BACKEND_BASE}/api/v1/history${qs(params)}`);
	expect(resp.ok()).toBeTruthy();
	return (await resp.json()) as HistoryList;
}
async function deleteHistoryBulk(api: APIRequestContext, params: Record<string, string | number>) {
	return api.delete(`${BACKEND_BASE}/api/v1/history${qs(params)}`);
}

test.describe('History API: real contract against the e2emock backend', () => {
	test('GET /history returns the well-formed empty-state response', async ({ request }) => {
		await loginAgainstRealBackend(request);
		for (const rec of (await getHistory(request, { limit: 1000 })).records)
			await request.delete(`${BACKEND_BASE}/api/v1/history/${rec.id}`);
		expect(await getHistory(request, { limit: 10, offset: 0 })).toMatchObject({
			records: [],
			total: 0,
			limit: 10,
			offset: 0,
		});
	});

	test('GET /history respects limit + offset pagination params', async ({ request }) => {
		await loginAgainstRealBackend(request);
		expect(await getHistory(request, { limit: 5, offset: 3 })).toMatchObject({
			limit: 5,
			offset: 3,
			records: [],
		});
	});

	test('GET /history accepts operation + status + movie_id filters without 500', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		for (const params of [
			{ operation: 'scrape' },
			{ operation: 'organize' },
			{ status: 'success' },
			{ status: 'failed' },
			{ status: 'reverted' },
			{ movie_id: 'NONEXISTENT-999' },
		] as Record<string, string>[])
			expect(await getHistory(request, params)).toMatchObject({ records: [], total: 0 });
	});

	test('GET /history/stats returns the well-formed zero-stats shape', async ({ request }) => {
		await loginAgainstRealBackend(request);
		const resp = await request.get(`${BACKEND_BASE}/api/v1/history/stats`);
		expect(resp.ok()).toBeTruthy();
		const stats = (await resp.json()) as HistoryStats;
		for (const k of ['total', 'success', 'failed', 'reverted'] as const)
			expect(typeof stats[k]).toBe('number');
		for (const op of ['scrape', 'organize', 'download', 'nfo'] as const)
			expect(typeof stats.by_operation[op]).toBe('number');
		expect(stats.total).toBe(0);
	});

	for (const [name, id, status] of [
		['DELETE /history/:id with a non-existent id returns 404', '999999', 404],
		['DELETE /history/:id with a non-numeric id returns 400', 'not-a-number', 400],
	] as const) {
		test(name, async ({ request }) => {
			await loginAgainstRealBackend(request);
			const resp = await request.delete(`${BACKEND_BASE}/api/v1/history/${id}`);
			expect(resp.status()).toBe(status);
			if (status === 404) expect((await resp.json()).error).toBeTruthy();
		});
	}

	for (const [name, params, status, check] of [
		[
			'DELETE /history (bulk) without params returns 400',
			{},
			400,
			(b: { error?: string }) => expect(b.error).toContain('older_than_days'),
		],
		[
			'DELETE /history (bulk) with movie_id returns 200 + deleted=0 for no match',
			{ movie_id: 'NONEXISTENT-999' },
			200,
			(b: { deleted?: number }) => expect(b.deleted).toBe(0),
		],
		[
			'DELETE /history (bulk) with older_than_days returns 200 + deleted=0',
			{ older_than_days: 30 },
			200,
			(b: { deleted?: number }) => expect(b.deleted).toBe(0),
		],
		[
			'DELETE /history (bulk) with older_than_days=0 returns 400',
			{ older_than_days: 0 },
			400,
			null,
		],
	] as const) {
		test(name, async ({ request }) => {
			await loginAgainstRealBackend(request);
			const resp = await deleteHistoryBulk(request, params);
			expect(resp.status()).toBe(status);
			if (check) check(await resp.json());
		});
	}
});

test.describe('History happy path — records appear after real scrape+organize', () => {
	test('scrape+organize writes history rows; list+stats reflect activity; delete removes one', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		await seedInputFiles(['GOOD-003.mp4']);
		const jobId = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-003.mp4`] });
		await waitForJobCompletion(request, jobId);
		await submitOrganize(request, jobId, `/tmp/javinizer-e2e-output/history-test-${Date.now()}`);
		await expect
			.poll(
				async () =>
					(await (await request.get(`${BACKEND_BASE}/api/v1/batch/${jobId}`)).json()).status,
				{ timeout: 30_000 },
			)
			.toBe('organized');
		const list = await getHistory(request, { limit: 50 });
		expect(list.total).toBeGreaterThan(0);
		expect(list.records.length).toBeGreaterThan(0);
		expect(list.records.map((r) => r.operation)).toEqual(
			expect.arrayContaining(['scrape', 'organize']),
		);
		expect(list.records.find((r) => r.operation === 'organize')?.status).toBe('success');
		const stats = (await (
			await request.get(`${BACKEND_BASE}/api/v1/history/stats`)
		).json()) as HistoryStats;
		expect(stats.total).toBeGreaterThan(0);
		expect(stats.success).toBeGreaterThan(0);
		expect(stats.by_operation.scrape).toBeGreaterThan(0);
		expect(stats.by_operation.organize).toBeGreaterThan(0);
		expect(
			(await request.delete(`${BACKEND_BASE}/api/v1/history/${list.records[0].id}`)).ok(),
		).toBeTruthy();
		expect((await getHistory(request, { limit: 50 })).total).toBe(list.total - 1);
	});
});
