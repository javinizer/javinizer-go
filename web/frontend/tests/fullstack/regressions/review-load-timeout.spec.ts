import { expect, test } from '@playwright/test';
import {
	DEFAULT_INPUT_DIR,
	batchDetailPattern,
	loginAgainstRealBackend,
	seedInputFiles,
	submitScrape,
	waitForJobCompletion,
} from '../helpers';

test('times out a held review request and retries successfully without restart', async ({
	page,
	request,
}) => {
	await loginAgainstRealBackend(request);
	const movieId = 'GOOD-913';
	await seedInputFiles([`${movieId}.mp4`]);
	const jobId = await submitScrape(request, {
		files: [`${DEFAULT_INPUT_DIR}/${movieId}.mp4`],
		selectedScrapers: ['e2emock'],
	});
	await waitForJobCompletion(request, jobId, { expectStatus: 'completed' });
	const pattern = batchDetailPattern(jobId);
	let releaseFirst!: () => void;
	const gate = new Promise<void>((r) => (releaseFirst = r));
	let requests = 0,
		holdFirst = true;
	await page.route(pattern, async (route) => {
		requests += 1;
		if (holdFirst) {
			holdFirst = false;
			await gate;
		}
		try {
			await route.continue();
		} catch {}
	});
	try {
		await page.goto(`/review/${jobId}`, { waitUntil: 'domcontentloaded' });
		await expect(page.getByRole('alert')).toBeVisible({ timeout: 10_000 });
		await expect(page.getByText('Loading batch job...')).not.toBeVisible();
		releaseFirst();
		await page.getByRole('button', { name: 'Retry load' }).click();
		await expect(page.getByText(movieId).first()).toBeVisible({ timeout: 10_000 });
		expect(requests).toBe(2);
	} finally {
		releaseFirst();
		await page.unroute(pattern);
	}
});
