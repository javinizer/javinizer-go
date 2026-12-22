import { existsSync, readdirSync, rmSync, statSync } from 'node:fs';
import { join } from 'node:path';
import { expect, test } from '@playwright/test';
import {
	DEFAULT_INPUT_DIR,
	DEFAULT_OUTPUT_DIR,
	DEST_PLACEHOLDER,
	loginAgainstRealBackend,
	navigateToReviewPage,
	seedInputFiles,
	submitScrape,
	waitForJobCompletion,
} from '../helpers';

const FIXTURE = 'PATH-906.mp4';
const MOVIE_ID = 'PATH-906';

test.describe('/review/[jobId] organize: folder name truncated to fit max_path_length', () => {
	let destination: string | undefined;
	test.beforeEach(() => seedInputFiles([FIXTURE]));
	test.afterEach(async () => {
		await seedInputFiles([FIXTURE]);
		if (destination) {
			rmSync(destination, { recursive: true, force: true });
			destination = undefined;
		}
	});

	test('long title + long destination forces clampResult to truncate folder below MaxTitleLength', async ({
		page,
		request,
	}) => {
		await loginAgainstRealBackend(request);
		const jobId = await submitScrape(request, { files: [`${DEFAULT_INPUT_DIR}/${FIXTURE}`] });
		await waitForJobCompletion(request, jobId);
		destination = `${DEFAULT_OUTPUT_DIR}/pt-${'x'.repeat(120)}-${Date.now()}`;
		expect(existsSync(destination)).toBeFalsy();
		await navigateToReviewPage(page, jobId);
		await page.getByRole('button', { name: /^Detail$/i }).click();
		await expect(page.locator('body')).toContainText(MOVIE_ID, { timeout: 15_000 });
		const destInput = page.getByPlaceholder(DEST_PLACEHOLDER).first();
		await expect(destInput).toBeVisible({ timeout: 10_000 });
		await destInput.fill(destination);
		const organizeBtn = page.getByRole('button', { name: /^Organize 1 File$/i }).first();
		await expect(organizeBtn).toBeEnabled({ timeout: 5_000 });
		await organizeBtn.click();
		await expect(page.getByText('Organization Complete!')).toBeVisible({ timeout: 30_000 });
		expect(
			(await waitForJobCompletion(request, jobId, { expectStatus: 'organized', timeoutMs: 30_000 }))
				.status,
		).toBe('organized');
		const idSubfolder = join(destination, MOVIE_ID);
		expect(existsSync(idSubfolder)).toBeTruthy();
		const folderName = readdirSync(idSubfolder).find((entry) =>
			statSync(join(idSubfolder, entry)).isDirectory(),
		);
		expect(folderName).toMatch(/^Long /);
		expect(Buffer.byteLength(folderName!)).toBeLessThan(100);
		expect(Buffer.byteLength(folderName!)).toBeLessThan(208);
		const videoFile = readdirSync(join(idSubfolder, folderName!)).find((e) => e.endsWith('.mp4'));
		expect(videoFile).toBeTruthy();
		expect(Buffer.byteLength(join(idSubfolder, folderName!, videoFile!))).toBeLessThanOrEqual(240);
	});
});
