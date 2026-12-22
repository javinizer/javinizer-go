import type { Page } from '@playwright/test';

export async function navigateToReviewPage(page: Page, jobId: string): Promise<void> {
	await page.goto(`/review/${jobId}`);
	await page.waitForLoadState('domcontentloaded');
	await page.waitForLoadState('networkidle');
}

export async function navigateToJobsPage(page: Page): Promise<void> {
	await page.goto('/jobs');
	await page.waitForLoadState('domcontentloaded');
	await page.waitForLoadState('networkidle');
}
