import { test, expect, type Page } from '@playwright/test';
import {
	JOB_ID,
	navigateToReviewPage,
	switchToGridView,
	getGridCards,
	getGridCard,
	getGridCardSelector,
	enableSelectionMode,
	getCompletenessDial,
	getSelectAllButton,
	getCompletenessFilterButton,
	getBulkRemoveButton,
	getBulkRescrapeButton,
	getDetailViewButton,
	getGridViewButton,
	getRescrapeModal,
} from './review-helpers';

async function openDetail(page: Page) {
	await getGridCard(page, 0).click();
	await expect(page.getByText('Movie Metadata')).toBeVisible({ timeout: 5_000 });
}

async function openBulkRescrape(page: Page, count = 1) {
	await enableSelectionMode(page);
	for (let i = 0; i < count; i++) await getGridCard(page, i).click();
	await getBulkRescrapeButton(page).click();
	const modal = getRescrapeModal(page);
	await expect(modal).toBeVisible({ timeout: 5_000 });
	return modal;
}

test.beforeEach(async ({ page }) => {
	const collisionReview = page.waitForResponse(
		(res) =>
			res.request().method() === 'POST' &&
			new URL(res.url()).pathname === `/api/v1/batch/${JOB_ID}/video-collisions`,
	);
	await navigateToReviewPage(page);
	expect((await collisionReview).ok()).toBe(true);
	await expect(
		page.getByTestId('video-collision-review').locator('[aria-live="polite"]'),
	).toBeVisible();
	await switchToGridView(page);
});

test.describe('Review Grid Cards, Dials, Content, and Header Controls', () => {
	test('renders completeness dials, colors, tooltip, badges, titles, classes, and header controls', async ({
		page,
	}) => {
		await expect(page.getByText('Review & Edit Metadata')).toBeVisible({ timeout: 5_000 });
		await expect(page.getByRole('button', { name: /cancel|close/i }).first()).toBeVisible({
			timeout: 5_000,
		});
		await expect(page.getByRole('button', { name: /organize/i }).first()).toBeVisible({
			timeout: 5_000,
		});
		await expect(getBulkRemoveButton(page)).not.toBeVisible({ timeout: 3_000 });
		await expect(getBulkRescrapeButton(page)).not.toBeVisible({ timeout: 3_000 });

		const cards = await getGridCards(page);
		expect(cards.length).toBe(5);
		for (let i = 0; i < cards.length; i++) {
			const dial = getCompletenessDial(page, i);
			await expect(dial).toBeVisible({ timeout: 10_000 });
			const label = (await dial.getAttribute('aria-label')) ?? '';
			expect(label).toMatch(/\d+% complete/);
			const score = parseInt(label.match(/(\d+)%/)?.[1] ?? '0', 10);
			expect(score).toBeGreaterThanOrEqual(0);
			expect(score).toBeLessThanOrEqual(100);
		}

		const firstDial = getCompletenessDial(page, 0);
		expect(
			parseInt((await firstDial.getAttribute('aria-label'))!.match(/(\d+)%/)?.[1] ?? '0', 10),
		).toBeGreaterThanOrEqual(80);
		expect(await firstDial.locator('svg circle').nth(1).getAttribute('stroke')).toBe(
			'rgb(34 197 94)',
		);
		await firstDial.hover();
		const tooltipId = await firstDial.getAttribute('aria-describedby');
		expect(tooltipId).toBeTruthy();
		const tooltip = page.locator(`[role="tooltip"][id="${tooltipId}"]`);
		await expect(tooltip).toBeVisible({ timeout: 5_000 });
		expect(await tooltip.textContent()).toMatch(/Essential|Important|Nice-to-have/);

		const card0 = getGridCard(page, 0);
		await expect(card0).toHaveAttribute('role', 'button');
		expect(await card0.getAttribute('aria-label')).toContain('View details for');
		const classes = (await card0.getAttribute('class')) ?? '';
		expect(classes).toContain('hover:scale');
		expect(classes).toContain('hover:shadow');
		expect(classes).toContain('focus-visible:ring');
		expect(await card0.locator('span.bg-black\\/70').textContent()).toMatch(
			/^(COMPLETE|PARTIAL|INCOMPLETE)-\d+$/,
		);
		expect(
			((await card0.locator('.text-muted-foreground.text-xs').first().textContent()) ?? '').length,
		).toBeGreaterThan(0);

		for (let i = 0; i < 3; i++) {
			const card = getGridCard(page, i);
			await expect(card.locator('span.bg-black\\/70')).toBeVisible();
			const title = card.locator('.font-semibold.text-sm');
			await expect(title).toBeVisible();
			expect(((await title.textContent()) ?? '').length).toBeGreaterThan(0);
		}

		const toggle = page.locator('.inline-flex.rounded-md.border.border-input.p-1');
		await expect(toggle).toBeVisible({ timeout: 10_000 });
		await expect(
			toggle
				.locator('button')
				.filter({ hasText: /detail/i })
				.first(),
		).toBeVisible();
		await expect(
			toggle
				.locator('button')
				.filter({ hasText: /poster/i })
				.first(),
		).toBeVisible();
	});
});

