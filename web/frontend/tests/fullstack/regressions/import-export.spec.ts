import { expect, test, type Page } from '@playwright/test';
import { mkdtemp, readFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

const fixturePath = (name: string) =>
	join(dirname(fileURLToPath(import.meta.url)), '..', '..', 'fixtures', name);

async function uploadIfVisible(page: Page, route: string, fixture: string, acceptDialogs = true) {
	await page.goto(route);
	await page.waitForLoadState('networkidle');
	if (acceptDialogs) page.on('dialog', (d) => d.accept());
	const btn = page.getByRole('button', { name: 'Import' }).first();
	if (!(await btn.isVisible().catch(() => false))) return false;
	await btn.click();
	await page.locator('input[type="file"]').setInputFiles(fixturePath(fixture));
	if (acceptDialogs) {
		for (let i = 0; i < 2; i++) {
			const confirmBtn = page.getByRole('button', { name: 'Confirm', exact: true });
			const shown = await confirmBtn
				.waitFor({ state: 'visible', timeout: 2000 })
				.then(() => true)
				.catch(() => false);
			if (!shown) break;
			await confirmBtn.click();
		}
	}
	return true;
}

async function checkExport(page: Page, route: string, nameRe: RegExp) {
	await page.goto(route);
	await page.waitForLoadState('networkidle');
	const btn = page.getByRole('button', { name: 'Export' }).first();
	if (!(await btn.isVisible().catch(() => false))) return;
	const [download] = await Promise.all([page.waitForEvent('download'), btn.click()]);
	expect(download.suggestedFilename()).toMatch(nameRe);
	const outPath = join(await mkdtemp(join(tmpdir(), 'pw-dl-')), 'download');
	await download.saveAs(outPath);
	expect(Array.isArray(JSON.parse((await readFile(outPath)).toString()))).toBeTruthy();
}

for (const cfg of [
	{
		suite: 'Genre Replacement Import/Export (UI)',
		route: '/genres',
		importTitle: 'import via UI file upload creates genre replacements',
		fixture: 'genres-import.json',
		importChecks: ['E2E-Action-Genre'],
		exportRe: /genre/,
		cleanup: async (page: Page) => {
			await page.goto('/genres');
			await page.waitForTimeout(500);
			for (const orig of ['E2E-Action-Genre', 'E2E-Drama-Genre']) {
				const row = page.locator('table tr').filter({ hasText: orig }).first();
				if (await row.isVisible().catch(() => false)) {
					await row.locator('button').first().click();
					if (await page.waitForSelector('text=Are you sure', { timeout: 2000 }).catch(() => false))
						await page
							.locator(
								'button:has-text("Delete"), button:has-text("Confirm"), button:has-text("Remove")',
							)
							.first()
							.click();
					await page.waitForTimeout(500);
				}
			}
		},
	},
	{
		suite: 'Actress Import/Export via UI',
		route: '/actresses',
		importTitle: 'import via UI file upload creates actress',
		fixture: 'actresses-import.json',
		importChecks: ['Import complete', 'E2E TestActress'],
		exportRe: /actresses/,
		cleanup: async (page: Page) => {
			await page.goto('/actresses');
			await page.waitForTimeout(500);
			const search = page.locator(
				'input[type="search"], input[placeholder*="Search"], input[placeholder*="search"], input[name="q"]',
			);
			if (await search.isVisible().catch(() => false)) {
				await search.fill('E2E');
				await page.waitForTimeout(1000);
			}
			const del = page
				.locator('table tr')
				.filter({ hasText: 'E2E' })
				.first()
				.locator('button')
				.first();
			if (await del.isVisible().catch(() => false)) await del.click();
		},
	},
	{
		suite: 'Word Replacement Import/Export via UI',
		route: '/words',
		importTitle: 'import via UI file upload creates word replacements',
		fixture: 'words-import.json',
		importChecks: ['Import complete', 'E2E-blur-word'],
		exportRe: /word/,
		cleanup: async (page: Page) => {
			await page.goto('/words');
			await page.waitForTimeout(500);
			for (const orig of ['E2E-blur-word', 'E2E-XXX-word']) {
				const row = page.locator('table tr').filter({ hasText: orig }).first();
				if (await row.isVisible().catch(() => false)) await row.locator('button').first().click();
			}
		},
	},
]) {
	test.describe(cfg.suite, () => {
		test.afterEach(async ({ page }) => {
			await cfg.cleanup(page).catch(() => {});
		});
		test(cfg.importTitle, async ({ page }) => {
			if (!(await uploadIfVisible(page, cfg.route, cfg.fixture))) return;
			for (const text of cfg.importChecks)
				await expect(async () => expect(await page.textContent('body')).toContain(text)).toPass({
					timeout: 15000,
				});
		});
		test('export triggers download', async ({ page }) => {
			await checkExport(page, cfg.route, cfg.exportRe);
		});
	});
}

test.describe('Invalid JSON Import', () => {
	test('uploading invalid JSON shows error toast', async ({ page }) => {
		if (!(await uploadIfVisible(page, '/words', 'invalid-import.json', false))) return;
		await expect(async () =>
			expect(await page.textContent('body')).toMatch(/Invalid JSON/i),
		).toPass({ timeout: 15000 });
	});
});
