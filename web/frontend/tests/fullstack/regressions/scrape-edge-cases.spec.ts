import { expect, test, type APIRequestContext } from '@playwright/test';
import {
	DEFAULT_INPUT_DIR,
	DEFAULT_OUTPUT_DIR,
	loginAgainstRealBackend,
	seedInputFiles,
	submitOrganize,
	submitScrape,
	waitForJobCompletion,
} from '../helpers';

const GOOD = `${DEFAULT_INPUT_DIR}/GOOD-001.mp4`;
const FAIL = `${DEFAULT_INPUT_DIR}/FAIL-002.mp4`;

async function scrapeAndAwait(
	api: APIRequestContext,
	files: string[],
	opts: { force?: boolean; selectedScrapers?: string[] } = {},
) {
	return waitForJobCompletion(api, await submitScrape(api, { files, ...opts }), {
		timeoutMs: 30_000,
	});
}

test.describe('Scrape pipeline edge cases: real e2emock backend', () => {
	test.describe('mixed batches (partial failure)', () => {
		test('GOOD + FAIL in one job → job completes, per-file statuses independent, success not poisoned by failure', async ({
			request,
		}) => {
			await loginAgainstRealBackend(request);
			const job = await scrapeAndAwait(request, [GOOD, FAIL]);
			expect(job.status).toBe('completed');
			expect(job.total_files).toBe(2);
			expect(Object.keys(job.results)).toHaveLength(2);
			expect(job.results[GOOD]).toMatchObject({ status: 'completed', movie_id: 'GOOD-001' });
			expect(job.results[GOOD].movie?.title).toContain('E2E Movie GOOD-001');
			expect(job.results[GOOD].error).toBeFalsy();
			expect(job.results[FAIL]).toMatchObject({ status: 'failed', movie_id: 'FAIL-002' });
			expect(job.results[FAIL].error).toContain('e2emock');
			expect(job.results[FAIL].movie).toBeFalsy();
		});

		test('2 GOOD + 1 FAIL → multiple successes preserved, failure isolated', async ({
			request,
		}) => {
			await loginAgainstRealBackend(request);
			await seedInputFiles(['GOOD-099.mp4']);
			const good2 = `${DEFAULT_INPUT_DIR}/GOOD-099.mp4`;
			const job = await scrapeAndAwait(request, [GOOD, good2, FAIL]);
			expect(job.status).toBe('completed');
			expect(Object.keys(job.results)).toHaveLength(3);
			expect(job.results[GOOD].status).toBe('completed');
			expect(job.results[GOOD].movie?.title).toContain('GOOD-001');
			expect(job.results[good2].status).toBe('completed');
			expect(job.results[good2].movie?.title).toContain('GOOD-099');
			expect(job.results[FAIL].status).toBe('failed');
			expect(job.results[FAIL].error).toContain('e2emock');
		});
	});

	test.describe('input validation edge cases', () => {
		test('empty files array → job created + completes with 0 results (current behavior)', async ({
			request,
		}) => {
			await loginAgainstRealBackend(request);
			const job = await scrapeAndAwait(request, []);
			expect(job.status).toBe('completed');
			expect(job.total_files).toBe(0);
			expect(Object.keys(job.results)).toHaveLength(0);
		});

		test('duplicate file paths → results deduped by path key (one result, not two)', async ({
			request,
		}) => {
			await loginAgainstRealBackend(request);
			const job = await scrapeAndAwait(request, [GOOD, GOOD]);
			expect(job.status).toBe('completed');
			expect(job.total_files).toBe(2);
			expect(Object.keys(job.results)).toHaveLength(1);
			expect(job.results[GOOD].status).toBe('completed');
		});

		test('non-existent scraper name → file fails with "No results from any scraper" (no 400)', async ({
			request,
		}) => {
			await loginAgainstRealBackend(request);
			const job = await scrapeAndAwait(request, [GOOD], {
				selectedScrapers: ['nonexistent-scraper'],
			});
			expect(job.status).toBe('completed');
			expect(job.results[GOOD].status).toBe('failed');
			expect(job.results[GOOD].error).toContain('No results');
		});

		test('file not on disk → scrape still runs (matcher extracts ID from filename)', async ({
			request,
		}) => {
			await loginAgainstRealBackend(request);
			const missing = `${DEFAULT_INPUT_DIR}/NONEXISTENT-999.mp4`;
			const job = await scrapeAndAwait(request, [missing]);
			expect(job.status).toBe('completed');
			expect(job.results[missing].status).toBe('failed');
			expect(job.results[missing].error).toBeTruthy();
		});
	});

	test.describe('mixed batch → organize (full pipeline with partial failure)', () => {
		test('organize skips the failed scrape result + organizes only the successful one', async ({
			request,
		}) => {
			await loginAgainstRealBackend(request);
			await seedInputFiles(['GOOD-077.mp4']);
			const goodFile = `${DEFAULT_INPUT_DIR}/GOOD-077.mp4`;
			const scraped = await scrapeAndAwait(request, [goodFile, FAIL]);
			expect(scraped.status).toBe('completed');
			await submitOrganize(request, scraped.id, `${DEFAULT_OUTPUT_DIR}/edge-${Date.now()}`);
			const organized = await waitForJobCompletion(request, scraped.id, { timeoutMs: 30_000 });
			expect(organized).toMatchObject({ status: 'organized', completed: 1, failed: 1 });
			expect(organized.results[goodFile].status).toBe('completed');
			expect(organized.results[goodFile].movie).toBeTruthy();
			expect(organized.results[goodFile].error).toBeFalsy();
			expect(organized.results[FAIL].status).toBe('failed');
			expect(organized.results[FAIL].error).toContain('e2emock');
			expect(organized.results[FAIL].movie).toBeFalsy();
		});
	});

	test.describe('force refresh + cache', () => {
		test('force=true on initial scrape → cache bypass, job completes with the result', async ({
			request,
		}) => {
			await loginAgainstRealBackend(request);
			const job = await scrapeAndAwait(request, [GOOD], { force: true });
			expect(job.status).toBe('completed');
			expect(job.results[GOOD].status).toBe('completed');
			expect(job.results[GOOD].movie?.title).toContain('E2E Movie GOOD-001');
		});

		test('re-scrape the same ID without force → same result (cache idempotency)', async ({
			request,
		}) => {
			await loginAgainstRealBackend(request);
			const [first, second] = [
				await scrapeAndAwait(request, [GOOD]),
				await scrapeAndAwait(request, [GOOD]),
			];
			expect(first.status).toBe('completed');
			expect(second.status).toBe('completed');
			expect(second.results[GOOD].movie).toMatchObject({
				id: first.results[GOOD].movie?.id,
				title: first.results[GOOD].movie?.title,
			});
		});
	});
});