test.describe('Grid Selection Mode and Keyboard Navigation', () => {
	test('supports selection mode toggle, click/reclick, blue ring, counts, shift-range, select-all, and rapid clicks', async ({
		page,
	}) => {
		const selectBtn = page.getByRole('button', { name: /^select$/i }).first();
		await expect(selectBtn).toHaveAttribute('aria-pressed', 'false');
		await expect(getSelectAllButton(page)).not.toBeVisible({ timeout: 3_000 });

		await selectBtn.click();
		await expect(selectBtn).toHaveAttribute('aria-pressed', 'true');
		await expect(getSelectAllButton(page)).toBeVisible({ timeout: 5_000 });

		const card0 = getGridCard(page, 0);
		await expect(card0).toHaveAttribute('role', 'checkbox');
		expect(await card0.getAttribute('aria-label')).toContain('Select');

		await card0.click();
		await expect(card0).toHaveAttribute('aria-checked', 'true');
		expect(await card0.getAttribute('class')).toContain('ring-blue-500');
		await expect(page.getByText('1 selected')).toBeVisible({ timeout: 5_000 });

		await card0.click();
		await expect(card0).toHaveAttribute('aria-checked', 'false');

		await card0.click();
		await getGridCard(page, 2).click({ modifiers: ['Shift'] });
		for (let i = 0; i < 3; i++) {
			await expect(getGridCard(page, i)).toHaveAttribute('aria-checked', 'true', {
				timeout: 5_000,
			});
		}
		await expect(page.getByText('3 selected')).toBeVisible({ timeout: 5_000 });

		await getSelectAllButton(page).click();
		for (let i = 0; i < 5; i++) {
			await expect(getGridCard(page, i)).toHaveAttribute('aria-checked', 'true', {
				timeout: 5_000,
			});
		}
		const deselectAllBtn = page.getByRole('button', { name: /deselect all/i });
		await expect(deselectAllBtn).toBeVisible({ timeout: 5_000 });
		await deselectAllBtn.click();
		for (let i = 0; i < 5; i++) {
			await expect(getGridCard(page, i)).toHaveAttribute('aria-checked', 'false', {
				timeout: 5_000,
			});
		}

		await card0.click();
		await card0.click();
		await card0.click();
		expect(['true', 'false']).toContain(await card0.getAttribute('aria-checked'));

		await selectBtn.click();
		await expect(selectBtn).toHaveAttribute('aria-pressed', 'false');
		await expect(page.getByText(/\d+ selected/)).not.toBeVisible({ timeout: 3_000 });
	});

	test('supports keyboard Space/Enter selection, Tab navigation, and Enter to open detail', async ({
		page,
	}) => {
		const card0 = getGridCard(page, 0);
		await card0.focus();
		await page.keyboard.press('Tab');
		const tag = await page.locator(':focus').evaluate((el) => el.tagName.toLowerCase());
		expect(['div', 'button', 'a']).toContain(tag);

		await enableSelectionMode(page);
		await card0.focus();
		await page.keyboard.press('Space');
		await expect(card0).toHaveAttribute('aria-checked', 'true', { timeout: 5_000 });
		await page.keyboard.press('Space');
		await expect(card0).toHaveAttribute('aria-checked', 'false', { timeout: 5_000 });
		await page.keyboard.press('Enter');
		await expect(card0).toHaveAttribute('aria-checked', 'true', { timeout: 5_000 });

		await page
			.getByRole('button', { name: /^select$/i })
			.first()
			.click();
		await card0.focus();
		await page.keyboard.press('Enter');
		await expect(page.getByText('Movie Metadata')).toBeVisible({ timeout: 5_000 });
	});
});

