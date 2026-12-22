import { expect, test } from '@playwright/test';
import { browseFile, mockBrowseApp } from './mock-api';

test('filters browse entries without losing navigation or hidden selections', async ({ page }) => {
	await mockBrowseApp(page, [browseFile('child-folder', true), browseFile('IPX-123.mp4')]);
	await page.goto('/browse');
	const type = page.getByRole('combobox', { name: 'Show', exact: true });
	await expect(page.getByText('child-folder', { exact: true })).toBeVisible();
	await type.selectOption('files');
	await expect(page.getByText('child-folder', { exact: true })).toHaveCount(0);
	await expect(page.getByText('IPX-123.mp4', { exact: true })).toBeVisible();
	await type.selectOption('folders');
	await expect(page.getByText('IPX-123.mp4', { exact: true })).toHaveCount(0);
	await expect(page.getByText('child-folder', { exact: true })).toBeVisible();
	await type.selectOption('all');
	await expect(page.getByText('IPX-123.mp4', { exact: true })).toBeVisible();
	await page.setViewportSize({ width: 375, height: 700 });
	await expect(type).toBeVisible();
});
