import { test, expect, type APIRequestContext, type Page } from '@playwright/test';

interface VersionStatusResponse {
	current: string;
	latest: string;
	update_available: boolean;
	prerelease: boolean;
	checked_at: string;
	source: string;
	error?: string;
}

async function forceCheck(request: APIRequestContext): Promise<VersionStatusResponse> {
	const resp = await request.post('/api/v1/version/check', {
		failOnStatusCode: false,
	});
	expect(resp.ok(), 'POST /api/v1/version/check should return 200').toBeTruthy();
	return (await resp.json()) as VersionStatusResponse;
}

async function getCachedStatus(request: APIRequestContext): Promise<VersionStatusResponse> {
	const resp = await request.get('/api/v1/version', { failOnStatusCode: false });
	expect(resp.ok(), 'GET /api/v1/version should return 200').toBeTruthy();
	return (await resp.json()) as VersionStatusResponse;
}

test.describe('Update indicator: real update.Service + real GitHub API → nav indicator', () => {
	test('GET /api/v1/version returns a well-formed status through the real stack', async ({
		request,
	}: {
		request: APIRequestContext;
	}) => {
		const status = await getCachedStatus(request);

		expect(typeof status.current).toBe('string');
		expect(status.current.length).toBeGreaterThan(0);
		expect(typeof status.update_available).toBe('boolean');
		expect(typeof status.prerelease).toBe('boolean');
		expect(typeof status.source).toBe('string');

		if (status.source !== 'error' && status.source !== 'disabled' && status.source !== 'none') {
			expect(status.latest, 'latest must not be the legacy Python repo version').not.toBe('2.6.4');
			expect(status.latest.length).toBeGreaterThan(0);
		}
	});

	test('nav indicator reflects the real version status', async ({
		page,
		request,
	}: {
		page: Page;
		request: APIRequestContext;
	}) => {
		const fresh = await forceCheck(request);

		await page.goto('/jobs');
		await page.waitForLoadState('domcontentloaded');
		await page.waitForLoadState('networkidle');

		const indicatorButton = page.locator('button[aria-label="Update available"]');

		if (fresh.update_available && fresh.source !== 'disabled' && fresh.source !== 'none') {
			await expect(indicatorButton).toBeVisible();
			await expect(indicatorButton).toHaveAttribute('aria-expanded', 'false');

			await indicatorButton.click();
			await expect(indicatorButton).toHaveAttribute('aria-expanded', 'true');

			const popover = page.locator('[role="dialog"][aria-label="Update details"]');
			await expect(popover).toBeVisible();
			await expect(popover).toContainText(fresh.latest);
			await expect(popover).toContainText(fresh.current);

			if (fresh.prerelease) {
				await expect(popover).toContainText('Prerelease available');
				await expect(popover.locator('span.bg-amber-500\\/15')).toBeVisible();
			} else {
				await expect(popover).toContainText('Update available');
			}

			const releaseLink = popover.locator(
				`a[href*="github.com/javinizer/javinizer-go/releases/tag/${fresh.latest}"]`,
			);
			await expect(releaseLink).toBeVisible();
			await expect(releaseLink).toHaveAttribute('target', '_blank');
			await expect(releaseLink).toHaveAttribute('rel', 'noopener noreferrer');

			const cliRow = popover.locator('[data-upgrade-command="cli_binary"]');
			await expect(cliRow).toBeVisible();
			await expect(cliRow).toContainText('javinizer upgrade');
			await expect(cliRow.getByRole('button', { name: /copy/i })).toBeVisible();
			await expect(popover.locator('pre')).toHaveCount(0);

			await expect(popover.getByRole('button', { name: /update.*restart/i })).toHaveCount(0);

			const checkAgainButton = popover.getByText('Check again');
			await expect(checkAgainButton).toBeVisible();
		} else {
			await expect(indicatorButton).toHaveCount(0);
		}
	});
});
