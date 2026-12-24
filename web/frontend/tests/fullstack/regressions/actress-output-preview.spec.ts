import { expect, test, type APIRequestContext, type Page } from '@playwright/test';
import {
	BACKEND_BASE,
	DEFAULT_INPUT_DIR,
	loginAgainstRealBackend,
	navigateToReviewPage,
	seedInputFiles,
	submitScrape,
	waitForJobCompletion,
} from '../helpers';

async function openReviewWithActressFolders(
	page: Page,
	request: APIRequestContext,
	movieId: string,
) {
	await loginAgainstRealBackend(request);
	await seedInputFiles([`${movieId}.mp4`]);
	const profile = await request.post(`${BACKEND_BASE}/api/v1/profiles`, {
		data: {
			name: `Actress folders ${movieId}`,
			overrides: { output: { folder_format: '<ID> <ACTORS>' } },
		},
	});
	expect(profile.ok(), await profile.text()).toBeTruthy();
	const jobId = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/${movieId}.mp4`] });
	await waitForJobCompletion(request, jobId);
	const assigned = await request.patch(`${BACKEND_BASE}/api/v1/batch/${jobId}/profile`, {
		data: { profile_id: (await profile.json()).id },
	});
	expect(assigned.ok(), await assigned.text()).toBeTruthy();
	await navigateToReviewPage(page, jobId);
	const gridCard = page.locator(`[aria-label="View details for ${movieId}"]`);
	const editActress = page.getByRole('button', { name: 'Edit Actress' });
	await expect(gridCard.or(editActress).first()).toBeVisible();
	if (await gridCard.count()) await gridCard.first().click();
	await expect(editActress).toHaveCount(1);
}

async function expectPreviewFolder(page: Page, folder: string) {
	await page.getByRole('button', { name: 'Preview output' }).click();
	const dialog = page.getByRole('dialog', { name: 'Output Preview' });
	await expect(dialog.getByText(`${folder}/`)).toBeVisible();
	await page.keyboard.press('Escape');
	await expect(dialog).toBeHidden();
}

async function saveActressName(page: Page, first: string, last: string) {
	await page.getByLabel('First Name').fill(first);
	await page.getByLabel('Last Name').fill(last);
	await page
		.getByRole('dialog')
		.getByRole('button', { name: /^(Save Changes|Add Actress)$/ })
		.click();
	await expect(page.getByRole('dialog')).toBeHidden();
}

test('output preview follows actress edits without leaving review (#958)', async ({
	page,
	request,
}) => {
	const movieId = 'GOOD-958';
	await openReviewWithActressFolders(page, request, movieId);
	await expectPreviewFolder(page, `${movieId} Test Actor`);

	await page.getByRole('button', { name: 'Add Actress' }).click();
	await saveActressName(page, 'Second', 'Beta');
	await expectPreviewFolder(page, `${movieId} Test Actor, Second Beta`);

	await page.getByRole('button', { name: /^Move up .*Second/ }).click();
	await expectPreviewFolder(page, `${movieId} Second Beta, Test Actor`);

	await page.getByRole('button', { name: 'Edit Actress' }).first().click();
	await saveActressName(page, 'Renamed', 'Gamma');
	await expectPreviewFolder(page, `${movieId} Renamed Gamma, Test Actor`);
});

test('output preview follows a movie-specific actress name (#958)', async ({ page, request }) => {
	const movieId = 'GOOD-959';
	await openReviewWithActressFolders(page, request, movieId);
	await page.getByRole('button', { name: 'This movie only' }).click();
	await page.getByLabel('Name for this movie').fill('Credited Name');
	await page.getByRole('button', { name: 'Set name' }).click();
	await expect(page.getByText('Movie-specific name', { exact: true })).toBeVisible();
	await expectPreviewFolder(page, `${movieId} Credited Name`);
});
