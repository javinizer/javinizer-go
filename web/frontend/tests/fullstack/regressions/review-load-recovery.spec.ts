import { expect, test, type APIRequestContext, type Page } from '@playwright/test';
import {
	DEFAULT_INPUT_DIR,
	batchDetailPattern,
	loginAgainstRealBackend,
	seedInputFiles,
	submitScrape,
	waitForJobCompletion,
} from '../helpers';

async function createCompletedJob(request: APIRequestContext, movieId: string) {
	await seedInputFiles([`${movieId}.mp4`]);
	const jobId = await submitScrape(request, {
		files: [`${DEFAULT_INPUT_DIR}/${movieId}.mp4`],
		selectedScrapers: ['e2emock'],
	});
	await waitForJobCompletion(request, jobId, { expectStatus: 'completed' });
	return jobId;
}

async function navClientSide(page: Page, jobId: string) {
	await Promise.all([
		page.waitForURL(`**/review/${jobId}`, { waitUntil: 'commit' }),
		page.evaluate((url) => {
			document.querySelector('[data-review-test-nav]')?.remove();
			const a = document.createElement('a');
			a.dataset.reviewTestNav = 'true';
			a.href = url;
			a.textContent = 'test review navigation';
			document.body.append(a);
			a.click();
		}, `/review/${jobId}`),
	]);
}

test.describe('review load recovery', () => {
	for (const [title, jobId, status, body, button] of [
		[
			'renders a retryable error instead of permanent loading on HTTP 500',
			'00000000-0000-4000-8000-000000000500',
			500,
			{ error: 'simulated review failure' },
			'Retry load',
		],
		[
			'renders the not-found recovery state instead of permanent loading',
			'00000000-0000-4000-8000-000000000404',
			404,
			{
				error: 'Job not found',
				code: 'JOB_NOT_FOUND',
				params: { job_id: '00000000-0000-4000-8000-000000000404' },
			},
			'Back to Browse',
		],
	] as const) {
		test(title, async ({ page }) => {
			const pattern = batchDetailPattern(jobId);
			await page.route(pattern, (r) => r.fulfill({ status, json: body }));
			try {
				await page.goto(`/review/${jobId}`, { waitUntil: 'domcontentloaded' });
				await expect(page.getByRole('alert')).toBeVisible();
				await expect(page.getByText('Loading batch job...')).not.toBeVisible();
				await expect(page.getByRole('button', { name: button })).toBeVisible();
			} finally {
				await page.unroute(pattern);
			}
		});
	}

	test('cancels A, leaves B uncanceled, and sends exactly one fresh A request on re-entry', async ({
		page,
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const [aJobId, bJobId] = [
			await createCompletedJob(request, 'GOOD-911'),
			await createCompletedJob(request, 'GOOD-912'),
		];
		const aPattern = batchDetailPattern(aJobId);
		let releaseA!: () => void;
		const holdA = new Promise<void>((r) => (releaseA = r));
		let holdFirstA = true,
			aRequests = 0,
			aFailed = false;
		page.on('request', (req) => {
			if (req.url().match(aPattern)) aRequests += 1;
		});
		page.on('requestfailed', (req) => {
			if (req.url().match(aPattern)) aFailed = true;
		});
		await page.route(aPattern, async (route) => {
			if (holdFirstA) {
				holdFirstA = false;
				await holdA;
			}
			try {
				await route.continue();
			} catch {}
		});
		try {
			await page.goto(`/review/${aJobId}`, { waitUntil: 'domcontentloaded' });
			await expect(page.getByText('Loading batch job...')).toBeVisible();
			await navClientSide(page, bJobId);
			releaseA();
			await expect.poll(() => aFailed, { timeout: 10_000 }).toBe(true);
			await expect(page.getByText('GOOD-912').first()).toBeVisible();
			await navClientSide(page, aJobId);
			await expect(page.getByText('GOOD-911').first()).toBeVisible();
			await expect.poll(() => aRequests, { timeout: 10_000 }).toBe(2);
		} finally {
			releaseA();
			await page.unroute(aPattern);
		}
	});
});
