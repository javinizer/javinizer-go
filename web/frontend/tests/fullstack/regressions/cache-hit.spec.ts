import { expect, test } from '@playwright/test';
import {
	DEFAULT_INPUT_DIR,
	loginAgainstRealBackend,
	submitScrape,
	waitForFileResultStatus,
	waitForJobCompletion,
} from '../helpers';

const scrapeCompleted = async (request: Parameters<typeof submitScrape>[0]) => {
	const jobId = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
	const job = await waitForJobCompletion(request, jobId);
	return { job, result: await waitForFileResultStatus(request, jobId, 'completed') };
};

test.describe('Cache hit: second scrape of the same MovieID returns consistent metadata', () => {
	test('scrape-same-movie-twice produces identical Movie payloads on both job results', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const [first, second] = [await scrapeCompleted(request), await scrapeCompleted(request)];
		expect([
			first.job.status,
			second.job.status,
			first.result.status,
			second.result.status,
		]).toEqual(['completed', 'completed', 'completed', 'completed']);
		expect(first.result.movie && second.result.movie).toBeTruthy();
		expect(second.result.movie).toMatchObject({
			id: first.result.movie!.id,
			title: first.result.movie!.title,
			poster_url: first.result.movie!.poster_url,
			cover_url: first.result.movie!.cover_url,
		});
		expect(first.result.field_sources).toBeTruthy();
		expect(second.result.field_sources).toEqual(first.result.field_sources);
		for (const source of Object.values(second.result.field_sources ?? {}))
			expect(source).toBe('e2emock');
	});

	test('scrape-same-movie-twice does not leave stale error state on the cache-hit row', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		await scrapeCompleted(request);
		const { result } = await scrapeCompleted(request);
		expect(result.status).toBe('completed');
		expect(result.error ?? '').toBe('');
		expect(result.started_at && result.ended_at).toBeTruthy();
	});
});
