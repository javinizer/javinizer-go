import { expect, test, type Page } from '@playwright/test';
import { BROWSE_CONFIG, MOCK_SCRAPER, browseFile, installAppMocks } from './mock-api';

async function mockApp(page: Page, locale = 'en', initialAuth = true) {
	let authenticated = initialAuth;
	await installAppMocks(page, {
		locale,
		ws: 'close',
		fallback: 'json',
		reads: {
			'/api/v1/cwd': { path: '/videos' },
			'/api/v1/scrapers': { scrapers: MOCK_SCRAPER },
		},
		handle: (route, _method, url) => {
			if (url.pathname === '/api/v1/browse')
				return route
					.fulfill({
						json: {
							current_path: '/videos',
							parent_path: '/',
							items: [browseFile('IPX-123.mp4')],
						},
					})
					.then(() => true);
			if (url.pathname === '/api/v1/auth/logout') {
				authenticated = false;
				return route.fulfill({ json: {} }).then(() => true);
			}
			if (url.pathname === '/api/v1/auth/status')
				return route
					.fulfill({ json: { initialized: true, authenticated, username: 'admin' } })
					.then(() => true);
			if (url.pathname === '/api/v1/config')
				return route
					.fulfill({ json: { ...BROWSE_CONFIG, ui: { language: locale } } })
					.then(() => true);
			return false;
		},
	});
	return { setLocale: (lang: string) => (locale = lang) };
}

test('restores the fallback through client navigation, history, and logout', async ({ page }) => {
	await mockApp(page);
	await page.goto('/browse');
	await expect(page).toHaveTitle('Javinizer');
	await page.getByRole('button', { name: /IPX-123\.mp4/ }).click();
	await page.getByRole('button', { name: /^Options$/ }).click();
	await page.getByRole('checkbox', { name: /Provide IDs or URLs manually/ }).check();
	await page.getByRole('button', { name: /Continue to manual review/i }).click();
	await expect(page).toHaveURL(/\/manual$/);
	await expect(page).toHaveTitle('Manual Scrape');
	await page.locator('nav a[href="/browse"]').click();
	await expect(page).toHaveURL(/\/browse$/);
	await expect(page).toHaveTitle('Javinizer');
	for (let i = 0; i < 2; i++) {
		await page.goBack();
		await expect(page).toHaveURL(/\/manual$/);
		await expect(page).toHaveTitle('Manual Scrape');
		await page.goForward();
		await expect(page).toHaveURL(/\/browse$/);
		await expect(page).toHaveTitle('Javinizer');
	}
	await page.goBack();
	await expect(page).toHaveTitle('Manual Scrape');
	await page.getByRole('button', { name: 'admin · Logout' }).click();
	await expect(page.getByRole('button', { name: 'Sign In', exact: true })).toBeVisible();
	await expect(page).toHaveURL(/\/manual$/);
	await expect(page).toHaveTitle('Javinizer');
});

test('preserves the localized manual title on direct load and reload', async ({ page }) => {
	const app = await mockApp(page, 'ja');
	await page.addInitScript(() =>
		sessionStorage.setItem(
			'javinizer_pending_scrape',
			JSON.stringify({
				version: 2,
				files: ['/videos/IPX-123.mp4'],
				applyPlan: null,
				showScraperSelector: false,
				selectedScrapers: [],
				force: false,
			}),
		),
	);
	await page.goto('/manual');
	for (let i = 0; i < 2; i++) {
		if (i > 0) await page.reload();
		await expect(page).toHaveURL(/\/manual$/);
		await expect(page.getByRole('heading', { name: '手動スクレープ', exact: true })).toBeVisible();
		await expect(page).toHaveTitle('手動スクレープ');
	}
	app.setLocale('en');
	await page.evaluate(() => {
		localStorage.setItem('javinizer-locale', 'en');
		localStorage.setItem('javinizer-locale-choice', 'en');
	});
	await page.reload();
	await expect(page).toHaveURL(/\/manual$/);
	await expect(page.getByRole('heading', { name: 'Manual Scrape', exact: true })).toBeVisible();
	await expect(page).toHaveTitle('Manual Scrape');
	await page.locator('nav a[href="/browse"]').click();
	await expect(page).toHaveTitle('Javinizer');
});

test('uses the fallback on direct root, browse, and manual login screens', async ({ page }) => {
	await mockApp(page, 'en', false);
	for (const path of ['/', '/browse', '/manual']) {
		await page.goto(path);
		await expect(page.getByRole('button', { name: 'Sign In', exact: true })).toBeVisible();
		await expect(page).toHaveTitle('Javinizer');
	}
});
