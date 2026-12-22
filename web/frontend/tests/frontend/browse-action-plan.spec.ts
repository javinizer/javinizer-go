import { expect, test } from '@playwright/test';
import { mockBrowseApp } from './mock-api';
import { setupMockRoutes } from './review-helpers';

test.describe('Browse canonical action plan', () => {
	test.beforeEach(async ({ page }) => {
		await mockBrowseApp(page);
		await page.goto('/browse');
		await page.waitForLoadState('networkidle');
	});

	test('keeps the username-adjacent settings menu outside the scrolling nav clip', async ({
		page,
	}) => {
		const settings = page.getByRole('button', { name: 'Settings' });
		await settings.click();
		await expect(settings).toHaveAttribute('aria-expanded', 'true');
		const menu = page.locator('#navigation-settings-menu');
		await expect(menu).toBeVisible();
		await expect(menu.getByRole('link', { name: 'Logs' })).toBeVisible();
		await page.waitForTimeout(250);
		const g = await page.evaluate(() => {
			const trigger = document.querySelector('nav button[aria-label="Settings"]')!;
			const mr = document.getElementById('navigation-settings-menu')!.getBoundingClientRect();
			const nr = document.querySelector('nav')!.getBoundingClientRect();
			return {
				insideScroller: !!trigger.closest('.overflow-x-auto'),
				width: mr.width,
				height: mr.height,
				bottom: mr.bottom,
				navBottom: nr.bottom,
			};
		});
		expect(g.insideScroller).toBe(false);
		expect(g.width).toBeGreaterThan(100);
		expect(g.height).toBeGreaterThan(80);
		expect(g.bottom).toBeGreaterThan(g.navBottom + 80);
		await page.keyboard.press('Escape');
		await expect(menu).toHaveCount(0);
	});

	test('covers four operations, contextual controls, summary, and destructive replacement', async ({
		page,
	}) => {
		await expect(
			page.getByRole('radio', {
				name: /Organize into another location|Rename in place|Rename video file only|Leave video files in place/,
			}),
		).toHaveCount(4);
		await expect(page.getByRole('radio', { name: /Organize into another location/ })).toBeChecked();
		const dest = page.getByPlaceholder('Enter destination path (e.g., /path/to/output)');
		await expect(dest).toBeVisible();
		await page.getByText('Rename in place', { exact: true }).click();
		await expect(dest).toHaveCount(0);
		await expect(page.getByRole('radio', { name: 'Replace existing' })).toHaveCount(0);
		await expect(
			page.getByText('Rename videos and eligible dedicated folders in place', { exact: true }),
		).toBeVisible();
		const renameOnly = page.getByRole('radio', { name: /Rename video file only/ });
		await page.getByText('Rename video file only', { exact: true }).click();
		await expect(renameOnly).toBeChecked();
		await expect(
			page.getByText('Rename videos without renaming their containing folders.', { exact: true }),
		).toBeVisible();
		renameOnly.focus();
		await renameOnly.press('ArrowRight');
		await expect(page.getByRole('radio', { name: /Leave video files in place/ })).toBeChecked();
		await expect(page.getByRole('radio', { name: 'Replace existing' })).toBeVisible();
		await expect(page.getByText('Existing metadata merge')).toBeVisible();
		await page.getByText('Replace existing', { exact: true }).click();
		await expect(
			page.getByText('Replace existing enabled media (destructive)', { exact: true }),
		).toBeVisible();
		await expect(page.getByRole('heading', { name: 'This operation will…' })).toBeVisible();
	});

	test('preserves the plan through Manual and keeps compact confirmation usable at 320px', async ({
		page,
	}) => {
		await page.setViewportSize({ width: 320, height: 700 });
		await page.getByText('Leave video files in place', { exact: true }).click();
		await page.getByText('Replace existing', { exact: true }).click();
		await expect(page.getByRole('radio', { name: 'Replace existing' })).toBeChecked();
		await page.getByRole('button', { name: /IPX-123\.mp4/ }).click();
		const optionsButton = page.getByRole('button', { name: /^Options$/ });
		await optionsButton.click();
		await expect(optionsButton).toHaveAttribute('aria-expanded', 'true');
		await expect(page.getByRole('region', { name: 'Options' })).toBeVisible();
		const mg = await page.evaluate(() => {
			const pr = document.getElementById('browse-options-panel')!.getBoundingClientRect();
			const br = document
				.getElementById('browse-options-trigger')!
				.closest('.sticky')!
				.getBoundingClientRect();
			return { left: pr.left, right: pr.right, top: pr.top, barHeight: br.height, vw: innerWidth };
		});
		expect(mg.left).toBeGreaterThanOrEqual(0);
		expect(mg.right).toBeLessThanOrEqual(mg.vw);
		expect(mg.top).toBeGreaterThanOrEqual(0);
		expect(mg.barHeight).toBeLessThan(200);
		const manualMode = page.getByRole('checkbox', { name: /Provide IDs or URLs manually/ });
		await expect(manualMode).toBeVisible();
		await manualMode.check();
		await expect(manualMode).toBeChecked();
		await expect(page.getByTestId('compact-plan-summary')).toHaveCount(0);
		await expect(page.getByRole('button', { name: /Continue to manual review/i })).toBeVisible();
		for (const width of [320, 375, 768, 1024]) {
			await page.setViewportSize({ width, height: 700 });
			const layout = await page.evaluate(() => ({
				innerWidth: window.innerWidth,
				scrollWidth: document.documentElement.scrollWidth,
			}));
			expect(layout.scrollWidth, `overflow at ${width}px`).toBeLessThanOrEqual(layout.innerWidth);
		}
		await page.setViewportSize({ width: 320, height: 700 });
		await page.getByRole('button', { name: /Continue to manual review/i }).click();
		await page.waitForURL('**/manual');
		await expect(page.getByRole('heading', { name: 'Manual Scrape' })).toBeVisible();
		await expect(page.getByText('Leave video files in place')).toBeVisible();
		await expect(
			page.getByText('Replace existing enabled media (destructive)', { exact: true }),
		).toBeVisible();
		const scrapeRequest = page.waitForRequest(
			(r) => r.url().includes('/api/v1/batch/scrape') && r.method() === 'POST',
		);
		await page.getByRole('button', { name: /Start manual scrape/i }).click();
		expect((await scrapeRequest).postDataJSON().apply_plan).toMatchObject({
			video_operation: 'leave-in-place',
			media_policy: 'replace',
		});
	});
});

