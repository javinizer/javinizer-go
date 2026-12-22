import { test, expect, type Page } from '@playwright/test';

async function mockAuth(page: Page) {
	await page.route('**/api/v1/auth/status', (route) =>
		route.fulfill({
			status: 200,
			json: { initialized: true, authenticated: true, username: 'admin' },
		}),
	);
}

const ABSENT = {
	present: false,
	running: false,
	path: '/data/r18dev/r18dev_dump.db',
	enabled: true,
};

const PRESENT = {
	present: true,
	running: false,
	row_count: 1,
	path: '/data/r18dev/r18dev_dump.db',
	size_bytes: 123456,
	source_url: 'r18dotdev_dump_2026-09-20.sql.gz',
	source_date: '2026-09-20',
	imported_at: '2026-09-27T00:00:00Z',
	enabled: true,
};

async function mockConfig(page: Page) {
	await page.route('**/api/v1/config**', (route) => {
		if (route.request().method() === 'GET') {
			return route.fulfill({
				status: 200,
				json: { metadata: { r18dev_dump: { enabled: true } } },
			});
		}
		return route.fulfill({ status: 200, json: {} });
	});
}

test('dump toggle preserves saved settings and Save Changes writes the draft', async ({ page }) => {
	await mockAuth(page);
	const initial = { enabled: true, path: 'dump.db', lookup_strategy: 'legacy', max_age_days: 30 };
	let saved = initial;
	await page.route('**/api/v1/config', (route) => {
		if (route.request().method() !== 'GET')
			saved = route.request().postDataJSON().metadata.r18dev_dump;
		return route.fulfill({ json: { metadata: { r18dev_dump: saved } } });
	});
	await page.route('**/api/v1/r18dev/dump/status', (route) =>
		route.fulfill({ json: { ...ABSENT, enabled: saved.enabled } }),
	);
	await page.goto('/settings');
	await page
		.getByRole('button', { name: /r18\.dev Dump/i })
		.first()
		.click();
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
		await mockAuth(page);
		await mockConfig(page);
		let uploaded = false;
		await page.route('**/api/v1/r18dev/dump/upload', async (route) => {
			expect(route.request().method()).toBe('POST');
			const ct = route.request().headers()['content-type'] ?? '';
			expect(ct).toMatch(/^multipart\/form-data; boundary=/);
			uploaded = true;
			await route.fulfill({ status: 202, json: { message: 'upload staged' } });
		});
		await page.route('**/api/v1/r18dev/dump/status', async (route) => {
			await route.fulfill({ status: 200, json: uploaded ? PRESENT : ABSENT });
		});

		await page.goto('/settings');
		await page.waitForLoadState('domcontentloaded');

		const sectionToggle = page.getByRole('button', { name: /r18\.dev Dump/i }).first();
		await expect(sectionToggle).toBeVisible({ timeout: 15_000 });
		await sectionToggle.click();

		const fileInput = page.locator('input[type="file"]');
		await expect(fileInput).toHaveCount(1);

		const file = {
			name: 'r18dotdev_dump_2026-09-20.sql.gz',
			mimeType: 'application/gzip',
			buffer: Buffer.from('pretend-gzip'),
		};
		await fileInput.setInputFiles(file);

		await expect(page.getByText('Dump is present and ready')).toBeVisible({ timeout: 15_000 });
		await expect(page.getByText('2026-09-20')).toBeVisible();
		expect(uploaded).toBe(true);
	});

	test('synchronous 400 renders the server message verbatim', async ({ page }) => {
		await mockAuth(page);
		await mockConfig(page);
		await page.route('**/api/v1/r18dev/dump/upload', async (route) => {
			await route.fulfill({ status: 400, json: { error: 'multipart: no file part' } });
		});
		await page.route('**/api/v1/r18dev/dump/status', async (route) => {
			await route.fulfill({ status: 200, json: ABSENT });
		});

		await page.goto('/settings');
		await page.waitForLoadState('domcontentloaded');

		const sectionToggle = page.getByRole('button', { name: /r18\.dev Dump/i }).first();
		await expect(sectionToggle).toBeVisible({ timeout: 15_000 });
		await sectionToggle.click();

		await page.locator('input[type="file"]').setInputFiles({
			name: 'junk.bin',
			mimeType: 'application/octet-stream',
			buffer: Buffer.from('x'),
		});

		await expect(page.getByText('multipart: no file part')).toBeVisible({ timeout: 10_000 });
	});
});
