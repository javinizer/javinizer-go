import { test, expect, type APIRequestContext, type Page } from '@playwright/test';
import { BACKEND_BASE } from '../helpers';

test.use({ storageState: { cookies: [], origins: [] } });

const LOGIN_HEADING = 'Login Required';
const DASHBOARD_HEADING = 'Javinizer Control Center';
const USERNAME = 'admin';
const PASSWORD = 'adminpassword123';

async function gotoRootAndWaitForHydration(page: Page): Promise<void> {
	await page.goto('/');
	await page.waitForLoadState('networkidle');
}

test.describe('Auth UI: login + logout against the real e2emock backend', () => {
	test('unauthenticated visit renders the login screen (not the app)', async ({
		page,
	}: {
		page: Page;
	}) => {
		await gotoRootAndWaitForHydration(page);
		await expect(page.getByRole('heading', { name: LOGIN_HEADING })).toBeVisible({
			timeout: 15_000,
		});

		await expect(page.locator('#login-username')).toBeVisible({ timeout: 10_000 });
		await expect(page.locator('#login-password')).toBeVisible();
		await expect(page.getByRole('button', { name: /^Sign In$/ })).toBeVisible();

		await expect(page.getByRole('heading', { name: DASHBOARD_HEADING })).toHaveCount(0);
	});

	test('login with valid credentials → app shell renders + logout button shows the username', async ({
		page,
	}: {
		page: Page;
	}) => {
		await gotoRootAndWaitForHydration(page);
		await expect(page.getByRole('heading', { name: LOGIN_HEADING })).toBeVisible({
			timeout: 15_000,
		});

		await page.locator('#login-username').fill(USERNAME);
		await page.locator('#login-password').fill(PASSWORD);
		await page.getByRole('button', { name: /^Sign In$/ }).click();

		await expect(page.getByRole('heading', { name: DASHBOARD_HEADING })).toBeVisible({
			timeout: 15_000,
		});

		await expect(page.getByTitle('Logout')).toBeVisible({ timeout: 10_000 });
		await expect(page.getByTitle('Logout')).toContainText(USERNAME);
	});

	test('login with WRONG password → error renders + app shell does NOT', async ({
		page,
	}: {
		page: Page;
	}) => {
		await gotoRootAndWaitForHydration(page);
		await expect(page.getByRole('heading', { name: LOGIN_HEADING })).toBeVisible({
			timeout: 15_000,
		});

		await page.locator('#login-username').fill(USERNAME);
		await page.locator('#login-password').fill('wrong-password');
		await page.getByRole('button', { name: /^Sign In$/ }).click();

		await expect(page.locator('div.text-destructive').first()).toBeVisible({
			timeout: 10_000,
		});
		await expect(page.getByRole('heading', { name: DASHBOARD_HEADING })).toHaveCount(0);
		await expect(page.getByRole('heading', { name: LOGIN_HEADING })).toBeVisible();
	});

	test('logout button → POST /auth/logout → returns to the login screen', async ({
		page,
		request,
	}: {
		page: Page;
		request: APIRequestContext;
	}) => {
		await gotoRootAndWaitForHydration(page);
		await expect(page.getByRole('heading', { name: LOGIN_HEADING })).toBeVisible({
			timeout: 15_000,
		});
		await page.locator('#login-username').fill(USERNAME);
		await page.locator('#login-password').fill(PASSWORD);
		await page.getByRole('button', { name: /^Sign In$/ }).click();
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
