import { expect, test, type Page } from '@playwright/test';
import {
	JOB_ID,
	buildBatchJob,
	enableSelectionMode,
	filterBtn,
	gridCard,
	gridCards,
	GRID_CARD_SEL,
	navigateToReviewPage,
	rescrapeModal,
	switchToGridView,
} from './review-helpers';

const btn = (p: Page, name: RegExp | string, exact = false) =>
	p.getByRole('button', { name, exact });
const dial = (p: Page, i: number) =>
	gridCard(p, i).locator('div[role="img"][aria-label*="complete"]');

test.beforeEach(async ({ page }) => {
	const collision = page.waitForResponse(
		(r) =>
			r.request().method() === 'POST' &&
			new URL(r.url()).pathname === `/api/v1/batch/${JOB_ID}/video-collisions`,
	);
	await navigateToReviewPage(page);
	expect((await collision).ok()).toBe(true);
	await expect(
		page.getByTestId('video-collision-review').locator('[aria-live="polite"]'),
	).toBeVisible();
	await switchToGridView(page);
});

test.describe('Review Grid Cards, Dials, Content, and Header Controls', () => {
	test('renders completeness dials, colors, tooltip, badges, titles, classes, and header controls', async ({
		page,
	}) => {
		await expect(page.getByText('Review & Edit Metadata')).toBeVisible();
		await expect(btn(page, /cancel|close/i).first()).toBeVisible();
		await expect(btn(page, /organize/i).first()).toBeVisible();
		for (const re of [/remove/i, /rescrape/i]) await expect(btn(page, re)).not.toBeVisible();
		const cards = await gridCards(page);
		expect(cards.length).toBe(5);
		for (let i = 0; i < 5; i++) {
			const d = dial(page, i);
			await expect(d).toBeVisible({ timeout: 10_000 });
			const label = (await d.getAttribute('aria-label')) ?? '';
			expect(label).toMatch(/\d+% complete/);
			const score = parseInt(label.match(/(\d+)%/)?.[1] ?? '0', 10);
			expect(score).toBeGreaterThanOrEqual(0);
			expect(score).toBeLessThanOrEqual(100);
		}
		const d0 = dial(page, 0);
		expect(
			parseInt((await d0.getAttribute('aria-label'))!.match(/(\d+)%/)?.[1] ?? '0', 10),
		).toBeGreaterThanOrEqual(80);
		expect(await d0.locator('svg circle').nth(1).getAttribute('stroke')).toBe('rgb(34 197 94)');
		await d0.hover();
		const tip = page.locator(`[role="tooltip"][id="${await d0.getAttribute('aria-describedby')}"]`);
		await expect(tip).toBeVisible();
		expect(await tip.textContent()).toMatch(/Essential|Important|Nice-to-have/);
		const c0 = gridCard(page, 0);
		await expect(c0).toHaveAttribute('role', 'button');
		expect(await c0.getAttribute('aria-label')).toContain('View details for');
		const cls = (await c0.getAttribute('class')) ?? '';
		for (const k of ['hover:scale', 'hover:shadow', 'focus-visible:ring']) expect(cls).toContain(k);
		expect(await c0.locator('span.bg-black\\/70').textContent()).toMatch(
			/^(COMPLETE|PARTIAL|INCOMPLETE)-\d+$/,
		);
		expect(
			((await c0.locator('.text-muted-foreground.text-xs').first().textContent()) ?? '').length,
		).toBeGreaterThan(0);
		for (let i = 0; i < 3; i++) {
			const c = gridCard(page, i);
			await expect(c.locator('span.bg-black\\/70')).toBeVisible();
			const title = c.locator('.font-semibold.text-sm');
			await expect(title).toBeVisible();
			expect(((await title.textContent()) ?? '').length).toBeGreaterThan(0);
		}
		const toggle = page.locator('.inline-flex.rounded-md.border.border-input.p-1');
		await expect(toggle).toBeVisible({ timeout: 10_000 });
		for (const re of [/detail/i, /poster/i])
			await expect(toggle.locator('button').filter({ hasText: re }).first()).toBeVisible();
	});
});

