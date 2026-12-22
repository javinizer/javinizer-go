import { test, expect, type APIRequestContext, type Page } from '@playwright/test';

import {
	loginAgainstRealBackend,
	submitScrape,
	waitForJobCompletion,
	navigateToReviewPage,
	DEFAULT_INPUT_DIR,
} from '../helpers';

const PNG_1X1 = Buffer.from(
	'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII=',
	'base64',
);

const editedMoviesKey = (jobId: string) => `javinizer.review.editedMovies.${jobId}`;

async function switchToGridView(page: Page): Promise<void> {
	const posterViewBtn = page
		.getByRole('button', { name: /poster/i })
		.filter({ hasText: 'Poster' })
		.first();
	await posterViewBtn.click();
}

async function waitForMovieCard(page: Page, movieId: string): Promise<void> {
	await expect(
		page.locator(`[aria-label="View details for ${movieId}"]`),
		`review page must render the grid card for ${movieId}`,
	).toBeVisible({ timeout: 15_000 });
}

async function focusMovie(page: Page, movieId: string): Promise<void> {
	await page.locator(`[aria-label="View details for ${movieId}"]`).click();
}

async function openImageManager(page: Page): Promise<void> {
	await page.getByRole('button', { name: 'Manage Images' }).click();
	await expect(
		page.locator('#poster-url'),
		'#poster-url must render inside the image manager modal',
	).toBeVisible({
		timeout: 10_000,
	});
}

async function closeImageManager(page: Page): Promise<void> {
	await page.keyboard.press('Escape');
	await expect(page.locator('#poster-url')).toBeHidden({ timeout: 5_000 });
}

