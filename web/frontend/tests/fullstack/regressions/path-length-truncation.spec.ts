import { test, expect, type APIRequestContext, type Page } from '@playwright/test';
import { existsSync, readdirSync, rmSync, statSync } from 'node:fs';
import { join } from 'node:path';

import {
	DEFAULT_OUTPUT_DIR,
	DEFAULT_INPUT_DIR,
	loginAgainstRealBackend,
	seedInputFiles,
	submitScrape,
	waitForJobCompletion,
	navigateToReviewPage,
} from '../helpers';

const FIXTURE = 'PATH-906.mp4';
const MOVIE_ID = 'PATH-906';
const FULL_TITLE_BYTES = 208;
const MAX_TITLE_LENGTH = 100;
const MAX_PATH_LENGTH = 240;
const DEST_PLACEHOLDER = 'Enter destination path (e.g., /path/to/output)';

test.describe('/review/[jobId] organize: folder name truncated to fit max_path_length', () => {
	let destination: string | undefined;

	test.beforeEach(async () => {
		await seedInputFiles([FIXTURE]);
	});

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
	}: {
		page: Page;
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);

		const job_id = await submitScrape(request, {
			files: [`${DEFAULT_INPUT_DIR}/${FIXTURE}`],
		});
		await waitForJobCompletion(request, job_id);

		destination = `${DEFAULT_OUTPUT_DIR}/pt-${'x'.repeat(120)}-${Date.now()}`;
		expect(existsSync(destination), 'precondition: destination must not exist').toBeFalsy();

		await navigateToReviewPage(page, job_id);

		await page.getByRole('button', { name: /^Detail$/i }).click();
		await expect(page.locator('body')).toContainText(MOVIE_ID, { timeout: 15_000 });

		const destInput = page.getByPlaceholder(DEST_PLACEHOLDER).first();
		await expect(destInput, 'destination input must render in organize mode').toBeVisible({
			timeout: 10_000,
		});
		await destInput.fill(destination);

		const organizeBtn = page.getByRole('button', { name: /^Organize 1 File$/i }).first();
		await expect(organizeBtn).toBeEnabled({ timeout: 5_000 });
		await organizeBtn.click();

		await expect(page.getByText('Organization Complete!')).toBeVisible({ timeout: 30_000 });

		const organized_job = await waitForJobCompletion(request, job_id, {
			expectStatus: 'organized',
			timeoutMs: 30_000,
		});
		expect(organized_job.status).toBe('organized');

		expect(existsSync(destination), 'destination directory must exist after organize').toBeTruthy();

		const idSubfolder = join(destination, MOVIE_ID);
		expect(
			existsSync(idSubfolder),
			`<ID> subfolder must exist under destination (got: ${readdirSync(destination).join(', ')})`,
		).toBeTruthy();

		const idEntries = readdirSync(idSubfolder);
		const folderName = idEntries.find((entry) => statSync(join(idSubfolder, entry)).isDirectory());
		expect(
			folderName,
			'a title-derived subfolder must exist under the <ID> subfolder',
		).toBeTruthy();
		expect(folderName, 'folder must be derived from the title template').toMatch(/^Long /);

		expect(
			Buffer.byteLength(folderName!),
			`folder name (${Buffer.byteLength(folderName!)} bytes) must be below MaxTitleLength (${MAX_TITLE_LENGTH}) — only clampResult truncates here`,
		).toBeLessThan(MAX_TITLE_LENGTH);
		expect(
			Buffer.byteLength(folderName!),
			'folder name must be shorter than the full 208-byte title',
		).toBeLessThan(FULL_TITLE_BYTES);

		const subEntries = readdirSync(join(idSubfolder, folderName!));
		const videoFile = subEntries.find((e) => e.endsWith('.mp4'));
		expect(videoFile, 'organized video file must exist').toBeTruthy();
		const fullPath = join(idSubfolder, folderName!, videoFile!);
		expect(
			Buffer.byteLength(fullPath),
			`full path (${Buffer.byteLength(fullPath)} bytes) must not exceed max_path_length (${MAX_PATH_LENGTH})`,
		).toBeLessThanOrEqual(MAX_PATH_LENGTH);
	});
});