test.describe('Completeness Filters, Interaction with Selection, and Persistence', () => {
	test('toggles tier filters, styles, empty/restore states, repeated toggles, and persists across view switches', async ({
		page,
	}) => {
		for (const tier of ['Incomplete', 'Partial', 'Complete'] as const) {
			const btn = getCompletenessFilterButton(page, tier);
			await expect(btn).toBeVisible({ timeout: 10_000 });
			expect(await btn.textContent()).toMatch(/\(\d+\)/);
		}

		const incompleteBtn = getCompletenessFilterButton(page, 'Incomplete');
		expect((await incompleteBtn.getAttribute('class')) ?? '').toContain('bg-secondary');
		await incompleteBtn.click();
		expect((await incompleteBtn.getAttribute('class')) ?? '').not.toContain('bg-secondary');
		const filteredCount = (await getGridCards(page)).length;
		expect(filteredCount).toBeLessThan(5);

		await getDetailViewButton(page).click();
		await expect(page.locator('.grid.grid-cols-2.sm\\:grid-cols-3')).not.toBeVisible({
			timeout: 5_000,
		});
		await getGridViewButton(page).click();
		expect((await getGridCards(page)).length).toBe(filteredCount);

		await incompleteBtn.click();
		expect((await getGridCards(page)).length).toBe(5);

		for (const tier of ['Incomplete', 'Partial', 'Complete'] as const) {
			await getCompletenessFilterButton(page, tier).click();
		}
		await expect(page.locator(getGridCardSelector())).toHaveCount(0);
		await getCompletenessFilterButton(page, 'Complete').click();
		expect(await page.locator(getGridCardSelector()).count()).toBeGreaterThan(0);

		await getCompletenessFilterButton(page, 'Incomplete').click();
		await getCompletenessFilterButton(page, 'Partial').click();
		for (let round = 0; round < 2; round++) {
			for (const tier of ['Incomplete', 'Partial', 'Complete'] as const) {
				await getCompletenessFilterButton(page, tier).click();
			}
		}
		await expect(page.locator(getGridCardSelector())).toHaveCount(5);
	});

	test('scopes select-all to filtered cards, preserves selection count when filtering, and keeps selection mode across view switches', async ({
		page,
	}) => {
		const incompleteBtn = getCompletenessFilterButton(page, 'Incomplete');
		await incompleteBtn.click();
		const filteredCount = (await getGridCards(page)).length;
		expect(filteredCount).toBeLessThan(5);

		await enableSelectionMode(page);
		await getSelectAllButton(page).click();
		for (let i = 0; i < filteredCount; i++) {
			await expect(getGridCard(page, i)).toHaveAttribute('aria-checked', 'true', {
				timeout: 5_000,
			});
		}

		await incompleteBtn.click();
		const allCards = await getGridCards(page);
		const checkedCount = (
			await Promise.all(allCards.map((c) => c.getAttribute('aria-checked')))
		).filter((v) => v === 'true').length;
		expect(checkedCount).toBeLessThan(allCards.length);

		await getDetailViewButton(page).click();
		await getGridViewButton(page).click();
		await expect(getGridCard(page, 0)).toHaveAttribute('role', 'checkbox', { timeout: 5_000 });
		await expect(page.getByText(`${checkedCount} selected`)).toBeVisible({ timeout: 5_000 });
	});
});

test.describe('Bulk Exclude and Bulk Rescrape', () => {
	test('handles bulk remove cancel and confirm exclusion', async ({ page }) => {
		await enableSelectionMode(page);
		await getGridCard(page, 0).click();
		await getGridCard(page, 1).click();
		await expect(page.getByText('2 selected')).toBeVisible({ timeout: 5_000 });
		await getGridCard(page, 1).click();

		await getBulkRemoveButton(page).click();
		const dialog = page.locator('[role="alertdialog"]').first();
		await expect(dialog).toBeVisible({ timeout: 5_000 });
		await expect(dialog).toContainText(/exclude/i);
		await dialog
			.getByRole('button', { name: /cancel/i })
			.first()
			.click();
		await expect(getGridCard(page, 0)).toHaveAttribute('aria-checked', 'true', { timeout: 5_000 });

		const countBefore = await page.locator(getGridCardSelector()).count();
		await getBulkRemoveButton(page).click();
		await expect(dialog).toBeVisible({ timeout: 5_000 });
		await dialog
			.getByRole('button', { name: /exclude/i })
			.first()
			.click();
		await expect(page.locator(getGridCardSelector())).toHaveCount(countBefore - 1, {
			timeout: 10_000,
		});
	});

	test('renders bulk rescrape modal controls, presets, scrapers all/none, close buttons, and progress indicator', async ({
		page,
	}) => {
		const modal = await openBulkRescrape(page, 2);
		await expect(page.getByRole('heading', { name: /rescrape 2 movies/i })).toBeVisible({
			timeout: 5_000,
		});
		await expect(modal.getByText(/select scrapers/i)).toBeVisible({ timeout: 5_000 });
		await expect(modal.getByText(/nfo merge strategy/i)).toBeVisible({ timeout: 5_000 });
		await expect(modal.getByText(/priority order/i)).toBeVisible({ timeout: 5_000 });

		for (const name of [
			/conservative/i,
			/^📝 gap fill/i,
			/aggressive/i,
			/prefer nfo/i,
			/prefer scraped/i,
			/preserve existing/i,
			/fill missing only/i,
			/replace all/i,
		]) {
			await expect(modal.getByRole('button', { name })).toBeVisible({ timeout: 5_000 });
		}

		const conservative = modal
			.locator('button')
			.filter({ hasText: /conservative/i })
			.first();
		await conservative.click();
		expect((await conservative.getAttribute('class')) ?? '').toContain('border-primary');

		await modal.getByRole('button', { name: /^none$/i }).click();
		await expect(modal.locator('[role="listitem"]')).toHaveCount(0, { timeout: 3_000 });
		await modal.getByRole('button', { name: /^all$/i }).click();
		expect(await modal.locator('[role="listitem"]').count()).toBeGreaterThan(0);

		await modal
			.getByRole('button', { name: /cancel/i })
			.first()
			.click();
		await expect(modal).not.toBeVisible({ timeout: 3_000 });

		await getBulkRescrapeButton(page).click();
		await expect(modal).toBeVisible({ timeout: 5_000 });
		await modal.locator('button').first().click();
		await expect(modal).not.toBeVisible({ timeout: 3_000 });

		await page.route('**/api/v1/batch/**', async (route) => {
			if (route.request().url().includes('/batch-rescrape')) {
				await new Promise((r) => setTimeout(r, 1500));
				await route.fulfill({
					json: {
						results: [],
						succeeded: 0,
						failed: 0,
						job: {
							id: JOB_ID,
							status: 'completed',
							total_files: 5,
							completed: 5,
							failed: 0,
							operation_count: 0,
							reverted_count: 0,
							excluded: {},
							progress: 100,
							destination: '/output',
							results: {},
							started_at: '2024-01-15T10:00:00Z',
							completed_at: '2024-01-15T10:00:05Z',
							update: false,
						},
					},
				});
			} else {
				await route.continue();
			}
		});
		await getBulkRescrapeButton(page).click();
		await expect(modal).toBeVisible({ timeout: 5_000 });
		await modal
			.getByRole('button', { name: /rescrape/i })
			.last()
			.click();
		await expect(page.getByText(/rescraping/i).first()).toBeVisible({ timeout: 5_000 });
	});
});