test.describe('Poster/cover reactivity + edit persistence (commit 683b4a1e)', () => {
	test.describe.configure({ mode: 'serial' });

	let job_id: string;
	const filePath = `${DEFAULT_INPUT_DIR}/GOOD-001.mp4`;

	test.beforeAll(async ({ request }: { request: APIRequestContext }) => {
		await loginAgainstRealBackend(request);
		job_id = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/GOOD-001.mp4`] });
		await waitForJobCompletion(request, job_id);
	});

	test.beforeEach(async ({ page }: { page: Page }) => {
		await page.route('**/*.{png,jpg,jpeg,webp,svg,gif}', (route) =>
			route.fulfill({ status: 200, contentType: 'image/png', body: PNG_1X1 }),
		);
		await page.route('**/api/v1/temp/image**', (route) =>
			route.fulfill({ status: 200, contentType: 'image/png', body: PNG_1X1 }),
		);
	});

	test('1. poster URL edit clears cropped_poster_url + grid thumbnail reflects the new URL via getEffectiveMovie (fix #1, #4)', async ({
		page,
	}: {
		page: Page;
	}) => {
		await navigateToReviewPage(page, job_id);
		await waitForMovieCard(page, 'GOOD-001');

		await switchToGridView(page);
		const initialImg = page.locator(`[aria-label="View details for GOOD-001"] img`).first();
		await expect(initialImg).toBeVisible();
		const initialSrc = await initialImg.getAttribute('src');
		expect(initialSrc, 'initial grid thumbnail src must be populated').toBeTruthy();
		expect(initialSrc!, 'initial src must be the image-proxy URL for the e2emock poster').toContain(
			'temp/image',
		);
		expect(initialSrc!, 'initial src must encode the e2emock GOOD-001 poster URL').toContain(
			'GOOD-001',
		);

		await focusMovie(page, 'GOOD-001');
		await openImageManager(page);

		const sentinelUrl = 'https://e2e-edited.invalid/poster-EDITED.jpg';
		const posterInput = page.locator('#poster-url');
		await posterInput.fill(sentinelUrl);
		await posterInput.dispatchEvent('change');

		await expect
			.poll(
				async () =>
					page.evaluate(
						(jid) => sessionStorage.getItem(`javinizer.review.editedMovies.${jid}`),
						job_id,
					),
				{
					timeout: 5_000,
					message: 'editedMovies must be persisted to sessionStorage after poster URL edit',
				},
			)
			.toContain(sentinelUrl);
		const stored = await page.evaluate(
			(jid) => sessionStorage.getItem(`javinizer.review.editedMovies.${jid}`),
			job_id,
		);
		expect(
			stored!,
			'editedMovies entry for GOOD-001 must clear cropped_poster_url (fix #1)',
		).toContain('"cropped_poster_url":""');

		await closeImageManager(page);
		await switchToGridView(page);
		await expect
			.poll(
				async () =>
					page.locator(`[aria-label="View details for GOOD-001"] img`).first().getAttribute('src'),
				{ timeout: 10_000, message: 'grid thumbnail src must reflect the edited poster URL' },
			)
			.toContain('e2e-edited.invalid');
	});

	test('2. crop modal uses image-proxy when poster URL has been edited (fix #3)', async ({
		page,
	}: {
		page: Page;
	}) => {
		await navigateToReviewPage(page, job_id);
		await waitForMovieCard(page, 'GOOD-001');
		await focusMovie(page, 'GOOD-001');
		await openImageManager(page);

		const sentinelUrl = 'https://e2e-edited.invalid/poster-CROP.jpg';
		const posterInput = page.locator('#poster-url');
		await posterInput.fill(sentinelUrl);
		await posterInput.dispatchEvent('change');

		const cropButton = page.getByRole('button', { name: /crop\s*poster/i }).first();
		const cropBtnVisible = await cropButton.isVisible().catch(() => false);
		if (!cropBtnVisible) {
			test.skip(true, 'crop-poster button not present for this fixture (should_crop_poster=false)');
			return;
		}

		await cropButton.click();
		const cropImg = page.locator('[role="dialog"] img').first();
		const modalOpened = await cropImg.isVisible({ timeout: 2_000 }).catch(() => false);
		if (!modalOpened) {
			test.skip(true, 'crop modal did not open (crop button matched a non-modal affordance)');
			return;
		}
		const cropSrc = await cropImg.getAttribute('src');
		expect(cropSrc, 'crop modal src must use the image-proxy endpoint').toContain(
			'/api/v1/temp/image',
		);
		expect(cropSrc, 'crop modal src must encode the edited poster URL').toContain(
			encodeURIComponent(sentinelUrl),
		);
	});

	test('3. edits persist to sessionStorage + survive reload (fix #2)', async ({
		page,
	}: {
		page: Page;
	}) => {
		await navigateToReviewPage(page, job_id);
		await waitForMovieCard(page, 'GOOD-001');
		await focusMovie(page, 'GOOD-001');
		await openImageManager(page);

		const sentinelUrl = 'https://e2e-edited.invalid/poster-PERSIST.jpg';
		const posterInput = page.locator('#poster-url');
		await posterInput.fill(sentinelUrl);
		await posterInput.dispatchEvent('change');

		await expect
			.poll(
				async () =>
					page.evaluate(
						(jid) => sessionStorage.getItem(`javinizer.review.editedMovies.${jid}`),
						job_id,
					),
				{ timeout: 5_000, message: 'editedMovies must be persisted to sessionStorage after edit' },
			)
			.not.toBeNull();

		const stored = await page.evaluate(
			(jid) => sessionStorage.getItem(`javinizer.review.editedMovies.${jid}`),
			job_id,
		);
		expect(stored, 'sessionStorage editedMovies must contain the filePath entry').toContain(
			filePath,
		);
		expect(stored!, 'sessionStorage editedMovies must contain the edited poster_url').toContain(
			'poster-PERSIST',
		);

		await page.reload();
		await expect(page.getByRole('button', { name: 'Manage Images' })).toBeVisible({
			timeout: 15_000,
		});

		await expect
			.poll(
				async () =>
					page.evaluate(
						(jid) => sessionStorage.getItem(`javinizer.review.editedMovies.${jid}`),
						job_id,
					),
				{
					timeout: 10_000,
					message:
						'after reload, sessionStorage editedMovies entry must still be present (restore-on-mount ran)',
				},
			)
			.toContain('poster-PERSIST');

		await switchToGridView(page);
		await expect
			.poll(
				async () =>
					page.locator(`[aria-label="View details for GOOD-001"] img`).first().getAttribute('src'),
				{
					timeout: 10_000,
					message: 'after reload, grid thumbnail src must reflect the restored edited poster URL',
				},
			)
			.toContain('poster-PERSIST');
	});

	test('4. in-memory cleanup: Modified indicator clears after reset (fix #5 + #6)', async ({
		page,
	}: {
		page: Page;
	}) => {
		await navigateToReviewPage(page, job_id);
		await waitForMovieCard(page, 'GOOD-001');

		await focusMovie(page, 'GOOD-001');
		await openImageManager(page);
		const sentinelUrl = 'https://e2e-edited.invalid/poster-RESET.jpg';
		const posterInput = page.locator('#poster-url');
		await posterInput.fill(sentinelUrl);
		await posterInput.dispatchEvent('change');

		await closeImageManager(page);
		await switchToGridView(page);
		const modifiedBadge = page
			.locator(`[aria-label="View details for GOOD-001"]`)
			.getByText('Modified', { exact: true });
		await expect(modifiedBadge, 'Modified badge must appear after a poster URL edit').toBeVisible({
			timeout: 5_000,
		});

		await expect
			.poll(
				async () =>
					page.evaluate(
						(jid) => sessionStorage.getItem(`javinizer.review.editedMovies.${jid}`),
						job_id,
					),
				{ timeout: 5_000, message: 'editedMovies must be in sessionStorage before reset' },
			)
			.not.toBeNull();

		await page
			.getByRole('button', { name: 'Detail' })
			.filter({ hasText: 'Detail' })
			.first()
			.click();
		const resetButton = page.getByRole('button', { name: /reset to original/i });
		await expect(resetButton, 'Reset to Original button must render in detail view').toBeVisible({
			timeout: 5_000,
		});
		await resetButton.click();

		await switchToGridView(page);
		await expect(modifiedBadge, 'Modified badge must disappear after reset').toBeHidden({
			timeout: 5_000,
		});

		await expect
			.poll(
				async () =>
					page.evaluate(
						(jid) => sessionStorage.getItem(`javinizer.review.editedMovies.${jid}`),
						job_id,
					),
				{
					timeout: 5_000,
					message: 'sessionStorage editedMovies entry must be removed after reset (fix #6)',
				},
			)
			.toBeNull();
	});

	test('5. title edit propagates to editedMovies; grid card keeps re-derived display_title (fix #4 + title rebind)', async ({
		page,
	}: {
		page: Page;
	}) => {
		await navigateToReviewPage(page, job_id);
		await waitForMovieCard(page, 'GOOD-001');

		await switchToGridView(page);
		const gridTitle = page.locator(`[aria-label="View details for GOOD-001"] p.font-semibold`);
		await expect(gridTitle, 'grid card title must render before edit').toBeVisible({
			timeout: 10_000,
		});
		const originalDisplayTitle = await gridTitle.textContent();
		expect(originalDisplayTitle, 'grid card must show the e2emock display_title').toContain(
			'E2E Movie GOOD-001',
		);

		await focusMovie(page, 'GOOD-001');

		const titleLabel = page.getByText('Title', { exact: true }).first();
		await expect(titleLabel, 'Title label must render').toBeVisible({ timeout: 10_000 });
		const titleInput = titleLabel.locator('xpath=following-sibling::input[1]');

		const editedTitle = 'E2E Edited Title GOOD-001';
		await titleInput.fill(editedTitle);
		await titleInput.dispatchEvent('change');

		await expect
			.poll(
				async () =>
					page.evaluate(
						(jid) => sessionStorage.getItem(`javinizer.review.editedMovies.${jid}`),
						job_id,
					),
				{ timeout: 5_000, message: 'editedMovies must persist the edited base title' },
			)
			.toContain(editedTitle);

		await switchToGridView(page);
		await expect
			.poll(
				async () =>
					page.locator(`[aria-label="View details for GOOD-001"] p.font-semibold`).textContent(),
				{
					timeout: 10_000,
					message:
						'grid card title must keep the re-derived display_title (not the edited base title)',
				},
			)
			.toBe(originalDisplayTitle);
	});
});
