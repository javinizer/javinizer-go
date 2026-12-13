import { expect, type Page } from '@playwright/test';

const PATH_PLACEHOLDER = 'Enter path (e.g., /path/to/videos)';

/** Browses /browse's file browser to `path` through its address bar. */
export async function browseTo(page: Page, path: string): Promise<void> {
	const input = page.locator('[data-current-path]').first().getByPlaceholder(PATH_PLACEHOLDER);
	await expect(input).toBeVisible({ timeout: 15_000 });
	await input.fill(path);
	await input.press('Enter');
}

/** Asserts the folder the file browser is showing. */
export async function expectBrowserAt(page: Page, path: string): Promise<void> {
	await expect(page.locator('[data-current-path]').first()).toHaveAttribute(
		'data-current-path',
		path,
	);
}

/** Asserts how many videos the Selection panel holds. */
export async function expectSelectedVideos(page: Page, count: number): Promise<void> {
	const selection = page.getByRole('region', { name: 'Selection' });
	await expect(
		selection.getByText(count === 1 ? '1 video' : `${count} videos`, { exact: true }),
	).toBeVisible();
}
