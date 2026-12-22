import { test, expect, type BrowserContext, type Page } from '@playwright/test';
import type { BatchJobResponse, OrganizeRequest, UpdateRequest } from '../../src/lib/api/types';
import { installReviewMockAPI, makeSingleResultJob } from './review-helpers';

const JOB_ID = 'receipt-browser-job';
const SOURCE = '/synthetic/RECEIPT-001.mp4';
const DESTINATION = '/synthetic/original-output';
const KEY = `javinizer.review.applyRecovery.${JOB_ID}`;
const UNKNOWN = 'The original apply attempt or settings could not be verified';
type Reply = 'accepted' | 'rejected' | 'missing' | 'zero' | 'string' | 'unsafe' | 'lost';

const job = (generation = 0, update = false): BatchJobResponse =>
	makeSingleResultJob({
		jobId: JOB_ID,
		resultId: 'receipt-result',
		movieId: 'RECEIPT-001',
		filePath: SOURCE,
		movie: { title: 'Synthetic receipt fixture' },
		result: {
			status: generation === 0 ? 'completed' : 'failed',
			...(generation > 0
				? { error: 'Synthetic credit conflict', error_code: 'credit_conflict' }
				: {}),
		},
		job: {
			completed: generation === 0 ? 1 : 0,
			failed: generation === 0 ? 0 : 1,
			destination: '/synthetic/default-output',
			apply_generation: generation,
			update,
			...(update
				? {
						apply_plan: {
							version: 1,
							video_operation: 'leave-in-place',
							destination: '',
							nfo_output: 'write',
							media_policy: 'missing',
						},
					}
				: {}),
		},
	});

async function mockAPI(context: BrowserContext, update = false) {
	const state = {
		generation: 0,
		reply: 'accepted' as Reply,
		posts: [] as (OrganizeRequest | UpdateRequest)[],
		videoReviews: [] as OrganizeRequest[],
		videoReviewError: false,
		unexpected: [] as string[],
	};
	const base = await installReviewMockAPI(context, {
		jobId: JOB_ID,
		resultId: 'receipt-result',
		movieId: 'RECEIPT-001',
		destination: DESTINATION,
		displayTitle: 'Synthetic receipt fixture',
		getJob: () => job(state.generation, update),
		handle: async (route, method, path) => {
			if (method === 'POST' && path === `/api/v1/batch/${JOB_ID}/video-collisions`) {
				state.videoReviews.push(route.request().postDataJSON() as OrganizeRequest);
				if (state.videoReviewError) {
					await route.fulfill({
						status: 503,
						json: { error: 'Synthetic video review unavailable' },
					});
					return true;
				}
				await route.fulfill({
					json: { items: [], new: 1, replaced: 0, skipped: 0, unresolved: 0, same_file: 0 },
				});
				return true;
			}
			if (
				method === 'POST' &&
				path === `/api/v1/batch/${JOB_ID}/${update ? 'update' : 'organize'}`
			) {
				state.posts.push(route.request().postDataJSON() as OrganizeRequest | UpdateRequest);
				state.generation += 1;
				if (state.reply === 'lost') {
					await route.abort('failed');
					return true;
				}
				if (state.reply === 'rejected') {
					await route.fulfill({
						status: 409,
						json: { error: 'Synthetic admission rejected', code: 'APPLY_GENERATION_MISMATCH' },
					});
					return true;
				}
				const receipt = {
					accepted: state.generation,
					missing: undefined,
					zero: 0,
					string: String(state.generation),
					unsafe: Number.MAX_SAFE_INTEGER + 1,
				}[state.reply];
				await route.fulfill({
					json: {
						message: update ? 'Update started' : 'Organization started',
						...(receipt === undefined ? {} : { apply_generation: receipt }),
					},
				});
				return true;
			}
			return false;
		},
	});
	state.unexpected = base.unexpected;
	return state;
}

const retry = (page: Page) => page.getByRole('button', { name: 'Retry Failed', exact: true });
const apply = (page: Page) => page.getByRole('button', { name: /^Organize 1 File$/ }).first();
const recovery = (page: Page) => page.evaluate((key) => sessionStorage.getItem(key), KEY);

