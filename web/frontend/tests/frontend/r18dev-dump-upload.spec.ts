import { expect, test, type Page } from '@playwright/test';
import { mockAuthStatus } from './mock-api';

const ABSENT = {
	present: false,
	running: false,
	path: '/data/r18dev/r18dev_dump.db',
	enabled: true,
};
const PRESENT = {
	...ABSENT,
	present: true,
	row_count: 1,
	size_bytes: 123456,
	source_url: 'r18dotdev_dump_2026-09-20.sql.gz',
	source_date: '2026-09-20',
	imported_at: '2026-09-27T00:00:00Z',
};
const mockConfig = (page: Page) =>
	page.route('**/api/v1/config**', (r) =>
		r.fulfill({
			status: 200,
			json: r.request().method() === 'GET' ? { metadata: { r18dev_dump: { enabled: true } } } : {},
		}),
	);
async function openDumpSection(page: Page) {
	await page.goto('/settings');
	await page.waitForLoadState('domcontentloaded');
	const toggle = page.getByRole('button', { name: /r18\.dev Dump/i }).first();
	await expect(toggle).toBeVisible({ timeout: 15_000 });
	await toggle.click();
}

test('dump toggle preserves saved settings and Save Changes writes the draft', async ({ page }) => {
	await mockAuthStatus(page);
	const initial = { enabled: true, path: 'dump.db', lookup_strategy: 'legacy', max_age_days: 30 };
	let saved = initial;
	await page.route('**/api/v1/config', (r) => {
		if (r.request().method() !== 'GET') saved = r.request().postDataJSON().metadata.r18dev_dump;
		return r.fulfill({ json: { metadata: { r18dev_dump: saved } } });
	});
	await page.route('**/api/v1/r18dev/dump/status', (r) =>
		r.fulfill({ json: { ...ABSENT, enabled: saved.enabled } }),
	);
	await openDumpSection(page);
	await page.getByLabel('Lookup strategy').selectOption('balanced');
	await page.getByLabel('Maximum dump age').fill('7');
	await page.getByRole('switch', { name: 'Use r18.dev Dump' }).click();
	await expect.poll(() => saved).toEqual({ ...initial, enabled: false });
	await page.getByRole('button', { name: 'Save Changes' }).click();
	await expect
		.poll(() => saved)
		.toEqual({ ...initial, enabled: false, lookup_strategy: 'balanced', max_age_days: 7 });
});

test.describe('r18dev dump manual upload', () => {
	test('upload happy path: multipart post, then present status with filename provenance', async ({
		page,
	}) => {
		await mockAuthStatus(page);
		await mockConfig(page);
		let uploaded = false;
		await page.route('**/api/v1/r18dev/dump/upload', async (r) => {
			expect(r.request().method()).toBe('POST');
			expect(r.request().headers()['content-type'] ?? '').toMatch(
				/^multipart\/form-data; boundary=/,
			);
			uploaded = true;
			await r.fulfill({ status: 202, json: { message: 'upload staged' } });
		});
		await page.route('**/api/v1/r18dev/dump/status', (r) =>
			r.fulfill({ status: 200, json: uploaded ? PRESENT : ABSENT }),
		);
		await openDumpSection(page);
		const input = page.locator('input[type="file"]');
		await expect(input).toHaveCount(1);
		await input.setInputFiles({
			name: 'r18dotdev_dump_2026-09-20.sql.gz',
			mimeType: 'application/gzip',
			buffer: Buffer.from('pretend-gzip'),
		});
		await expect(page.getByText('Dump is present and ready')).toBeVisible({ timeout: 15_000 });
		await expect(page.getByText('2026-09-20')).toBeVisible();
		expect(uploaded).toBe(true);
	});

	test('synchronous 400 renders the server message verbatim', async ({ page }) => {
		await mockAuthStatus(page);
		await mockConfig(page);
		await page.route('**/api/v1/r18dev/dump/upload', (r) =>
			r.fulfill({ status: 400, json: { error: 'multipart: no file part' } }),
		);
		await page.route('**/api/v1/r18dev/dump/status', (r) =>
			r.fulfill({ status: 200, json: ABSENT }),
		);
		await openDumpSection(page);
		await page.locator('input[type="file"]').setInputFiles({
			name: 'junk.bin',
			mimeType: 'application/octet-stream',
			buffer: Buffer.from('x'),
		});
		await expect(page.getByText('multipart: no file part')).toBeVisible({ timeout: 10_000 });
	});
});
