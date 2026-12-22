import { expect, test } from '@playwright/test';
import {
	DEFAULT_INPUT_DIR,
	loginAgainstRealBackend,
	submitScrape,
	waitForJobCompletion,
} from '../helpers';

const files = [`${DEFAULT_INPUT_DIR}/MULTI-001-pt1.mp4`, `${DEFAULT_INPUT_DIR}/MULTI-001-pt2.mp4`];

test.describe('Multipart: matcher extracts shared MovieID across -ptN suffixed files', () => {
	test('two files with same ID prefix + -pt1/-pt2 suffix both yield the same MovieID', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const job = await waitForJobCompletion(request, await submitScrape(request, { files }));
		const entries = Object.entries(job.results);
		expect(entries).toHaveLength(2);
		expect(entries.every(([, r]) => r.movie_id === 'MULTI-001')).toBeTruthy();
	});

	test('multipart job status reflects scrape outcome of every part (no part silently dropped)', async ({
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const job = await waitForJobCompletion(request, await submitScrape(request, { files }));
		expect(job.total_files).toBe(2);
		expect(job.completed + job.failed + Object.values(job.excluded).filter(Boolean).length).toBe(
			job.total_files,
		);
		for (const [filePath, result] of Object.entries(job.results)) {
			expect(result.result_id).toBeTruthy();
			expect(result.file_path).toBe(filePath);
		}
	});
});