async function configure(page: Page, operation: string) {
	await page.getByLabel('File operation', { exact: true }).selectOption(operation);
	await page.getByPlaceholder('Enter destination path (e.g., /path/to/output)').fill(DESTINATION);
	await page.getByRole('checkbox', { name: /Skip NFO Generation/ }).check();
	await page.getByRole('checkbox', { name: /Skip Media Download/ }).check();
}

test('failed video review blocks Apply until explicit successful refresh', async ({
	page,
	context,
}) => {
	const state = await mockAPI(context);
	state.videoReviewError = true;
	await page.goto(`/review/${JOB_ID}?view=detail`);
	await configure(page, 'move');
	await expect(
		page.getByRole('alert').filter({ hasText: 'Synthetic video review unavailable' }),
	).toBeVisible();
	await expect(apply(page)).toBeDisabled();
	expect(state.posts).toEqual([]);
	expect(await recovery(page)).toBeNull();
	state.videoReviewError = false;
	await page.getByRole('button', { name: 'Review / refresh destinations', exact: true }).click();
	await expect(apply(page)).toBeEnabled();
	await apply(page).click();
	await expect(retry(page)).toBeEnabled();
	expect(state.posts).toHaveLength(1);
	expect(JSON.parse((await recovery(page))!)).toMatchObject({ acceptedApplyGeneration: 1 });
	expect(state.unexpected).toEqual([]);
});

for (const operation of ['move', 'copy', 'hardlink', 'softlink']) {
	test(`accepted ${operation} receipt preserves original controls through retry, reload, and another retry`, async ({
		page,
		context,
	}) => {
		const state = await mockAPI(context);
		await page.goto(`/review/${JOB_ID}?view=detail`);
		await configure(page, operation);
		await apply(page).click();
		await expect(retry(page)).toBeEnabled();
		expect(state.posts).toHaveLength(1);
		const original = structuredClone(state.posts[0]) as OrganizeRequest;
		expect(original).toMatchObject({
			destination: DESTINATION,
			operation_mode: 'organize',
			copy_only: operation !== 'move',
			skip_nfo: true,
			skip_download: true,
		});
		expect(original.link_mode).toBe(
			operation === 'hardlink' ? 'hard' : operation === 'softlink' ? 'soft' : undefined,
		);
		expect(original).not.toHaveProperty('expected_apply_generation');
		expect(state.videoReviews.at(-1)).toMatchObject({
			destination: DESTINATION,
			operation_mode: 'organize',
			copy_only: operation !== 'move',
		});
		expect(JSON.parse((await recovery(page))!)).toMatchObject({
			acceptedApplyGeneration: 1,
			organizeOperation: operation,
			destination: DESTINATION,
			skipNfo: true,
			skipDownload: true,
		});

		for (const generation of [1, 2]) {
			await page.reload();
			await expect(retry(page)).toBeEnabled();
			await expect(page.getByLabel('File operation', { exact: true })).toHaveValue(operation);
			await page
				.getByLabel('File operation', { exact: true })
				.selectOption(operation === 'move' ? 'copy' : 'move');
			await page
				.getByPlaceholder('Enter destination path (e.g., /path/to/output)')
				.fill('/synthetic/changed-output');
			await page.getByRole('checkbox', { name: /Skip NFO Generation/ }).uncheck();
			await page.getByRole('checkbox', { name: /Skip Media Download/ }).uncheck();
			await retry(page).click();
			await expect.poll(() => state.posts.length).toBe(generation + 1);
			expect(state.posts[generation]).toEqual({
				...original,
				retry_file_paths: [SOURCE],
				expected_apply_generation: generation,
			});
			await expect(retry(page)).toBeEnabled();
			expect(JSON.parse((await recovery(page))!)).toMatchObject({
				acceptedApplyGeneration: generation + 1,
				organizeOperation: operation,
				destination: DESTINATION,
				skipNfo: true,
				skipDownload: true,
			});
		}
		expect(state.unexpected).toEqual([]);
	});
}