test.describe('Grid Selection Mode and Keyboard Navigation', () => {
	test('supports selection mode toggle, click/reclick, blue ring, counts, shift-range, select-all, and rapid clicks', async ({
		page,
	}) => {
		const selBtn = btn(page, /^select$/i).first();
		const selAll = btn(page, /select all|deselect all/i);
		const expectChecked = async (n: number, val: string) => {
			for (let i = 0; i < n; i++)
				await expect(gridCard(page, i)).toHaveAttribute('aria-checked', val);
		};
		await expect(selBtn).toHaveAttribute('aria-pressed', 'false');
		await expect(selAll).not.toBeVisible();
		await selBtn.click();
		await expect(selBtn).toHaveAttribute('aria-pressed', 'true');
		await expect(selAll).toBeVisible();
		const c0 = gridCard(page, 0);
		await expect(c0).toHaveAttribute('role', 'checkbox');
		expect(await c0.getAttribute('aria-label')).toContain('Select');
		await c0.click();
		await expect(c0).toHaveAttribute('aria-checked', 'true');
		expect(await c0.getAttribute('class')).toContain('ring-blue-500');
		await expect(page.getByText('1 selected')).toBeVisible();
		await c0.click();
		await expect(c0).toHaveAttribute('aria-checked', 'false');
		await c0.click();
		await gridCard(page, 2).click({ modifiers: ['Shift'] });
		await expectChecked(3, 'true');
		await expect(page.getByText('3 selected')).toBeVisible();
		await selAll.click();
		await expectChecked(5, 'true');
		const desel = btn(page, /deselect all/i);
		await expect(desel).toBeVisible();
		await desel.click();
		await expectChecked(5, 'false');
		for (let i = 0; i < 3; i++) await c0.click();
		expect(['true', 'false']).toContain(await c0.getAttribute('aria-checked'));
		await selBtn.click();
		await expect(selBtn).toHaveAttribute('aria-pressed', 'false');
		await expect(page.getByText(/\d+ selected/)).not.toBeVisible();
	});

	test('supports keyboard Space/Enter selection, Tab navigation, and Enter to open detail', async ({
		page,
	}) => {
		const c0 = gridCard(page, 0);
		await c0.focus();
		await page.keyboard.press('Tab');
		expect(['div', 'button', 'a']).toContain(
			await page.locator(':focus').evaluate((el) => el.tagName.toLowerCase()),
		);
		await enableSelectionMode(page);
		await c0.focus();
		for (const [k, v] of [
			['Space', 'true'],
			['Space', 'false'],
			['Enter', 'true'],
		] as const) {
			await page.keyboard.press(k);
			await expect(c0).toHaveAttribute('aria-checked', v);
		}
		await btn(page, /^select$/i)
			.first()
			.click();
		await c0.focus();
		await page.keyboard.press('Enter');
		await expect(page.getByText('Movie Metadata')).toBeVisible();
	});
});

test.describe('Completeness Filters, Interaction with Selection, and Persistence', () => {
	test('toggles tier filters, styles, empty/restore states, repeated toggles, and persists across view switches', async ({
		page,
	}) => {
		const tiers = ['Incomplete', 'Partial', 'Complete'] as const;
		for (const t of tiers) {
			await expect(filterBtn(page, t)).toBeVisible({ timeout: 10_000 });
			expect(await filterBtn(page, t).textContent()).toMatch(/\(\d+\)/);
		}
		const inc = filterBtn(page, 'Incomplete');
		expect((await inc.getAttribute('class')) ?? '').toContain('bg-secondary');
		await inc.click();
		expect((await inc.getAttribute('class')) ?? '').not.toContain('bg-secondary');
		const n = (await gridCards(page)).length;
		expect(n).toBeLessThan(5);
		await btn(page, 'Detail', true).click();
		await expect(page.locator('.grid.grid-cols-2.sm\\:grid-cols-3')).not.toBeVisible();
		await btn(page, /^poster$/i).click();
		expect((await gridCards(page)).length).toBe(n);
		await inc.click();
		expect((await gridCards(page)).length).toBe(5);
		for (const t of tiers) await filterBtn(page, t).click();
		await expect(page.locator(GRID_CARD_SEL)).toHaveCount(0);
		await filterBtn(page, 'Complete').click();
		expect(await page.locator(GRID_CARD_SEL).count()).toBeGreaterThan(0);
		await inc.click();
		await filterBtn(page, 'Partial').click();
		for (let r = 0; r < 2; r++) for (const t of tiers) await filterBtn(page, t).click();
		await expect(page.locator(GRID_CARD_SEL)).toHaveCount(5);
	});

	test('scopes select-all to filtered cards, preserves selection count when filtering, and keeps selection mode across view switches', async ({
		page,
	}) => {
		const inc = filterBtn(page, 'Incomplete');
		await inc.click();
		const n = (await gridCards(page)).length;
		expect(n).toBeLessThan(5);
		await enableSelectionMode(page);
		await btn(page, /select all|deselect all/i).click();
		for (let i = 0; i < n; i++)
			await expect(gridCard(page, i)).toHaveAttribute('aria-checked', 'true');
		await inc.click();
		const all = await gridCards(page);
		const checked = (await Promise.all(all.map((c) => c.getAttribute('aria-checked')))).filter(
			(v) => v === 'true',
		).length;
		expect(checked).toBeLessThan(all.length);
		await btn(page, 'Detail', true).click();
		await btn(page, /^poster$/i).click();
		await expect(gridCard(page, 0)).toHaveAttribute('role', 'checkbox');
		await expect(page.getByText(`${checked} selected`)).toBeVisible();
	});
});

