import { test, expect, type APIRequestContext } from '@playwright/test';

import {
	loginAgainstRealBackend,
	submitScrape,
	waitForJobCompletion,
	DEFAULT_INPUT_DIR,
	type BatchJobResponse,
} from '../helpers';

test.describe('Multipart: matcher extracts shared MovieID across -ptN suffixed files', () => {
	test('two files with same ID prefix + -pt1/-pt2 suffix both yield the same MovieID', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, {
			files: [`${DEFAULT_INPUT_DIR}/MULTI-001-pt1.mp4`, `${DEFAULT_INPUT_DIR}/MULTI-001-pt2.mp4`],
		});
		const job: BatchJobResponse = await waitForJobCompletion(request, job_id);

		const resultEntries = Object.entries(job.results);
		expect(resultEntries, 'job must have a result entry per input file').toHaveLength(2);

		const movieIds = resultEntries.map(([, r]) => r.movie_id);
		expect(
			movieIds.every((id) => id === 'MULTI-001'),
			`both files must parse to MovieID "MULTI-001" — got ${JSON.stringify(movieIds)}`,
		).toBeTruthy();
	});

	test('multipart job status reflects scrape outcome of every part (no part silently dropped)', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, {
			files: [`${DEFAULT_INPUT_DIR}/MULTI-001-pt1.mp4`, `${DEFAULT_INPUT_DIR}/MULTI-001-pt2.mp4`],
		});
		const job = await waitForJobCompletion(request, job_id);

		expect(job.total_files, 'total_files must equal the number of submitted files').toBe(2);
		const accounted = job.completed + job.failed;
		const excludedCount = Object.values(job.excluded).filter(Boolean).length;
		expect(accounted + excludedCount, 'completed + failed + excluded must sum to total_files').toBe(
			job.total_files,
		);

		for (const [filePath, result] of Object.entries(job.results)) {
			expect(result.result_id, `result for ${filePath} must have a result_id`).toBeTruthy();
			expect(result.file_path, `result for ${filePath} must have file_path`).toBe(filePath);
		}
	});
});
