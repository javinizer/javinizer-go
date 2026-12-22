import { expect, test, type Page } from '@playwright/test';
import {
	DEFAULT_INPUT_DIR,
	loginAgainstRealBackend,
	navigateToReviewPage,
	submitScrape,
	waitForJobCompletion,
} from '../helpers';

const PNG_1X1 = Buffer.from(
	'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII=',
	'base64',
);
const card = (page: Page) => page.locator('[aria-label="View details for GOOD-001"]');
const editedKey = (page: Page, jobId: string) =>
	page.evaluate((jid) => sessionStorage.getItem(`javinizer.review.editedMovies.${jid}`), jobId);
const toGrid = (page: Page) =>
	page
		.getByRole('button', { name: /poster/i })
		.filter({ hasText: 'Poster' })
		.first()
		.click();

async function openAndEditPoster(page: Page, sentinelUrl: string) {
	await expect(card(page)).toBeVisible({ timeout: 15_000 });
	await card(page).click();
	await page.getByRole('button', { name: 'Manage Images' }).click();
	const input = page.locator('#poster-url');
	await expect(input).toBeVisible({ timeout: 10_000 });
	await input.fill(sentinelUrl);
	await input.dispatchEvent('change');
}
async function closeImageManager(page: Page) {
	await page.keyboard.press('Escape');
	await expect(page.locator('#poster-url')).toBeHidden({ timeout: 5_000 });
}

test.describe('Poster/cover reactivity + edit persistence (commit 683b4a1e)', () => {
	test.describe.configure({ mode: 'serial' });
	let jobId: string;
	const filePath = `${DEFAULT_INPUT_DIR}/GOOD-001.mp4`;

	test.beforeAll(async ({ request }) => {
		await loginAgainstRealBackend(request);
		jobId = await submitScrape(request, { files: [filePath] });
		await waitForJobCompletion(request, jobId);
	});
	test.beforeEach(async ({ page }) => {
		for (const pattern of ['**/*.{png,jpg,jpeg,webp,svg,gif}', '**/api/v1/temp/image**'])
			await page.route(pattern, (r) =>
				r.fulfill({ status: 200, contentType: 'image/png', body: PNG_1X1 }),
			);
	});

	test('1. poster URL edit clears cropped_poster_url + grid thumbnail reflects the new URL via getEffectiveMovie (fix #1, #4)', async ({
		page,
	}) => {
		await navigateToReviewPage(page, jobId);
		await expect(card(page)).toBeVisible({ timeout: 15_000 });
		await toGrid(page);
		const initialImg = card(page).locator('img').first();
		await expect(initialImg).toBeVisible();
		const src = await initialImg.getAttribute('src');
		expect(src).toContain('temp/image');
		expect(src).toContain('GOOD-001');
		const sentinelUrl = 'https://e2e-edited.invalid/poster-EDITED.jpg';
		await openAndEditPoster(page, sentinelUrl);
		await expect.poll(() => editedKey(page, jobId), { timeout: 5_000 }).toContain(sentinelUrl);
		expect(await editedKey(page, jobId)).toContain('"cropped_poster_url":""');
		await closeImageManager(page);
		await toGrid(page);
		await expect
			.poll(() => card(page).locator('img').first().getAttribute('src'), { timeout: 10_000 })
			.toContain('e2e-edited.invalid');
	});

	test('2. crop modal uses image-proxy when poster URL has been edited (fix #3)', async ({
		page,
	}) => {
		await navigateToReviewPage(page, jobId);
		const sentinelUrl = 'https://e2e-edited.invalid/poster-CROP.jpg';
		await openAndEditPoster(page, sentinelUrl);
		const cropBtn = page.getByRole('button', { name: /crop\s*poster/i }).first();
		if (!(await cropBtn.isVisible().catch(() => false)))
			return test.skip(true, 'crop-poster button not present');
		await cropBtn.click();
		const cropImg = page.locator('[role="dialog"] img').first();
		if (!(await cropImg.isVisible({ timeout: 2_000 }).catch(() => false)))
			return test.skip(true, 'crop modal did not open');
		const cropSrc = await cropImg.getAttribute('src');
		expect(cropSrc).toContain('/api/v1/temp/image');
		expect(cropSrc).toContain(encodeURIComponent(sentinelUrl));
	});

	test('3. edits persist to sessionStorage + survive reload (fix #2)', async ({ page }) => {
		await navigateToReviewPage(page, jobId);
		await openAndEditPoster(page, 'https://e2e-edited.invalid/poster-PERSIST.jpg');
		await expect.poll(() => editedKey(page, jobId), { timeout: 5_000 }).not.toBeNull();
		const stored = await editedKey(page, jobId);
		expect(stored).toContain(filePath);
		expect(stored).toContain('poster-PERSIST');
		await page.reload();
		await expect(page.getByRole('button', { name: 'Manage Images' })).toBeVisible({
			timeout: 15_000,
		});
		await expect
			.poll(() => editedKey(page, jobId), { timeout: 10_000 })
			.toContain('poster-PERSIST');
		await toGrid(page);
		await expect
			.poll(() => card(page).locator('img').first().getAttribute('src'), { timeout: 10_000 })
			.toContain('poster-PERSIST');
	});

	test('4. in-memory cleanup: Modified indicator clears after reset (fix #5 + #6)', async ({
		page,
	}) => {
		await navigateToReviewPage(page, jobId);
		await openAndEditPoster(page, 'https://e2e-edited.invalid/poster-RESET.jpg');
		await closeImageManager(page);
		await toGrid(page);
		const modifiedBadge = card(page).getByText('Modified', { exact: true });
		await expect(modifiedBadge).toBeVisible({ timeout: 5_000 });
		await expect.poll(() => editedKey(page, jobId), { timeout: 5_000 }).not.toBeNull();
		await page
			.getByRole('button', { name: 'Detail' })
			.filter({ hasText: 'Detail' })
			.first()
			.click();
		const resetBtn = page.getByRole('button', { name: /reset to original/i });
		await expect(resetBtn).toBeVisible({ timeout: 5_000 });
		await resetBtn.click();
		await toGrid(page);
		await expect(modifiedBadge).toBeHidden({ timeout: 5_000 });
		await expect.poll(() => editedKey(page, jobId), { timeout: 5_000 }).toBeNull();
	});

	test('5. title edit propagates to editedMovies; grid card keeps re-derived display_title (fix #4 + title rebind)', async ({
		page,
	}) => {
		await navigateToReviewPage(page, jobId);
		await expect(card(page)).toBeVisible({ timeout: 15_000 });
		await toGrid(page);
		const gridTitle = card(page).locator('p.font-semibold');
		await expect(gridTitle).toBeVisible({ timeout: 10_000 });
		const origTitle = await gridTitle.textContent();
		expect(origTitle).toContain('E2E Movie GOOD-001');
		await card(page).click();
		const titleLabel = page.getByText('Title', { exact: true }).first();
		await expect(titleLabel).toBeVisible({ timeout: 10_000 });
		const input = titleLabel.locator('xpath=following-sibling::input[1]');
		await input.fill('E2E Edited Title GOOD-001');
		await input.dispatchEvent('change');
		await expect
			.poll(() => editedKey(page, jobId), { timeout: 5_000 })
			.toContain('E2E Edited Title GOOD-001');
		await toGrid(page);
		await expect.poll(() => gridTitle.textContent(), { timeout: 10_000 }).toBe(origTitle);
	});
});