for (const reply of ['rejected', 'missing', 'zero', 'string', 'unsafe', 'lost'] as const) {
	test(`${reply} response cannot authorize Retry Failed from a newer GET or reload`, async ({
		page,
		context,
	}) => {
		const state = await mockAPI(context);
		state.reply = reply;
		await page.goto(`/review/${JOB_ID}?view=detail`);
		await configure(page, 'hardlink');
		await apply(page).click();
		await expect.poll(() => state.posts.length).toBe(1);
		await expect(apply(page)).toBeEnabled();
		expect(await recovery(page)).toBeNull();
		await expect(retry(page).and(page.locator(':enabled'))).toHaveCount(0);
		await page.reload();
		await expect(page.getByRole('status').filter({ hasText: UNKNOWN })).toBeVisible();
		await expect(retry(page)).toBeDisabled();
		expect(await recovery(page)).toBeNull();
		expect(state.posts).toHaveLength(1);
		expect(state.unexpected).toEqual([]);
	});
}

test('same-origin tabs cannot adopt or erase another tab’s recovery or legacy localStorage', async ({
	page,
	context,
}) => {
	const state = await mockAPI(context);
	await page.goto(`/review/${JOB_ID}?view=detail`);
	await configure(page, 'hardlink');
	await apply(page).click();
	await expect(retry(page)).toBeEnabled();
	const firstRecord = await recovery(page);
	expect(firstRecord).not.toBeNull();
	await page.evaluate(({ key, record }) => localStorage.setItem(key, record!), {
		key: KEY,
		record: firstRecord,
	});
	const other = await context.newPage();
	try {
		await other.goto(`/review/${JOB_ID}?view=detail`);
		await expect(retry(other)).toBeDisabled();
		expect(await recovery(other)).toBeNull();
		expect(await recovery(page)).toBe(firstRecord);
		await configure(other, 'copy');
		await apply(other).click();
		await expect(retry(other)).toBeEnabled();
		expect(JSON.parse((await recovery(other))!)).toMatchObject({
			acceptedApplyGeneration: 2,
			organizeOperation: 'copy',
		});
		expect(await recovery(page)).toBe(firstRecord);
		state.reply = 'rejected';
		await apply(other).click();
		await expect(apply(other)).toBeEnabled();
		expect(await recovery(other)).toBeNull();
		expect(await recovery(page)).toBe(firstRecord);
		await page.reload();
		await expect(retry(page)).toBeDisabled();
		expect(await recovery(page)).toBe(firstRecord);
		expect(await page.evaluate((key) => localStorage.getItem(key), KEY)).toBe(firstRecord);
		expect(state.posts).toHaveLength(3);
		expect(state.unexpected).toEqual([]);
	} finally {
		await other.close();
	}
});

for (const flag of ['Force Overwrite', 'Preserve NFO']) {
	test(`accepted Update receipt retains ${flag} and NFO options across reload`, async ({
		page,
		context,
	}) => {
		const state = await mockAPI(context, true);
		await page.goto(`/review/${JOB_ID}?view=detail`);
		await page.getByRole('button', { name: 'Options', exact: true }).click();
		await page.getByRole('checkbox', { name: new RegExp(`^${flag}`) }).check();
		await page.getByRole('checkbox', { name: /^Skip Download/ }).check();
		await page.getByRole('button', { name: 'Update 1 File', exact: true }).click();
		await expect(retry(page)).toBeEnabled();
		const original = structuredClone(state.posts[0]) as UpdateRequest;
		expect(original.overrides).toMatchObject({
			force_overwrite: flag === 'Force Overwrite',
			preserve_nfo: flag === 'Preserve NFO',
			skip_nfo: false,
			skip_download: true,
		});
		expect(original).not.toHaveProperty('expected_apply_generation');
		for (const generation of [1, 2]) {
			await page.reload();
			await expect(retry(page)).toBeEnabled();
			await page.getByRole('button', { name: 'Options', exact: true }).click();
			await page.getByRole('checkbox', { name: /^Force Overwrite/ }).uncheck();
			await page.getByRole('checkbox', { name: /^Preserve NFO/ }).uncheck();
			await page.getByRole('checkbox', { name: /^Skip Download/ }).uncheck();
			await page.getByRole('checkbox', { name: /^Skip NFO/ }).check();
			await retry(page).click();
			await expect.poll(() => state.posts.length).toBe(generation + 1);
			expect(state.posts[generation]).toEqual({
				...original,
				retry_file_paths: [SOURCE],
				expected_apply_generation: generation,
			});
			await expect(retry(page)).toBeEnabled();
			expect(JSON.parse((await recovery(page))!)).toMatchObject({
				operation: 'update',
				acceptedApplyGeneration: generation + 1,
				updateOptions: original,
			});
		}
		expect(state.unexpected).toEqual([]);
	});
}