test.describe('Bulk Exclude and Bulk Rescrape', () => {
	test('handles bulk remove cancel and confirm exclusion', async ({ page }) => {
		await enableSelectionMode(page);
		await gridCard(page, 0).click();
		await gridCard(page, 1).click();
		await expect(page.getByText('2 selected')).toBeVisible();
		await gridCard(page, 1).click();
		await btn(page, /remove/i).click();
		const dialog = page.locator('[role="alertdialog"]').first();
		await expect(dialog).toBeVisible();
		await expect(dialog).toContainText(/exclude/i);
		await dialog
			.getByRole('button', { name: /cancel/i })
			.first()
			.click();
		await expect(gridCard(page, 0)).toHaveAttribute('aria-checked', 'true');
		const before = await page.locator(GRID_CARD_SEL).count();
		await btn(page, /remove/i).click();
		await expect(dialog).toBeVisible();
		await dialog
			.getByRole('button', { name: /exclude/i })
			.first()
			.click();
		await expect(page.locator(GRID_CARD_SEL)).toHaveCount(before - 1, { timeout: 10_000 });
	});

	test('renders bulk rescrape modal controls, presets, scrapers all/none, close buttons, and progress indicator', async ({
		page,
	}) => {
		await enableSelectionMode(page);
		await gridCard(page, 0).click();
		await gridCard(page, 1).click();
		const open = btn(page, /rescrape/i);
		await open.click();
		const modal = rescrapeModal(page);
		await expect(modal).toBeVisible();
		await expect(page.getByRole('heading', { name: /rescrape 2 movies/i })).toBeVisible();
		for (const re of [/select scrapers/i, /nfo merge strategy/i, /priority order/i])
			await expect(modal.getByText(re)).toBeVisible();
		for (const re of [
			/conservative/i,
			/^📝 gap fill/i,
			/aggressive/i,
			/prefer nfo/i,
			/prefer scraped/i,
			/preserve existing/i,
			/fill missing only/i,
			/replace all/i,
		])
			await expect(modal.getByRole('button', { name: re })).toBeVisible();
		const cons = modal
			.locator('button')
			.filter({ hasText: /conservative/i })
			.first();
		await cons.click();
		expect((await cons.getAttribute('class')) ?? '').toContain('border-primary');
		await modal.getByRole('button', { name: /^none$/i }).click();
		await expect(modal.locator('[role="listitem"]')).toHaveCount(0);
		await modal.getByRole('button', { name: /^all$/i }).click();
		expect(await modal.locator('[role="listitem"]').count()).toBeGreaterThan(0);
		await modal
			.getByRole('button', { name: /cancel/i })
			.first()
			.click();
		await expect(modal).not.toBeVisible();
		await open.click();
		await expect(modal).toBeVisible();
		await modal.locator('button').first().click();
		await expect(modal).not.toBeVisible();
		await page.route('**/api/v1/batch/**', async (route) => {
			if (!route.request().url().includes('/batch-rescrape')) return route.continue();
			await new Promise((r) => setTimeout(r, 1500));
			await route.fulfill({
				json: { results: [], succeeded: 0, failed: 0, job: { ...buildBatchJob(), results: {} } },
			});
		});
		await open.click();
		await expect(modal).toBeVisible();
		await modal
			.getByRole('button', { name: /rescrape/i })
			.last()
			.click();
		await expect(page.getByText(/rescraping/i).first()).toBeVisible();
	});
});

test.describe('Detail View Navigation, Rescrape, and Remove', () => {
	test('navigates grid <-> detail, steps prev/next/dropdown, inspects rescrape modal, and removes movie', async ({
		page,
	}) => {
		await gridCard(page, 0).click();
		await expect(page.getByText('Movie Metadata')).toBeVisible();
		expect(page.url()).toContain('/review/');
		await expect(page.locator('.grid.grid-cols-2.sm\\:grid-cols-3')).not.toBeVisible();
		const nav = page.getByTestId('movie-navigation-card');
		await expect(nav.locator('code').first()).toBeVisible();
		await expect(nav.getByRole('button', { name: /remove/i })).toBeVisible();
		await expect(page.getByText(/^1 \/ \d+$/)).toBeVisible();
		await expect(btn(page, /previous/i)).toBeDisabled();
		await btn(page, /next/i).click();
		await expect(page.getByText(/^2 \/ \d+$/)).toBeVisible();
		const sel = page.locator('#movie-page-select');
		await expect(sel).toBeVisible();
		await sel.selectOption('3');
		await expect(page.getByText(/^3 \/ \d+$/)).toBeVisible();
		await page
			.getByTestId('movie-metadata-card')
			.getByRole('button', { name: /rescrape/i })
			.first()
			.click();
		const modal = rescrapeModal(page);
		await expect(modal).toBeVisible();
		for (const re of [/rescrape from file/i, /manual search/i])
			await expect(modal.getByText(re)).toBeVisible();
		for (const re of [/cancel/i, /^rescrape$/i])
			await expect(modal.getByRole('button', { name: re })).toBeVisible();
		await modal.getByText(/manual search/i).click();
		const input = modal.locator('#manual-search-input');
		await expect(input).toBeVisible();
		await input.fill('IPX-999');
		await expect(input).toHaveValue('IPX-999');
		await modal.getByRole('button', { name: /cancel/i }).click();
		await nav.getByRole('button', { name: /remove/i }).click();
		await expect(page.getByText(/\d+ \/ \d+/).first()).toBeVisible();
		await btn(page, /^poster$/i).click();
		expect((await gridCards(page)).length).toBeGreaterThan(0);
	});
});