test('Review hydrates replacement and shows the non-revertible effective-plan warning', async ({
	page,
}) => {
	await setupMockRoutes(page);
	const job = {
		id: 'plan-job',
		status: 'completed',
		total_files: 1,
		completed: 1,
		failed: 0,
		operation_count: 0,
		reverted_count: 0,
		excluded: {},
		progress: 100,
		destination: '/stale',
		started_at: '2026-01-01T00:00:00Z',
		update: true,
		apply_plan: {
			version: 1,
			video_operation: 'leave-in-place',
			nfo_output: 'write',
			media_policy: 'replace',
			merge: { scalar_strategy: 'prefer-nfo', array_strategy: 'merge' },
		},
		results: {
			'/videos/IPX-123.mp4': {
				result_id: 'result-1',
				file_path: '/videos/IPX-123.mp4',
				movie_id: 'IPX-123',
				status: 'completed',
				started_at: '2026-01-01T00:00:00Z',
				is_multi_part: false,
				part_number: 0,
				part_suffix: '',
				movie: { id: 'IPX-123', title: 'Plan Movie' },
			},
		},
	};
	await page.route('**/api/v1/batch/plan-job**', (route) =>
		route.fulfill({
			json: route.request().url().includes('/preview')
				? {
						operation_mode: 'metadata-artwork',
						source_path: '/videos/IPX-123.mp4',
						video_files: ['/videos/IPX-123.mp4'],
						effective_apply: { plan: job.apply_plan, merge_override: 'none' },
					}
				: job,
		}),
	);
	await page.goto('/review/plan-job');
	await page.waitForLoadState('networkidle');
	await page.getByRole('button', { name: 'Options' }).click();
	await expect(page.getByRole('checkbox', { name: /Replace Existing Media/i })).toBeChecked();
	await page.getByRole('button', { name: 'Detail', exact: true }).click();
	await page.getByRole('button', { name: /Preview output/i }).click();
	await expect(page.getByRole('dialog', { name: 'Output Preview' })).toBeVisible();
	await expect(
		page.getByText(
			/Replacing existing media is destructive and is not covered by organize rollback/,
		),
	).toBeVisible();
});
