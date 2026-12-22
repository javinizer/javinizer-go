import { expect, test, type Page } from '@playwright/test';

test.use({ storageState: { cookies: [], origins: [] } });

const LOGIN_HEADING = 'Login Required';
const DASHBOARD_HEADING = 'Javinizer Control Center';

async function gotoLogin(page: Page) {
	await page.goto('/');
	await page.waitForLoadState('networkidle');
	await expect(page.getByRole('heading', { name: LOGIN_HEADING })).toBeVisible({ timeout: 15_000 });
}

async function signIn(page: Page, password = 'adminpassword123') {
	await page.locator('#login-username').fill('admin');
	await page.locator('#login-password').fill(password);
	await page.getByRole('button', { name: /^Sign In$/ }).click();
}

test.describe('Auth UI: login + logout against the real e2emock backend', () => {
	test('unauthenticated visit renders the login screen (not the app)', async ({ page }) => {
		await gotoLogin(page);
		await expect(page.locator('#login-username')).toBeVisible({ timeout: 10_000 });
		await expect(page.locator('#login-password')).toBeVisible();
		await expect(page.getByRole('button', { name: /^Sign In$/ })).toBeVisible();
		await expect(page.getByRole('heading', { name: DASHBOARD_HEADING })).toHaveCount(0);
	});

	test('login with valid credentials → app shell renders + logout button shows the username', async ({
		page,
	}) => {
		await gotoLogin(page);
		await signIn(page);
		await expect(page.getByRole('heading', { name: DASHBOARD_HEADING })).toBeVisible({
			timeout: 15_000,
		});
		await expect(page.getByTitle('Logout')).toBeVisible({ timeout: 10_000 });
		await expect(page.getByTitle('Logout')).toContainText('admin');
	});

	test('login with WRONG password → error renders + app shell does NOT', async ({ page }) => {
		await gotoLogin(page);
		await signIn(page, 'wrong-password');
		await expect(page.locator('div.text-destructive').first()).toBeVisible({ timeout: 10_000 });
		await expect(page.getByRole('heading', { name: DASHBOARD_HEADING })).toHaveCount(0);
		await expect(page.getByRole('heading', { name: LOGIN_HEADING })).toBeVisible();
	});

	test('logout button → POST /auth/logout → returns to the login screen', async ({ page }) => {
		await gotoLogin(page);
		await signIn(page);
		await expect(page.getByRole('heading', { name: DASHBOARD_HEADING })).toBeVisible({
			timeout: 15_000,
		});
		await page.getByTitle('Logout').click();
		await expect(page.getByRole('heading', { name: LOGIN_HEADING })).toBeVisible({
			timeout: 15_000,
		});
		await expect(page.getByRole('heading', { name: DASHBOARD_HEADING })).toHaveCount(0);
		await page.goto('/browse');
		await expect(page.getByRole('heading', { name: LOGIN_HEADING })).toBeVisible({
			timeout: 15_000,
		});
	});
});
