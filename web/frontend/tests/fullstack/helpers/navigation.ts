import type { Page } from '@playwright/test';

async function gotoIdle(page: Page, path: string): Promise<void> {
	await page.goto(path);
	await page.waitForLoadState('domcontentloaded');
	await page.waitForLoadState('networkidle');
}

export const navigateToReviewPage = (page: Page, jobId: string) =>
	gotoIdle(page, `/review/${jobId}`);
export const navigateToJobsPage = (page: Page) => gotoIdle(page, '/jobs');
