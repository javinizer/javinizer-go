import { expect, test, type BrowserContext, type Page } from '@playwright/test';
import type { BatchJobResponse, OrganizeRequest, UpdateRequest } from '../../src/lib/api/types';
import { installReviewMockAPI, makeSingleResultJob } from './review-helpers';

const JOB_ID = 'receipt-browser-job';
const SOURCE = '/synthetic/RECEIPT-001.mp4';
const DEST = '/synthetic/original-output';
const DEST_PH = 'Enter destination path (e.g., /path/to/output)';
const KEY = `javinizer.review.applyRecovery.${JOB_ID}`;
const UNKNOWN = 'The original apply attempt or settings could not be verified';
type Reply = 'accepted' | 'rejected' | 'missing' | 'zero' | 'string' | 'unsafe' | 'lost';

const makeJob = (gen = 0, update = false): BatchJobResponse =>
	makeSingleResultJob({
		jobId: JOB_ID,
		resultId: 'receipt-result',
		movieId: 'RECEIPT-001',
		filePath: SOURCE,
		movie: { title: 'Synthetic receipt fixture' },
		result: {
			status: gen === 0 ? 'completed' : 'failed',
			...(gen > 0 ? { error: 'Synthetic credit conflict', error_code: 'credit_conflict' } : {}),
		},
		job: {
			completed: gen === 0 ? 1 : 0,
			failed: gen === 0 ? 0 : 1,
			destination: '/synthetic/default-output',
			apply_generation: gen,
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
	const s = {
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
		destination: DEST,
		displayTitle: 'Synthetic receipt fixture',
		getJob: () => makeJob(s.generation, update),
		handle: async (route, method, path) => {
			if (method === 'POST' && path === `/api/v1/batch/${JOB_ID}/video-collisions`) {
				s.videoReviews.push(route.request().postDataJSON() as OrganizeRequest);
				await route.fulfill(
					s.videoReviewError
						? { status: 503, json: { error: 'Synthetic video review unavailable' } }
						: { json: { items: [], new: 1, replaced: 0, skipped: 0, unresolved: 0, same_file: 0 } },
				);
				return true;
			}
			if (method !== 'POST' || path !== `/api/v1/batch/${JOB_ID}/${update ? 'update' : 'organize'}`)
				return false;
			s.posts.push(route.request().postDataJSON() as OrganizeRequest | UpdateRequest);
			s.generation += 1;
			if (s.reply === 'lost') return route.abort('failed').then(() => true);
			if (s.reply === 'rejected')
				return route
					.fulfill({
						status: 409,
						json: { error: 'Synthetic admission rejected', code: 'APPLY_GENERATION_MISMATCH' },
					})
					.then(() => true);
			const receipt = {
				accepted: s.generation,
				missing: undefined,
				zero: 0,
				string: String(s.generation),
				unsafe: Number.MAX_SAFE_INTEGER + 1,
			}[s.reply];
			return route
				.fulfill({
					json: {
						message: update ? 'Update started' : 'Organization started',
						...(receipt === undefined ? {} : { apply_generation: receipt }),
					},
				})
				.then(() => true);
		},
	});
	s.unexpected = base.unexpected;
	return s;
}

const open = (p: Page) => p.goto(`/review/${JOB_ID}?view=detail`);
const retry = (p: Page) => p.getByRole('button', { name: 'Retry Failed', exact: true });
const apply = (p: Page) => p.getByRole('button', { name: /^Organize 1 File$/ }).first();
const rec = (p: Page) => p.evaluate((k) => sessionStorage.getItem(k), KEY);
const parsedRec = async (p: Page) => JSON.parse((await rec(p))!);
const configure = async (p: Page, op: string) => {
	await p.getByLabel('File operation', { exact: true }).selectOption(op);
	await p.getByPlaceholder(DEST_PH).fill(DEST);
	await p.getByRole('checkbox', { name: /Skip NFO Generation/ }).check();
	await p.getByRole('checkbox', { name: /Skip Media Download/ }).check();
};
const expectUnknownAfterReload = async (p: Page) => {
	await p.reload();
	await expect(p.getByRole('status').filter({ hasText: UNKNOWN })).toBeVisible();
	await expect(retry(p)).toBeDisabled();
	expect(await rec(p)).toBeNull();
};

test('failed video review blocks Apply until explicit successful refresh', async ({
	page,
	context,
}) => {
	const s = await mockAPI(context);
	s.videoReviewError = true;
	await open(page);
	await configure(page, 'move');
	await expect(
		page.getByRole('alert').filter({ hasText: 'Synthetic video review unavailable' }),
	).toBeVisible();
	await expect(apply(page)).toBeDisabled();
	expect(s.posts).toEqual([]);
	expect(await rec(page)).toBeNull();
	s.videoReviewError = false;
	await page.getByRole('button', { name: 'Review / refresh destinations', exact: true }).click();
	await expect(apply(page)).toBeEnabled();
	await apply(page).click();
	await expect(retry(page)).toBeEnabled();
	expect(s.posts).toHaveLength(1);
	expect(await parsedRec(page)).toMatchObject({ acceptedApplyGeneration: 1 });
	expect(s.unexpected).toEqual([]);
});

for (const op of ['move', 'copy', 'hardlink', 'softlink']) {
	test(`accepted ${op} receipt preserves original controls through retry, reload, and another retry`, async ({
		page,
		context,
	}) => {
		const s = await mockAPI(context);
		await open(page);
		await configure(page, op);
		await apply(page).click();
		await expect(retry(page)).toBeEnabled();
		const original = structuredClone(s.posts[0]) as OrganizeRequest;
		expect(original).toMatchObject({
			destination: DEST,
			operation_mode: 'organize',
			copy_only: op !== 'move',
			skip_nfo: true,
			skip_download: true,
		});
		expect(original.link_mode).toBe(
			op === 'hardlink' ? 'hard' : op === 'softlink' ? 'soft' : undefined,
		);
		expect(original).not.toHaveProperty('expected_apply_generation');
		expect(s.videoReviews.at(-1)).toMatchObject({
			destination: DEST,
			operation_mode: 'organize',
			copy_only: op !== 'move',
		});
		const expectedRec = {
			organizeOperation: op,
			destination: DEST,
			skipNfo: true,
			skipDownload: true,
		};
		expect(await parsedRec(page)).toMatchObject({ ...expectedRec, acceptedApplyGeneration: 1 });
		for (const gen of [1, 2]) {
			await page.reload();
			await expect(retry(page)).toBeEnabled();
			await expect(page.getByLabel('File operation', { exact: true })).toHaveValue(op);
			await page
				.getByLabel('File operation', { exact: true })
				.selectOption(op === 'move' ? 'copy' : 'move');
			await page.getByPlaceholder(DEST_PH).fill('/synthetic/changed-output');
			for (const re of [/Skip NFO Generation/, /Skip Media Download/])
				await page.getByRole('checkbox', { name: re }).uncheck();
			await retry(page).click();
			await expect.poll(() => s.posts.length).toBe(gen + 1);
			expect(s.posts[gen]).toEqual({
				...original,
				retry_file_paths: [SOURCE],
				expected_apply_generation: gen,
			});
			await expect(retry(page)).toBeEnabled();
			expect(await parsedRec(page)).toMatchObject({
				...expectedRec,
				acceptedApplyGeneration: gen + 1,
			});
		}
		expect(s.unexpected).toEqual([]);
	});
}

for (const reply of ['rejected', 'missing', 'zero', 'string', 'unsafe', 'lost'] as const) {
	test(`${reply} response cannot authorize Retry Failed from a newer GET or reload`, async ({
		page,
		context,
	}) => {
		const s = await mockAPI(context);
		s.reply = reply;
		await open(page);
		await configure(page, 'hardlink');
		await apply(page).click();
		await expect.poll(() => s.posts.length).toBe(1);
		await expect(apply(page)).toBeEnabled();
		expect(await rec(page)).toBeNull();
		await expect(retry(page).and(page.locator(':enabled'))).toHaveCount(0);
		await expectUnknownAfterReload(page);
		expect(s.posts).toHaveLength(1);
		expect(s.unexpected).toEqual([]);
	});
}

test('same-origin tabs cannot adopt or erase another tab’s recovery or legacy localStorage', async ({
	page,
	context,
}) => {
	const s = await mockAPI(context);
	await open(page);
	await configure(page, 'hardlink');
	await apply(page).click();
	await expect(retry(page)).toBeEnabled();
	const first = await rec(page);
	expect(first).not.toBeNull();
	await page.evaluate(({ k, r }) => localStorage.setItem(k, r!), { k: KEY, r: first });
	const other = await context.newPage();
	try {
		await open(other);
		await expect(retry(other)).toBeDisabled();
		expect(await rec(other)).toBeNull();
		expect(await rec(page)).toBe(first);
		await configure(other, 'copy');
		await apply(other).click();
		await expect(retry(other)).toBeEnabled();
		expect(await parsedRec(other)).toMatchObject({
			acceptedApplyGeneration: 2,
			organizeOperation: 'copy',
		});
		expect(await rec(page)).toBe(first);
		s.reply = 'rejected';
		await apply(other).click();
		await expect(apply(other)).toBeEnabled();
		expect(await rec(other)).toBeNull();
		expect(await rec(page)).toBe(first);
		await page.reload();
		await expect(retry(page)).toBeDisabled();
		expect(await rec(page)).toBe(first);
		expect(await page.evaluate((k) => localStorage.getItem(k), KEY)).toBe(first);
		expect(s.posts).toHaveLength(3);
		expect(s.unexpected).toEqual([]);
	} finally {
		await other.close();
	}
});

for (const flag of ['Force Overwrite', 'Preserve NFO']) {
	test(`accepted Update receipt retains ${flag} and NFO options across reload`, async ({
		page,
		context,
	}) => {
		const s = await mockAPI(context, true);
		await open(page);
		await page.getByRole('button', { name: 'Options', exact: true }).click();
		await page.getByRole('checkbox', { name: new RegExp(`^${flag}`) }).check();
		await page.getByRole('checkbox', { name: /^Skip Download/ }).check();
		await page.getByRole('button', { name: 'Update 1 File', exact: true }).click();
		await expect(retry(page)).toBeEnabled();
		const original = structuredClone(s.posts[0]) as UpdateRequest;
		expect(original.overrides).toMatchObject({
			force_overwrite: flag === 'Force Overwrite',
			preserve_nfo: flag === 'Preserve NFO',
			skip_nfo: false,
			skip_download: true,
		});
		expect(original).not.toHaveProperty('expected_apply_generation');
		for (const gen of [1, 2]) {
			await page.reload();
			await expect(retry(page)).toBeEnabled();
			await page.getByRole('button', { name: 'Options', exact: true }).click();
			for (const re of [/^Force Overwrite/, /^Preserve NFO/, /^Skip Download/])
				await page.getByRole('checkbox', { name: re }).uncheck();
			await page.getByRole('checkbox', { name: /^Skip NFO/ }).check();
			await retry(page).click();
			await expect.poll(() => s.posts.length).toBe(gen + 1);
			expect(s.posts[gen]).toEqual({
				...original,
				retry_file_paths: [SOURCE],
				expected_apply_generation: gen,
			});
			await expect(retry(page)).toBeEnabled();
			expect(await parsedRec(page)).toMatchObject({
				operation: 'update',
				acceptedApplyGeneration: gen + 1,
				updateOptions: original,
			});
		}
		expect(s.unexpected).toEqual([]);
	});
}

for (const reply of ['rejected', 'missing'] as const) {
	test(`${reply} Update receipt does not fall back to live settings after reload`, async ({
		page,
		context,
	}) => {
		const s = await mockAPI(context, true);
		s.reply = reply;
		await open(page);
		const update = page.getByRole('button', { name: 'Update 1 File', exact: true });
		await update.click();
		await expect.poll(() => s.posts.length).toBe(1);
		await expect(update).toBeEnabled();
		expect(await rec(page)).toBeNull();
		await expectUnknownAfterReload(page);
		expect(s.posts).toHaveLength(1);
		expect(s.unexpected).toEqual([]);
	});
}

test('destination review is hidden during Apply and returns after failure', async ({
	page,
	context,
}) => {
	const s = await mockAPI(context);
	let release!: () => void;
	const pending = new Promise<void>((r) => (release = r));
	await page.route(`**/api/v1/batch/${JOB_ID}/organize`, async (r) => {
		await pending;
		await r.fallback();
	});
	await open(page);
	await configure(page, 'move');
	const panel = page.getByTestId('video-collision-review');
	await expect(panel).toBeVisible();
	await expect(apply(page)).toBeEnabled();
	const before = s.videoReviews.length;
	try {
		await apply(page).click();
		await expect(page.getByRole('button', { name: /^Organizing/ }).first()).toBeDisabled();
		await expect(panel).toHaveCount(0);
		expect(s.videoReviews).toHaveLength(before);
	} finally {
		release();
	}
	await expect(retry(page)).toBeEnabled();
	await expect(panel).toBeVisible();
	await expect(
		panel.getByRole('button', { name: 'Review / refresh destinations', exact: true }),
	).toBeEnabled();
	expect(s.posts).toHaveLength(1);
	expect(s.unexpected).toEqual([]);
});

test('destination review stays hidden when resuming an active Apply with a valid receipt', async ({
	page,
	context,
}) => {
	const s = await mockAPI(context);
	const active = makeJob(1);
	Object.assign(active, { status: 'running', completed: 1, failed: 0 });
	delete active.completed_at;
	active.results[SOURCE].status = 'completed';
	delete active.results[SOURCE].error;
	delete active.results[SOURCE].error_code;
	const isDetail = (url: URL) => url.pathname === `/api/v1/batch/${JOB_ID}`;
	await page.route(isDetail, (r) => r.fulfill({ json: active }));
	await page.addInitScript(
		({ key, jobId, source, destination }) =>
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
			),
		{ key: KEY, jobId: JOB_ID, source: SOURCE, destination: DEST },
	);
	const loaded = page.waitForResponse(
		(r) => r.request().method() === 'GET' && isDetail(new URL(r.url())),
	);
	await open(page);
	expect(await (await loaded).json()).toMatchObject({ status: 'running', apply_generation: 1 });
	await expect(
		page.getByRole('heading', { name: 'Organizing Files...', exact: true }),
	).toBeVisible();
	await expect(page.getByRole('button', { name: /^Organizing/ }).first()).toBeDisabled();
	await expect(page.getByTestId('video-collision-review')).toHaveCount(0);
	expect(s.posts).toEqual([]);
	expect(await parsedRec(page)).toMatchObject({ acceptedApplyGeneration: 1 });
	expect(s.unexpected).toEqual([]);
});
