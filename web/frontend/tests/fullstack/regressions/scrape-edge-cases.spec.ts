import { test, expect, type APIRequestContext } from '@playwright/test';
import { BACKEND_BASE, loginAgainstRealBackend, submitScrape, submitOrganize } from '../helpers';
import { waitForJobCompletion } from '../helpers';
import { DEFAULT_INPUT_DIR, DEFAULT_OUTPUT_DIR, seedInputFiles } from '../helpers';
import type { BatchJobResponse, FileResult } from '../helpers';

const GOOD_FILE = `${DEFAULT_INPUT_DIR}/GOOD-001.mp4`;
const FAIL_FILE = `${DEFAULT_INPUT_DIR}/FAIL-002.mp4`;

interface JobSummary {
	status: string;
	totalFiles: number;
	results: Record<string, FileResult>;
}

async function scrapeAndAwait(
	api: APIRequestContext,
	files: string[],
	opts: { force?: boolean; selectedScrapers?: string[] } = {},
): Promise<JobSummary> {
	const jobId = await submitScrape(api, {
		files,
		...opts,
	});
	const job = await waitForJobCompletion(api, jobId, { timeoutMs: 30_000 });
	return {
		status: job.status,
		totalFiles: job.total_files,
		results: job.results,
	};
}

test.describe('Scrape pipeline edge cases: real e2emock backend', () => {
	test.describe('mixed batches (partial failure)', () => {
		test('GOOD + FAIL in one job → job completes, per-file statuses independent, success not poisoned by failure', async ({
			request,
		}: {
			request: APIRequestContext;
		}) => {
			await loginAgainstRealBackend(request);

			const { status, totalFiles, results } = await scrapeAndAwait(request, [GOOD_FILE, FAIL_FILE]);

			expect(status, 'a mixed batch must complete (not fail) at the job level').toBe('completed');

			expect(totalFiles, 'total_files must reflect both input files').toBe(2);
			expect(Object.keys(results).length, 'results must contain both files').toBe(2);
			expect(results[GOOD_FILE], 'the GOOD file must have a result').toBeTruthy();
			expect(results[FAIL_FILE], 'the FAIL file must have a result').toBeTruthy();

			const goodResult = results[GOOD_FILE];
			expect(goodResult.status, 'the GOOD file must be status=completed').toBe('completed');
			expect(goodResult.movie_id, 'the GOOD file must carry its movie_id').toBe('GOOD-001');
			expect(goodResult.movie, 'the GOOD file must carry its scraped movie payload').toBeTruthy();
			expect(goodResult.movie?.title, 'the GOOD movie title must be the scraped value').toContain(
				'E2E Movie GOOD-001',
			);
			expect(goodResult.error, 'a successful scrape must have no error').toBeFalsy();

			const failResult = results[FAIL_FILE];
			expect(failResult.status, 'the FAIL file must be status=failed').toBe('failed');
			expect(failResult.movie_id, 'the FAIL file must still carry its movie_id').toBe('FAIL-002');
			expect(failResult.error, 'the FAIL file must carry a verbose error').toBeTruthy();
			expect(failResult.error, 'the verbose per-scraper error must survive verbatim').toContain(
				'e2emock',
			);
			expect(failResult.movie, 'a failed scrape must not carry a movie payload').toBeFalsy();
		});

		test('2 GOOD + 1 FAIL → multiple successes preserved, failure isolated', async ({
			request,
		}: {
			request: APIRequestContext;
		}) => {
			await loginAgainstRealBackend(request);

			await seedInputFiles(['GOOD-099.mp4']);
			const goodFile2 = `${DEFAULT_INPUT_DIR}/GOOD-099.mp4`;

			const { status, results } = await scrapeAndAwait(request, [GOOD_FILE, goodFile2, FAIL_FILE]);

			expect(status, 'the mixed batch must complete').toBe('completed');
			expect(Object.keys(results).length, 'all three files must have results').toBe(3);

			expect(results[GOOD_FILE].status, 'first GOOD file must succeed').toBe('completed');
			expect(results[GOOD_FILE].movie?.title).toContain('GOOD-001');
			expect(results[goodFile2].status, 'second GOOD file must succeed').toBe('completed');
			expect(results[goodFile2].movie?.title).toContain('GOOD-099');

			expect(results[FAIL_FILE].status, 'the FAIL file must be failed in isolation').toBe('failed');
			expect(results[FAIL_FILE].error).toContain('e2emock');
		});
	});

	test.describe('input validation edge cases', () => {
		test('empty files array → job created + completes with 0 results (current behavior)', async ({
			request,
		}: {
			request: APIRequestContext;
		}) => {
			await loginAgainstRealBackend(request);

			const { status, totalFiles, results } = await scrapeAndAwait(request, []);

			expect(status, 'an empty batch must still reach a terminal status').toBe('completed');
			expect(totalFiles, 'an empty batch must report 0 files').toBe(0);
			expect(Object.keys(results).length, 'an empty batch must produce 0 results').toBe(0);
		});

		test('duplicate file paths → results deduped by path key (one result, not two)', async ({
			request,
		}: {
			request: APIRequestContext;
		}) => {
			await loginAgainstRealBackend(request);

			const { status, totalFiles, results } = await scrapeAndAwait(request, [GOOD_FILE, GOOD_FILE]);

			expect(status, 'a duplicate-path batch must complete').toBe('completed');
			expect(totalFiles, 'total_files must count both submissions').toBe(2);
			expect(Object.keys(results).length, 'results must dedupe to one entry by path key').toBe(1);
			expect(results[GOOD_FILE].status, 'the deduped result must be the successful scrape').toBe(
				'completed',
			);
		});

		test('non-existent scraper name → file fails with "No results from any scraper" (no 400)', async ({
			request,
		}: {
			request: APIRequestContext;
		}) => {
			await loginAgainstRealBackend(request);

			const { status, results } = await scrapeAndAwait(request, [GOOD_FILE], {
				selectedScrapers: ['nonexistent-scraper'],
			});

			expect(status, 'the job must still complete (per-file failure, not job failure)').toBe(
				'completed',
			);
			const result = results[GOOD_FILE];
			expect(result, 'the file must have a result').toBeTruthy();
			expect(result.status, 'the file must fail (no scraper matched)').toBe('failed');
			expect(result.error, 'the error must explain no scraper produced results').toContain(
				'No results',
			);
		});

		test('file not on disk → scrape still runs (matcher extracts ID from filename)', async ({
			request,
		}: {
			request: APIRequestContext;
		}) => {
			await loginAgainstRealBackend(request);

			const missingFile = `${DEFAULT_INPUT_DIR}/NONEXISTENT-999.mp4`;
			const { status, results } = await scrapeAndAwait(request, [missingFile]);

			expect(status, 'the job must complete (per-file failure)').toBe('completed');
			const result = results[missingFile];
			expect(result, 'the missing file must still get a result row').toBeTruthy();
			expect(result.status, 'the scrape must fail (unrecognized ID)').toBe('failed');
			expect(result.error, 'the error must be the verbose per-scraper message').toBeTruthy();
		});
	});

	test.describe('mixed batch → organize (full pipeline with partial failure)', () => {
		test('organize skips the failed scrape result + organizes only the successful one', async ({
			request,
		}: {
			request: APIRequestContext;
		}) => {
			await loginAgainstRealBackend(request);

			await seedInputFiles(['GOOD-077.mp4']);
			const goodFile = `${DEFAULT_INPUT_DIR}/GOOD-077.mp4`;
			const uniqueDest = `${DEFAULT_OUTPUT_DIR}/edge-${Date.now()}`;
			const jobId = await submitScrape(request, { files: [goodFile, FAIL_FILE] });
			const scraped = await waitForJobCompletion(request, jobId, { timeoutMs: 30_000 });
			expect(scraped.status, 'the mixed batch scrape must complete').toBe('completed');

			await submitOrganize(request, jobId, uniqueDest);

			const organized = await waitForJobCompletion(request, jobId, {
				timeoutMs: 30_000,
			});
			expect(organized.status, 'the job must reach "organized" after apply').toBe('organized');
			expect(organized.completed, 'completed count must be 1 (the GOOD file)').toBe(1);
			expect(organized.failed, 'failed count must be 1 (the FAIL file, skipped)').toBe(1);

			const goodResult = organized.results[goodFile];
			expect(goodResult, 'the GOOD file must still have a result').toBeTruthy();
			expect(goodResult.status, 'the organized GOOD file stays completed').toBe('completed');
			expect(goodResult.movie, 'the GOOD movie payload must survive organize').toBeTruthy();
			expect(goodResult.error, 'the GOOD file must have no error').toBeFalsy();

			const failResult = organized.results[FAIL_FILE];
			expect(failResult, 'the FAIL file must still have a result').toBeTruthy();
			expect(failResult.status, 'the skipped FAIL file stays failed').toBe('failed');
			expect(failResult.error, 'the FAIL scrape error must be preserved').toContain('e2emock');
			expect(failResult.movie, 'the FAIL file must still have no movie').toBeFalsy();
		});
	});

	test.describe('force refresh + cache', () => {
		test('force=true on initial scrape → cache bypass, job completes with the result', async ({
			request,
		}: {
			request: APIRequestContext;
		}) => {
			await loginAgainstRealBackend(request);

			const { status, results } = await scrapeAndAwait(request, [GOOD_FILE], {
				force: true,
			});

			expect(status, 'a force-refresh scrape must complete').toBe('completed');
			expect(results[GOOD_FILE].status, 'the file must succeed under force').toBe('completed');
			expect(results[GOOD_FILE].movie?.title).toContain('E2E Movie GOOD-001');
		});

		test('re-scrape the same ID without force → same result (cache idempotency)', async ({
			request,
		}: {
			request: APIRequestContext;
		}) => {
			await loginAgainstRealBackend(request);

			const first = await scrapeAndAwait(request, [GOOD_FILE]);
			const second = await scrapeAndAwait(request, [GOOD_FILE]);

			expect(first.status, 'the first scrape must complete').toBe('completed');
			expect(second.status, 'the second (cached) scrape must complete').toBe('completed');

			const firstMovie = first.results[GOOD_FILE].movie;
			const secondMovie = second.results[GOOD_FILE].movie;
			expect(firstMovie, 'the first scrape must produce a movie').toBeTruthy();
			expect(secondMovie, 'the cached re-scrape must produce a movie').toBeTruthy();
			expect(secondMovie?.title, 'the cached result must match the first scrape').toBe(
				firstMovie?.title,
			);
			expect(secondMovie?.id, 'the cached result must carry the same movie ID').toBe(
				firstMovie?.id,
			);
		});
	});
});
