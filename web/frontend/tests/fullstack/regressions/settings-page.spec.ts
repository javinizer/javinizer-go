import { test, expect, type APIRequestContext, type Page } from '@playwright/test';
import { loginAgainstRealBackend } from '../helpers';

const HEADING = 'Settings';
const E2EMOCK_DISPLAY = 'Deterministic E2E mock scraper';

async function navigateToSettings(page: Page): Promise<void> {
	await page.goto('/settings');
	await expect(page.getByRole('heading', { name: HEADING, exact: true })).toBeVisible({
		timeout: 15_000,
	});
}

async function forceVersionCheck(request: APIRequestContext) {
	const resp = await request.post('/api/v1/version/check', { failOnStatusCode: false });
	expect(resp.ok(), 'POST /api/v1/version/check should return 200').toBeTruthy();
	return (await resp.json()) as {
		update_available: boolean;
		latest: string;
		source: string;
		install_environment?: string;
	};
}

test.describe('/settings: real page shell + sections against the e2emock backend', () => {
	test('page renders with collapsible section headers (config loaded)', async ({
		page,
		request,
	}: {
		page: Page;
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);
		await navigateToSettings(page);

		for (const title of ['Server Settings', 'Scraper Settings', 'Metadata Priority']) {
			await expect(page.getByRole('button', { name: new RegExp(`^${title}`) }).first()).toBeVisible(
				{ timeout: 15_000 },
			);
		}
	});

	test('Scraper Settings section expands → renders the e2emock scraper', async ({
		page,
		request,
	}: {
		page: Page;
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);
		await navigateToSettings(page);

		const scraperHeader = page.getByRole('button', { name: /^Scraper Settings/ }).first();
		await expect(scraperHeader).toBeVisible({ timeout: 15_000 });
		await expect(scraperHeader).toHaveAttribute('aria-expanded', 'false');

		await scraperHeader.click();
		await expect(scraperHeader).toHaveAttribute('aria-expanded', 'true');

		await expect(page.getByText('Available Scrapers')).toBeVisible({ timeout: 10_000 });
		await expect(page.getByText(E2EMOCK_DISPLAY)).toBeVisible({
			timeout: 10_000,
		});
	});

	test('Metadata Priority section expands → priority content renders', async ({
		page,
		request,
	}: {
		page: Page;
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);
		await navigateToSettings(page);

		const priorityHeader = page.getByRole('button', { name: /^Metadata Priority/ }).first();
		await expect(priorityHeader).toBeVisible({ timeout: 15_000 });
		await expect(priorityHeader).toHaveAttribute('aria-expanded', 'false');

		await priorityHeader.click();
		await expect(priorityHeader).toHaveAttribute('aria-expanded', 'true');

		await expect(page.getByText(/per-field overrides|primary|metadata/i).first()).toBeVisible({
			timeout: 10_000,
		});

		await priorityHeader.click();
		await expect(priorityHeader).toHaveAttribute('aria-expanded', 'false');
	});

	test('Server Settings “Check for Updates” surfaces the upgrade CTA when an update is found', async ({
		page,
		request,
	}: {
		page: Page;
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);
		await navigateToSettings(page);

		const serverHeader = page.getByRole('button', { name: /^Server Settings/ }).first();
		await expect(serverHeader).toBeVisible({ timeout: 15_000 });
		await serverHeader.click();
		await expect(serverHeader).toHaveAttribute('aria-expanded', 'true');

		const checkButton = page.getByRole('button', { name: /check for updates/i }).first();
		await expect(checkButton).toBeVisible({ timeout: 10_000 });

		await checkButton.click();
		await expect(page.getByText(/checking/i))
			.toBeVisible({ timeout: 5_000 })
			.catch(() => {});
		const fresh = await forceVersionCheck(request);

		const versionBlock = checkButton.locator('xpath=ancestor::div[contains(@class,"bg-muted")]');
		if (fresh.update_available && fresh.source !== 'disabled' && fresh.source !== 'none') {
			const releaseLink = versionBlock.locator(
				'a[href*="github.com/javinizer/javinizer-go/releases"]',
			);
			await expect(releaseLink).toBeVisible({ timeout: 10_000 });
			await expect(releaseLink).toHaveText('View release');
			await expect(versionBlock.getByRole('button', { name: /update.*restart/i })).toHaveCount(0);
		} else {
			await expect(
				versionBlock.locator('a[href*="github.com/javinizer/javinizer-go/releases"]'),
			).toHaveCount(0);
			await expect(versionBlock.getByRole('button', { name: /update.*restart/i })).toHaveCount(0);
		}
	});
});
