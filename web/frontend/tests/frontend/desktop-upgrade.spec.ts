import { expect, test, type Page } from '@playwright/test';
import { mockAuthStatus } from './mock-api';
import { mockScraperInfos } from './review-helpers';

const DESKTOP_STATUS = {
	current: 'v1.0.0',
	latest: 'v1.2.0',
	update_available: true,
	prerelease: false,
	checked_at: '2026-07-07T01:00:00Z',
	source: 'cached',
	install_environment: 'desktop',
	upgrade_instructions:
		'Desktop app: click "Update & restart" in the app, or quit the app first, then download the new bundle from https://github.com/javinizer/javinizer-go/releases and replace your existing app.',
} as const;

async function openUpdatePopover(page: Page) {
	await page.goto('/jobs');
	await page.waitForLoadState('domcontentloaded');
	const btn = page.locator('button[aria-label="Update available"]');
	await expect(btn).toBeVisible({ timeout: 10_000 });
	await btn.click();
	const popover = page.locator('[role="dialog"][aria-label="Update details"]');
	await expect(popover).toBeVisible();
	return popover;
}

test.describe('Desktop upgrade CTA + notification (install_environment=desktop)', () => {
	test.beforeEach(async ({ page }) => {
		await mockAuthStatus(page);
		await page.route('**/api/v1/version/check', (r) =>
			r.fulfill({ status: 200, json: { ...DESKTOP_STATUS, source: 'fresh' } }),
		);
		await page.route('**/api/v1/version', (r) =>
			r.request().url().includes('/version/check')
				? r.continue()
				: r.fulfill({ status: 200, json: DESKTOP_STATUS }),
		);
	});

	test('nav popover shows "Update & restart" and hides the instructions text', async ({ page }) => {
		const popover = await openUpdatePopover(page);
		await expect(popover.getByRole('button', { name: /update.*restart/i })).toBeVisible();
		await expect(
			popover.locator('a[href*="github.com/javinizer/javinizer-go/releases"]'),
		).toHaveCount(0);
		await expect(popover.locator('[data-upgrade-commands]')).toHaveCount(0);
		await expect(popover.locator('pre')).toHaveCount(0);
		await expect(popover).toContainText('Desktop app');
	});

	test('nav popover overlays page content (not trapped inside the nav scroll container)', async ({
		page,
	}) => {
		await openUpdatePopover(page);
		const result = await page.evaluate(() => {
			const nav = document.querySelector('nav')!;
			const pop = document.querySelector('[role="dialog"][aria-label="Update details"]')!;
			const nb = nav.getBoundingClientRect(),
				pb = pop.getBoundingClientRect();
			const hit = document.elementFromPoint(pb.left + pb.width / 2, pb.top + pb.height / 2);
			const clipping = new Set(['auto', 'scroll', 'hidden', 'clip']);
			const anyNavChildClips = Array.from(nav.querySelectorAll<HTMLElement>('*')).some((el) => {
				const { overflowY } = getComputedStyle(el);
				return (
					clipping.has(overflowY) && el.clientHeight > 0 && el.scrollHeight > el.clientHeight + 1
				);
			});
			return {
				hitInside: !!hit && pop.contains(hit),
				popoverBottom: pb.bottom,
				navBottom: nb.bottom,
				anyNavChildClips,
			};
		});
		expect(result.popoverBottom).toBeGreaterThan(result.navBottom);
		expect(result.hitInside).toBe(true);
		expect(result.anyNavChildClips).toBe(false);
	});

	test('nav popover (docker env) shows pull + compose rows with per-row copy', async ({
		page,
		context,
	}) => {
		await page.unroute('**/api/v1/version');
		await page.route('**/api/v1/version', (r) =>
			r.request().url().includes('/version/check')
				? r.continue()
				: r.fulfill({
						status: 200,
						json: {
							...DESKTOP_STATUS,
							install_environment: 'docker',
							upgrade_instructions:
								'Running in Docker. Pull the latest image and recreate the container: docker pull ghcr.io/javinizer/javinizer-go:latest',
							upgrade_commands: [
								{
									key: 'docker_pull',
									command: 'docker pull ghcr.io/javinizer/javinizer-go:latest',
								},
								{ key: 'docker_compose', command: 'docker compose pull && docker compose up -d' },
							],
						},
					}),
		);
		const popover = await openUpdatePopover(page);
		await expect(popover).toContainText('Pull the new image, then recreate the container');
		const pullRow = popover.locator('[data-upgrade-command="docker_pull"]');
		const composeRow = popover.locator('[data-upgrade-command="docker_compose"]');
		await expect(pullRow).toContainText('docker pull ghcr.io/javinizer/javinizer-go:latest');
		await expect(pullRow).toContainText('Docker');
		await expect(composeRow).toContainText('docker compose pull && docker compose up -d');
		await expect(composeRow).toContainText('Compose');
		await expect(popover.getByRole('button', { name: /update.*restart/i })).toHaveCount(0);
		await expect(popover.locator('pre')).toHaveCount(0);
		await context.grantPermissions(['clipboard-read', 'clipboard-write']);
		await composeRow.getByRole('button', { name: /copy/i }).click();
		expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(
			'docker compose pull && docker compose up -d',
		);
	});

	test('Settings "Check for Updates" surfaces the "Update & restart" button inline', async ({
		page,
	}) => {
		await page.route('**/api/v1/config', (r) =>
			r.fulfill({
				status: 200,
				json: {
					server: { host: 'localhost', port: 8765 },
					system: {
						version_check_enabled: true,
						version_check_interval_hours: 24,
						temp_dir: 'data/temp',
					},
				},
			}),
		);
		await page.route('**/api/v1/scrapers', (r) =>
			r.fulfill({ status: 200, json: { scrapers: mockScraperInfos } }),
		);
		await page.goto('/settings');
		await expect(page.getByRole('heading', { name: 'Settings', exact: true })).toBeVisible({
			timeout: 15_000,
		});
		const serverHeader = page.getByRole('button', { name: /^Server Settings/ }).first();
		await expect(serverHeader).toBeVisible({ timeout: 15_000 });
		await serverHeader.click();
		await expect(serverHeader).toHaveAttribute('aria-expanded', 'true');
		const checkButton = page.getByRole('button', { name: /check for updates/i }).first();
		await expect(checkButton).toBeVisible({ timeout: 10_000 });
		await checkButton.click();
		const block = checkButton.locator('xpath=ancestor::div[contains(@class,"bg-muted")]');
		await expect(block.getByRole('button', { name: /update.*restart/i })).toBeVisible({
			timeout: 10_000,
		});
		await expect(
			block.locator('a[href*="github.com/javinizer/javinizer-go/releases"]'),
		).toHaveCount(0);
	});
});