test.describe('Detail View Navigation, Rescrape, and Remove', () => {
	test('navigates grid <-> detail, steps prev/next/dropdown, inspects rescrape modal, and removes movie', async ({
		page,
	}) => {
		await openDetail(page);
		expect(page.url()).toContain('/review/');
		await expect(page.locator('.grid.grid-cols-2.sm\\:grid-cols-3')).not.toBeVisible({
			timeout: 5_000,
		});

		const navCard = page.getByTestId('movie-navigation-card');
		await expect(navCard.locator('code').first()).toBeVisible({ timeout: 5_000 });
		await expect(navCard.getByRole('button', { name: /remove/i })).toBeVisible({ timeout: 5_000 });
		await expect(page.getByText(/^1 \/ \d+$/)).toBeVisible({ timeout: 5_000 });
		await expect(page.getByRole('button', { name: /previous/i })).toBeDisabled({ timeout: 5_000 });

		await page.getByRole('button', { name: /next/i }).click();
		await expect(page.getByText(/^2 \/ \d+$/)).toBeVisible({ timeout: 5_000 });

		const pageSelect = page.locator('#movie-page-select');
		await expect(pageSelect).toBeVisible({ timeout: 5_000 });
		await pageSelect.selectOption('3');
		await expect(page.getByText(/^3 \/ \d+$/)).toBeVisible({ timeout: 5_000 });

		const rescrapeBtn = page
			.getByTestId('movie-metadata-card')
			.getByRole('button', { name: /rescrape/i })
			.first();
		await expect(rescrapeBtn).toBeVisible({ timeout: 5_000 });
		await rescrapeBtn.click();
		const modal = getRescrapeModal(page);
		await expect(modal).toBeVisible({ timeout: 5_000 });
		await expect(modal.getByText(/rescrape from file/i)).toBeVisible({ timeout: 5_000 });
		await expect(modal.getByText(/manual search/i)).toBeVisible({ timeout: 5_000 });
		await expect(modal.getByRole('button', { name: /cancel/i })).toBeVisible({ timeout: 5_000 });
		await expect(modal.getByRole('button', { name: /^rescrape$/i })).toBeVisible({
			timeout: 5_000,
		});
		await modal.getByText(/manual search/i).click();
		const searchInput = modal.locator('#manual-search-input');
		await expect(searchInput).toBeVisible({ timeout: 5_000 });
		await searchInput.fill('IPX-999');
		await expect(searchInput).toHaveValue('IPX-999');
		await modal.getByRole('button', { name: /cancel/i }).click();

		await navCard.getByRole('button', { name: /remove/i }).click();
		await expect(page.getByText(/\d+ \/ \d+/).first()).toBeVisible({ timeout: 5_000 });

		await getGridViewButton(page).click();
		expect((await getGridCards(page)).length).toBeGreaterThan(0);
	});
});
