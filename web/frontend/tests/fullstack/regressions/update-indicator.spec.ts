import { expect, test } from '@playwright/test';

interface VersionStatus {
	current: string;
	latest: string;
	update_available: boolean;
	prerelease: boolean;
	checked_at: string;
	source: string;
	error?: string;
}

test.describe('Update indicator: real update.Service + real GitHub API → nav indicator', () => {
	test('GET /api/v1/version returns a well-formed status through the real stack', async ({
		request,
	}) => {
		const resp = await request.get('/api/v1/version', { failOnStatusCode: false });
		expect(resp.ok()).toBeTruthy();
		const status = (await resp.json()) as VersionStatus;
		expect(status.current.length).toBeGreaterThan(0);
		expect(typeof status.update_available).toBe('boolean');
		expect(typeof status.prerelease).toBe('boolean');
		expect(typeof status.source).toBe('string');
		if (!['error', 'disabled', 'none'].includes(status.source)) {
			expect(status.latest).not.toBe('2.6.4');
			expect(status.latest.length).toBeGreaterThan(0);
		}
	});

	test('nav indicator reflects the real version status', async ({ page, request }) => {
		const resp = await request.post('/api/v1/version/check', { failOnStatusCode: false });
		expect(resp.ok()).toBeTruthy();
		const fresh = (await resp.json()) as VersionStatus;
		await page.goto('/jobs');
		await page.waitForLoadState('networkidle');
		const btn = page.locator('button[aria-label="Update available"]');
		if (!fresh.update_available || fresh.source === 'disabled' || fresh.source === 'none') {
			await expect(btn).toHaveCount(0);
			return;
		}
		await expect(btn).toBeVisible();
		await expect(btn).toHaveAttribute('aria-expanded', 'false');
		await btn.click();
		await expect(btn).toHaveAttribute('aria-expanded', 'true');
		const popover = page.locator('[role="dialog"][aria-label="Update details"]');
		await expect(popover).toBeVisible();
		await expect(popover).toContainText(fresh.latest);
		await expect(popover).toContainText(fresh.current);
		if (fresh.prerelease) {
			await expect(popover).toContainText('Prerelease available');
			await expect(popover.locator('span.bg-amber-500\\/15')).toBeVisible();
		} else await expect(popover).toContainText('Update available');
		const link = popover.locator(
			`a[href*="github.com/javinizer/javinizer-go/releases/tag/${fresh.latest}"]`,
		);
		await expect(link).toBeVisible();
		await expect(link).toHaveAttribute('target', '_blank');
		await expect(link).toHaveAttribute('rel', 'noopener noreferrer');
		const cliRow = popover.locator('[data-upgrade-command="cli_binary"]');
		await expect(cliRow).toContainText('javinizer upgrade');
		await expect(cliRow.getByRole('button', { name: /copy/i })).toBeVisible();
		await expect(popover.locator('pre')).toHaveCount(0);
		await expect(popover.getByRole('button', { name: /update.*restart/i })).toHaveCount(0);
		await expect(popover.getByText('Check again')).toBeVisible();
	});
});
