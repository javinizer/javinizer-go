import { test, expect, type Page } from '@playwright/test';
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
		'Desktop app: click "Update & restart" in the app, or quit the app first, ' +
		'then download the new bundle from https://github.com/javinizer/javinizer-go/releases ' +
		'and replace your existing app.',
} as const;

async function mockAuth(page: Page) {
	await page.route('**/api/v1/auth/status', (route) =>
		route.fulfill({
			status: 200,
			json: { initialized: true, authenticated: true, username: 'admin' },
		}),
	);
}

async function mockDesktopVersion(page: Page) {
	await page.route('**/api/v1/version/check', async (route) => {
		await route.fulfill({ status: 200, json: { ...DESKTOP_STATUS, source: 'fresh' } });
	});
	await page.route('**/api/v1/version', async (route) => {
		if (route.request().url().includes('/version/check')) {
			await route.continue();
			return;
		}
		await route.fulfill({ status: 200, json: DESKTOP_STATUS });
	});
}

test.describe('Desktop upgrade CTA + notification (install_environment=desktop)', () => {
	test.beforeEach(async ({ page }) => {
		await mockAuth(page);
		await mockDesktopVersion(page);
	});

	test('nav popover shows "Update & restart" and hides the instructions text', async ({
		page,
	}: {
		page: Page;
	}) => {
		await page.goto('/jobs');
		await page.waitForLoadState('domcontentloaded');

		const indicatorButton = page.locator('button[aria-label="Update available"]');
		await expect(indicatorButton).toBeVisible({ timeout: 10_000 });
		await indicatorButton.click();

		const popover = page.locator('[role="dialog"][aria-label="Update details"]');
		await expect(popover).toBeVisible();

		const upgradeButton = popover.getByRole('button', { name: /update.*restart/i });
		await expect(upgradeButton).toBeVisible();
		await expect(
			popover.locator('a[href*="github.com/javinizer/javinizer-go/releases"]'),
		).toHaveCount(0);

		await expect(popover.locator('[data-upgrade-commands]')).toHaveCount(0);
		await expect(popover.locator('pre')).toHaveCount(0);

		await expect(popover).toContainText('Desktop app');
	});

	test('nav popover overlays page content (not trapped inside the nav scroll container)', async ({
		page,
	}: {
		page: Page;
	}) => {
		await page.goto('/jobs');
		await page.waitForLoadState('domcontentloaded');

		const indicatorButton = page.locator('button[aria-label="Update available"]');
		await expect(indicatorButton).toBeVisible({ timeout: 10_000 });
		await indicatorButton.click();

		const popover = page.locator('[role="dialog"][aria-label="Update details"]');
		await expect(popover).toBeVisible();

		const { hitInside, popoverBottom, navBottom } = await page.evaluate(() => {
			const nav = document.querySelector('nav');
			if (!nav) throw new Error('nav not found');
			const pop = document.querySelector('[role="dialog"][aria-label="Update details"]');
			if (!pop) throw new Error('popover not found');
			const nb = nav.getBoundingClientRect();
			const pb = pop.getBoundingClientRect();
			const hit = document.elementFromPoint(pb.left + pb.width / 2, pb.top + pb.height / 2);
			return {
				hitInside: hit ? pop.contains(hit) : false,
				popoverBottom: pb.bottom,
				navBottom: nb.bottom,
			};
		});
		expect(popoverBottom, 'popover should extend below the 64px nav row').toBeGreaterThan(
			navBottom,
		);
		expect(
			hitInside,
			'popover center must be hit-testable (not clipped by an overflow ancestor)',
		).toBe(true);

		const anyNavChildClips = await page.evaluate(() => {
			const nav = document.querySelector('nav');
			if (!nav) throw new Error('nav not found');
			const clipping = new Set(['auto', 'scroll', 'hidden', 'clip']);
			return Array.from(nav.querySelectorAll<HTMLElement>('*')).some((el) => {
				const { overflowY } = getComputedStyle(el);
				return (
					clipping.has(overflowY) && el.clientHeight > 0 && el.scrollHeight > el.clientHeight + 1
				);
			});
		});
		expect(
			anyNavChildClips,
			'no element inside the nav should vertically clip when the popover opens',
		).toBe(false);
	});

	test('nav popover (docker env) shows pull + compose rows with per-row copy', async ({
		page,
		context,
	}: {
		page: Page;
		context: import('@playwright/test').BrowserContext;
	}) => {
		await page.unroute('**/api/v1/version');
		await page.route('**/api/v1/version', async (route) => {
			if (route.request().url().includes('/version/check')) {
				await route.continue();
				return;
			}
			await route.fulfill({
				status: 200,
				json: {
					current: 'v1.0.0',
					latest: 'v1.2.0',
					update_available: true,
					prerelease: false,
					checked_at: '2026-07-07T01:00:00Z',
					source: 'cached',
					install_environment: 'docker',
					upgrade_instructions:
						'Running in Docker. Pull the latest image and recreate the container: ' +
						'docker pull ghcr.io/javinizer/javinizer-go:latest',
					upgrade_commands: [
						{ key: 'docker_pull', command: 'docker pull ghcr.io/javinizer/javinizer-go:latest' },
						{ key: 'docker_compose', command: 'docker compose pull && docker compose up -d' },
					],
				},
			});
		});

		await page.goto('/jobs');
		await page.waitForLoadState('domcontentloaded');

		const indicatorButton = page.locator('button[aria-label="Update available"]');
		await expect(indicatorButton).toBeVisible({ timeout: 10_000 });
		await indicatorButton.click();

		const popover = page.locator('[role="dialog"][aria-label="Update details"]');
		await expect(popover).toBeVisible();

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
		const clipboard = await page.evaluate(() => navigator.clipboard.readText());
		expect(clipboard).toBe('docker compose pull && docker compose up -d');
	});

	test('Settings "Check for Updates" surfaces the "Update & restart" button inline', async ({
		page,
	}: {
		page: Page;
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

		const versionBlock = checkButton.locator('xpath=ancestor::div[contains(@class,"bg-muted")]');
		const upgradeButton = versionBlock.getByRole('button', { name: /update.*restart/i });
		await expect(upgradeButton).toBeVisible({ timeout: 10_000 });

		await expect(
			versionBlock.locator('a[href*="github.com/javinizer/javinizer-go/releases"]'),
		).toHaveCount(0);
	});
});
