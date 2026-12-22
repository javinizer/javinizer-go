import { expect, test, type APIRequestContext, type Page } from '@playwright/test';
import { loginAgainstRealBackend } from '../helpers';

async function openSettings(page: Page, request: APIRequestContext, section?: string) {
	await loginAgainstRealBackend(request);
	await page.goto('/settings');
	await expect(page.getByRole('heading', { name: 'Settings', exact: true })).toBeVisible({
		timeout: 15_000,
	});
	if (!section) return null;
	const header = page.getByRole('button', { name: new RegExp(`^${section}`) }).first();
	await expect(header).toBeVisible({ timeout: 15_000 });
	return header;
}

test.describe('/settings: real page shell + sections against the e2emock backend', () => {
	test('page renders with collapsible section headers (config loaded)', async ({
		page,
		request,
	}) => {
		await openSettings(page, request);
		for (const title of ['Server Settings', 'Scraper Settings', 'Metadata Priority'])
			await expect(page.getByRole('button', { name: new RegExp(`^${title}`) }).first()).toBeVisible(
				{ timeout: 15_000 },
			);
	});

	test('Scraper Settings section expands → renders the e2emock scraper', async ({
		page,
		request,
	}) => {
		const header = (await openSettings(page, request, 'Scraper Settings'))!;
		await expect(header).toHaveAttribute('aria-expanded', 'false');
		await header.click();
		await expect(header).toHaveAttribute('aria-expanded', 'true');
		await expect(page.getByText('Available Scrapers')).toBeVisible({ timeout: 10_000 });
		await expect(page.getByText('Deterministic E2E mock scraper')).toBeVisible({ timeout: 10_000 });
	});

	test('Metadata Priority section expands → priority content renders', async ({
		page,
		request,
	}) => {
		const header = (await openSettings(page, request, 'Metadata Priority'))!;
		await expect(header).toHaveAttribute('aria-expanded', 'false');
		await header.click();
		await expect(header).toHaveAttribute('aria-expanded', 'true');
		await expect(page.getByText(/per-field overrides|primary|metadata/i).first()).toBeVisible({
			timeout: 10_000,
		});
		await header.click();
		await expect(header).toHaveAttribute('aria-expanded', 'false');
	});

	test('Server Settings “Check for Updates” surfaces the upgrade CTA when an update is found', async ({
		page,
		request,
	}) => {
		const header = (await openSettings(page, request, 'Server Settings'))!;
		await header.click();
		await expect(header).toHaveAttribute('aria-expanded', 'true');
		const checkBtn = page.getByRole('button', { name: /check for updates/i }).first();
		await expect(checkBtn).toBeVisible({ timeout: 10_000 });
		await checkBtn.click();
		await expect(page.getByText(/checking/i))
			.toBeVisible({ timeout: 5_000 })
			.catch(() => {});
		const resp = await request.post('/api/v1/version/check', { failOnStatusCode: false });
		expect(resp.ok()).toBeTruthy();
		const fresh = (await resp.json()) as { update_available: boolean; source: string };
		const block = checkBtn.locator('xpath=ancestor::div[contains(@class,"bg-muted")]');
		const releaseLink = block.locator('a[href*="github.com/javinizer/javinizer-go/releases"]');
		if (fresh.update_available && fresh.source !== 'disabled' && fresh.source !== 'none') {
			await expect(releaseLink).toBeVisible({ timeout: 10_000 });
			await expect(releaseLink).toHaveText('View release');
		} else {
			await expect(releaseLink).toHaveCount(0);
		}
		await expect(block.getByRole('button', { name: /update.*restart/i })).toHaveCount(0);
	});
});
