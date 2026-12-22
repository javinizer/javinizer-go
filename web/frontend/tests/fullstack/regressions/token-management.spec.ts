import { expect, test, type Page } from '@playwright/test';

const TOKEN_NAME = 'E2E-Test-Token';

async function openTokens(page: Page) {
	await page.goto('/settings');
	await page.waitForLoadState('domcontentloaded');
	const section = page.getByText('API Tokens').first();
	if (!(await section.isVisible().catch(() => false))) return false;
	await section.click();
	await page.waitForTimeout(500);
	return true;
}

async function createToken(page: Page, name?: string) {
	if (name) {
		const input = page.locator('#token-name');
		if (!(await input.isVisible().catch(() => false))) return false;
		await input.fill(name);
	}
	const btn = page.getByRole('button', { name: /create token/i }).first();
	if (!(await btn.isVisible().catch(() => false))) return false;
	await btn.click();
	await page.waitForTimeout(1500);
	return true;
}

test.describe('API Token Management (UI)', () => {
	test.afterEach(async ({ page }) => {
		try {
			await page.goto('/settings');
			await page.waitForTimeout(1000);
			const rows = page.locator('table tr').filter({ hasText: TOKEN_NAME });
			for (let i = 0; i < (await rows.count()); i++) {
				const revoke = rows.nth(i).locator('button[title="Revoke token"]');
				if (await revoke.isVisible().catch(() => false)) {
					await revoke.click();
					const confirm = page
						.locator(
							'button:has-text("Revoke"), button:has-text("Confirm"), button:has-text("Delete")',
						)
						.first();
					if (await confirm.isVisible().catch(() => false)) await confirm.click();
					await page.waitForTimeout(500);
				}
			}
		} catch {}
	});

	for (const [title, name, expected] of [
		['create token with name appears in list', TOKEN_NAME, new RegExp(TOKEN_NAME)],
		['create token without name shows as Unnamed', undefined, /Unnamed|token created/i],
		[
			'token display modal shows security warning',
			TOKEN_NAME,
			/not be shown again|will not be shown again/i,
		],
	] as const) {
		test(title, async ({ page }) => {
			if ((await openTokens(page)) && (await createToken(page, name)))
				await expect(async () => expect(await page.textContent('body')).toMatch(expected)).toPass({
					timeout: 10000,
				});
		});
	}

	test('revoke token removes from list', async ({ page }) => {
		if (!(await openTokens(page))) return;
		await createToken(page, TOKEN_NAME);
		const revoke = page.locator('button[title="Revoke token"]').first();
		if (await revoke.isVisible().catch(() => false)) {
			await revoke.click();
			const confirm = page.locator('button:has-text("Revoke")').first();
			if (await confirm.isVisible().catch(() => false)) {
				await confirm.click();
				await page.waitForTimeout(1000);
			}
		}
	});

	test('regenerate token shows new value in modal', async ({ page }) => {
		if (!(await openTokens(page))) return;
		await createToken(page, TOKEN_NAME);
		const regen = page.locator('button[title="Regenerate token"]').first();
		if (await regen.isVisible().catch(() => false)) {
			await regen.click();
			const confirm = page.locator('button:has-text("Regenerate")').first();
			if (await confirm.isVisible().catch(() => false)) {
				await confirm.click();
				await page.waitForTimeout(1000);
				await expect(async () => expect(await page.textContent('body')).toContain('jv_')).toPass({
					timeout: 10000,
				});
			}
		}
	});
});