for (const reply of ['rejected', 'missing'] as const) {
	test(`${reply} Update receipt does not fall back to live settings after reload`, async ({
		page,
		context,
	}) => {
		const state = await mockAPI(context, true);
		state.reply = reply;
		await page.goto(`/review/${JOB_ID}?view=detail`);
		const update = page.getByRole('button', { name: 'Update 1 File', exact: true });
		await update.click();
		await expect.poll(() => state.posts.length).toBe(1);
		await expect(update).toBeEnabled();
		expect(await recovery(page)).toBeNull();
		await page.reload();
		await expect(page.getByRole('status').filter({ hasText: UNKNOWN })).toBeVisible();
		await expect(retry(page)).toBeDisabled();
		expect(await recovery(page)).toBeNull();
		expect(state.posts).toHaveLength(1);
		expect(state.unexpected).toEqual([]);
	});
}

test('destination review is hidden during Apply and returns after failure', async ({
	page,
	context,
}) => {
	const state = await mockAPI(context);
	let release!: () => void;
	const pending = new Promise<void>((r) => {
		release = r;
	});
	await page.route(`**/api/v1/batch/${JOB_ID}/organize`, async (route) => {
		await pending;
		await route.fallback();
	});
	await page.goto(`/review/${JOB_ID}?view=detail`);
	await configure(page, 'move');
	const panel = page.getByTestId('video-collision-review');
	await expect(panel).toBeVisible();
	await expect(apply(page)).toBeEnabled();
	const reviewsBeforeApply = state.videoReviews.length;
	try {
		await apply(page).click();
		await expect(page.getByRole('button', { name: /^Organizing/ }).first()).toBeDisabled();
		await expect(panel).toHaveCount(0);
		expect(state.videoReviews).toHaveLength(reviewsBeforeApply);
	} finally {
		release();
	}
	await expect(retry(page)).toBeEnabled();
	await expect(panel).toBeVisible();
	await expect(
		panel.getByRole('button', { name: 'Review / refresh destinations', exact: true }),
	).toBeEnabled();
	expect(state.posts).toHaveLength(1);
	expect(state.unexpected).toEqual([]);
});

test('destination review stays hidden when resuming an active Apply with a valid receipt', async ({
	page,
	context,
}) => {
	const state = await mockAPI(context);
	const active = job(1);
	active.status = 'running';
	delete active.completed_at;
	active.completed = 1;
	active.failed = 0;
	active.results[SOURCE].status = 'completed';
	delete active.results[SOURCE].error;
	delete active.results[SOURCE].error_code;
	const isJobDetail = (url: URL) => url.pathname === `/api/v1/batch/${JOB_ID}`;
	await page.route(isJobDetail, (route) => route.fulfill({ json: active }));
	await page.addInitScript(
		({ key, jobId, source, destination }) => {
			sessionStorage.setItem(
				key,
				JSON.stringify({
					jobId,
					operation: 'organize',
					preApplyGeneration: 0,
					acceptedApplyGeneration: 1,
					destination,
					operationMode: 'organize',
					organizeOperation: 'move',
					skipNfo: false,
					skipDownload: false,
					failed: {},
					succeeded: [],
					eligibleFilePaths: [source],
				}),
			);
		},
		{ key: KEY, jobId: JOB_ID, source: SOURCE, destination: DESTINATION },
	);
	const loaded = page.waitForResponse(
		(r) => r.request().method() === 'GET' && isJobDetail(new URL(r.url())),
	);
	await page.goto(`/review/${JOB_ID}?view=detail`);
	expect(await (await loaded).json()).toMatchObject({ status: 'running', apply_generation: 1 });
	await expect(
		page.getByRole('heading', { name: 'Organizing Files...', exact: true }),
	).toBeVisible();
	await expect(page.getByRole('button', { name: /^Organizing/ }).first()).toBeDisabled();
	await expect(page.getByTestId('video-collision-review')).toHaveCount(0);
	expect(state.posts).toEqual([]);
	expect(JSON.parse((await recovery(page))!)).toMatchObject({ acceptedApplyGeneration: 1 });
	expect(state.unexpected).toEqual([]);
});
