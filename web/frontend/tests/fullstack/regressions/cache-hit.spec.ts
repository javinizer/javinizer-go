import { test, expect, type APIRequestContext } from '@playwright/test';

import {
	loginAgainstRealBackend,
	submitScrape,
	waitForJobCompletion,
	waitForFileResultStatus,
	DEFAULT_INPUT_DIR,
	type FileResult,
} from '../helpers';

test.describe('Cache hit: second scrape of the same MovieID returns consistent metadata', () => {
	test('scrape-same-movie-twice produces identical Movie payloads on both job results', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job1_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		const job1 = await waitForJobCompletion(request, job1_id);
		const result1 = await waitForFileResultStatus(request, job1_id, 'completed');

		const job2_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		const job2 = await waitForJobCompletion(request, job2_id);
		const result2 = await waitForFileResultStatus(request, job2_id, 'completed');

		expect(job1.status, 'cache-miss job must complete').toBe('completed');
		expect(job2.status, 'cache-hit job must complete').toBe('completed');
		expect(result1.status, 'cache-miss file status must be completed').toBe('completed');
		expect(result2.status, 'cache-hit file status must be completed').toBe('completed');

		expect(result2.movie, 'cache-hit Movie must be populated (not nil)').toBeTruthy();
		expect(result1.movie, 'cache-miss Movie must be populated (not nil)').toBeTruthy();
		expect(result2.movie!.id, 'cache-hit Movie.id must match cache-miss').toBe(result1.movie!.id);
		expect(result2.movie!.title, 'cache-hit Movie.title must match cache-miss').toBe(
			result1.movie!.title,
		);
		expect(result2.movie!.poster_url, 'cache-hit Movie.poster_url must match cache-miss').toBe(
			result1.movie!.poster_url,
		);
		expect(result2.movie!.cover_url, 'cache-hit Movie.cover_url must match cache-miss').toBe(
			result1.movie!.cover_url,
		);

		assertFieldSourcesConsistent(result1, result2);
	});

	test('scrape-same-movie-twice does not leave stale error state on the cache-hit row', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job1_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		await waitForJobCompletion(request, job1_id);

		const job2_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		const job2 = await waitForJobCompletion(request, job2_id);
		const result = await waitForFileResultStatus(request, job2_id, 'completed');

		expect(result.status, 'cache-hit row status must be completed').toBe('completed');
		expect(
			result.error ?? '',
			'cache-hit row must NOT carry a stale error from a prior state',
		).toBe('');
		expect(result.started_at, 'cache-hit row must populate started_at').toBeTruthy();
		expect(result.ended_at, 'cache-hit row must populate ended_at').toBeTruthy();
	});
});

function assertFieldSourcesConsistent(miss: FileResult, hit: FileResult): void {
	expect(miss.field_sources, 'cache-miss field_sources must be populated').toBeTruthy();
	expect(hit.field_sources, 'cache-hit field_sources must be populated (not dropped)').toBeTruthy();
	expect(hit.field_sources, 'cache-hit field_sources must match cache-miss').toEqual(
		miss.field_sources,
	);
	for (const [field, source] of Object.entries(hit.field_sources ?? {})) {
		expect(source, `field_sources.${field} must attribute to e2emock, got "${source}"`).toBe(
			'e2emock',
		);
	}
}
