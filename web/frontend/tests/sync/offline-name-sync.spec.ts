import type { Page } from '@playwright/test';
import { expect, test, type FixtureActor, type SyncHarness } from './helpers';

const dialog = (p: Page) => p.getByRole('dialog', { name: 'One-shot Japanese-name sync' });
const btn = (p: Page, name: string) => dialog(p).getByRole('button', { name, exact: true });
const consent = (p: Page) => dialog(p).getByRole('checkbox', { name: /I have checked/ });
const status = (p: Page, text: string) => dialog(p).getByRole('status').filter({ hasText: text });
const heading = (p: Page, name: string) => dialog(p).getByRole('heading', { name, exact: true });
const catalogHeading = (p: Page) =>
	p.getByRole('heading', { name: 'Actress Database', exact: true });

async function catalog(page: Page, sync: SyncHarness) {
	await sync.login(page);
	await page.goto('/actresses');
	await expect(catalogHeading(page)).toBeVisible();
}
async function select(page: Page, actors: FixtureActor[]) {
	for (const a of actors) {
		await page
			.getByRole('heading', { name: a.name, exact: true })
			.locator('xpath=ancestor::div[.//input[@type="checkbox"]][1]')
			.getByRole('checkbox')
			.check();
	}
	await page.getByRole('button', { name: 'Sync selected Japanese names', exact: true }).click();
	await expect(dialog(page)).toBeVisible();
}
async function choose(page: Page, a: FixtureActor, id = a.source_id) {
	await btn(page, `Choose source for ${a.name}`).click();
	await dialog(page).getByRole('searchbox', { name: 'Source name, alias, or ID' }).fill(id);
	await btn(page, 'Search offline evidence').click();
	const result = dialog(page)
		.getByRole('listitem')
		.filter({ has: page.getByText(id, { exact: true }) });
	await expect(result).toHaveCount(1);
	await result.getByRole('button', { name: 'Choose this source identity', exact: true }).click();
}
async function review(page: Page) {
	await btn(page, 'Review proposed changes').click();
	await expect(heading(page, 'Review exact changes')).toBeVisible();
}
async function confirm(page: Page) {
	await consent(page).check();
	await btn(page, 'Confirm one-shot sync').click();
	await expect(heading(page, 'Per-actress results')).toBeVisible();
}
const completed = (page: Page) => expect(status(page, 'Completed')).toBeVisible();
async function history(page: Page) {
	await page.getByRole('button', { name: 'Sync history', exact: true }).click();
	await expect(heading(page, 'Durable sync history')).toBeVisible();
}
async function prepareReview(
	page: Page,
	sync: SyncHarness,
	actors = [sync.fixture.actors.managed],
) {
	await catalog(page, sync);
	const before = await sync.inspect();
	await select(page, actors);
	for (const a of actors) await choose(page, a);
	await review(page);
	return before;
}

test('explicit review applies once, preserves historical credits, and survives reload/restart', async ({
	page,
	sync,
}, testInfo) => {
	const a = sync.fixture.actors.managed;
	const before = await prepareReview(page, sync, [a]);
	await expect(dialog(page).getByText(a.before_name, { exact: true })).toBeVisible();
	await expect(dialog(page).getByText(a.after_name, { exact: true }).first()).toBeVisible();
	await expect(btn(page, 'Confirm one-shot sync')).toBeDisabled();
	expect((await sync.inspect()).jobs).toHaveLength(0);
	await page.screenshot({ path: testInfo.outputPath('desktop-review.png'), fullPage: true });
	await confirm(page);
	await completed(page);
	let after = await sync.inspect();
	expect(after.jobs).toHaveLength(1);
	expect(after.tasks).toHaveLength(1);
	expect(after.tasks[0].status).toBe('applied');
	expect(after.actors.find((x) => x.id === a.id)?.japanese_name).toBe(a.after_name);
	expect(after.credits).toEqual(before.credits);
	const expectedAliases = [
		...before.aliases,
		{ alias_name: a.before_name, canonical_name: a.after_name },
	];
	expect(after.aliases).toEqual(expectedAliases);
	expect(after.actors.filter((x) => x.id !== a.id)).toEqual(
		before.actors.filter((x) => x.id !== a.id),
	);
	expect(after.actors.map(({ id, aliases }) => ({ id, aliases }))).toEqual(
		before.actors.map(({ id, aliases }) => ({ id, aliases })),
	);
	await page.reload();
	await history(page);
	await btn(page, 'View results').click();
	await completed(page);
	await btn(page, 'Close').click();
	await sync.restart();
	await page.reload();
	await history(page);
	await btn(page, 'View results').click();
	await completed(page);
	after = await sync.inspect();
	expect(after.jobs).toHaveLength(1);
	expect(after.credits).toEqual(before.credits);
	expect(after.aliases).toEqual(expectedAliases);
	expect(after.actors.filter((x) => x.id !== a.id)).toEqual(
		before.actors.filter((x) => x.id !== a.id),
	);
});

test('Back Escape close and reopen discard unsubmitted permission', async ({ page, sync }) => {
	const before = await prepareReview(page, sync);
	await btn(page, 'Back to source choices').click();
	await review(page);
	await page.keyboard.press('Escape');
	await expect(dialog(page)).not.toBeVisible();
	const trigger = page.getByRole('button', { name: 'Sync selected Japanese names', exact: true });
	await expect(trigger).toBeFocused();
	await trigger.click();
	await expect(btn(page, 'Review proposed changes')).toBeDisabled();
	await btn(page, 'Close').click();
	expect(await sync.inspect()).toEqual(before);
});

for (const key of ['manual', 'guarded'] as const)
	test(`protected ${key} actor rejects complete batch`, async ({ page, sync }) => {
		await catalog(page, sync);
		const before = await sync.inspect(),
			a = sync.fixture.actors[key];
		await select(page, [a]);
		await choose(page, a);
		await btn(page, 'Review proposed changes').click();
		await expect(dialog(page).getByRole('alert')).toContainText('protected');
		expect(await sync.inspect()).toEqual(before);
	});

for (const mode of ['disabled', 'missing', 'stale', 'future'] as const)
	test.describe(mode, () => {
		test.use({ syncOptions: { mode } });
		test('unavailable or stale evidence never authorizes a write', async ({ page, sync }) => {
			await catalog(page, sync);
			const before = await sync.inspect(),
				a = sync.fixture.actors.managed;
			await select(page, [a]);
			if (mode === 'disabled' || mode === 'missing') {
				await expect(btn(page, 'Search offline evidence')).toBeDisabled();
				await expect(
					dialog(page).getByRole('link', { name: 'Read offline provisioning instructions' }),
				).toBeVisible();
			} else {
				await choose(page, a);
				await btn(page, 'Review proposed changes').click();
				await expect(dialog(page).getByRole('alert')).toContainText('stale');
			}
			await btn(page, 'Sync history').click();
			await expect(
				dialog(page).getByRole('heading', { name: 'Durable sync history' }),
			).toBeVisible();
			expect(await sync.inspect()).toEqual(before);
		});
	});

test.describe('durable lifecycle', () => {
	test.use({ syncOptions: { pauseAfter: 1 } });
	test('partial cancellation preserves applied receipts and dismissal does not cancel', async ({
		page,
		sync,
	}) => {
		const before = await prepareReview(page, sync, [
			sync.fixture.actors.managed,
			sync.fixture.actors.managed2,
		]);
		await confirm(page);
		await sync.waitForPause();
		await btn(page, 'Cancel remaining work').click();
		await btn(page, 'Keep job running').click();
		expect((await sync.inspect()).jobs[0].cancelled).toBe(false);
		await btn(page, 'Cancel remaining work').click();
		const jobId = (await sync.inspect()).jobs[0].id;
		const cancelledP = page.waitForResponse(
			(r) =>
				r.request().method() === 'POST' &&
				new URL(r.url()).pathname === `/api/v1/actress-name-sync/jobs/${jobId}/cancel`,
		);
		await btn(page, 'Confirm cancellation').click();
		expect((await cancelledP).status()).toBe(200);
		expect((await sync.inspect()).jobs[0].cancelled).toBe(true);
		await sync.releaseWorker();
		await expect(status(page, 'Cancelled')).toBeVisible();
		const after = await sync.inspect();
		expect(after.tasks.filter((t) => t.status === 'applied')).toHaveLength(1);
		expect(after.tasks.filter((t) => t.status === 'cancelled')).toHaveLength(1);
		expect(after.credits).toEqual(before.credits);
	});
	test('restart resumes remaining work without a second job', async ({ page, sync }) => {
		await prepareReview(page, sync, [sync.fixture.actors.managed, sync.fixture.actors.managed2]);
		await confirm(page);
		await sync.waitForPause();
		await sync.restart({ pauseAfter: -1 });
		await page.reload();
		await history(page);
		await btn(page, 'View results').click();
		await completed(page);
		const after = await sync.inspect();
		expect(after.jobs).toHaveLength(1);
		expect(after.tasks.filter((t) => t.status === 'applied')).toHaveLength(2);
	});
});

test('lost confirmation response retries the same committed nonce after restart', async ({
	page,
	sync,
}) => {
	await prepareReview(page, sync);
	let original = '';
	await page.route(
		'**/api/v1/actress-name-sync/jobs',
		async (route) => {
			original = route.request().postDataJSON().review_id;
			expect((await route.fetch()).status()).toBe(202);
			await route.abort('failed');
		},
		{ times: 1 },
	);
	await consent(page).check();
	await btn(page, 'Confirm one-shot sync').click();
	await expect(btn(page, 'Retry same confirmation')).toBeVisible();
	expect((await sync.inspect()).jobs).toHaveLength(1);
	await sync.restart();
	await page.reload();
	await history(page);
	const reqP = page.waitForRequest(
		(r) => r.method() === 'POST' && r.url().endsWith('/actress-name-sync/jobs'),
	);
	await btn(page, 'Retry same confirmation').click();
	expect((await reqP).postDataJSON()).toEqual({ review_id: original, confirmed: true });
	await completed(page);
	expect((await sync.inspect()).jobs).toHaveLength(1);
});

test('unconfirmed review cannot survive server restart as permission', async ({ page, sync }) => {
	const before = await prepareReview(page, sync);
	await sync.restart();
	await consent(page).check();
	await btn(page, 'Confirm one-shot sync').click();
	await expect(dialog(page).getByRole('alert')).toContainText('expired');
	expect(await sync.inspect()).toEqual(before);
});

test('mobile keyboard dialog traps focus and ambiguous names never auto-select', async ({
	page,
	sync,
}, testInfo) => {
	await page.setViewportSize({ width: 390, height: 844 });
	await catalog(page, sync);
	const before = await sync.inspect();
	await select(page, [sync.fixture.actors.unchanged]);
	const d = dialog(page);
	await d.getByRole('searchbox').fill('同じ名前');
	await btn(page, 'Search offline evidence').click();
	await expect(btn(page, 'Choose this source identity')).toHaveCount(2);
	await expect(btn(page, 'Review proposed changes')).toBeDisabled();
	for (let i = 0; i < 18; i++) {
		await page.keyboard.press('Tab');
		expect(await d.evaluate((el) => el.contains(document.activeElement))).toBe(true);
	}
	await page.screenshot({ path: testInfo.outputPath('mobile-choices.png'), fullPage: true });
	const box = await d.boundingBox();
	expect(box!.x).toBeGreaterThanOrEqual(0);
	expect(box!.width).toBeLessThanOrEqual(390);
	expect(await d.evaluate((el) => el.scrollWidth <= el.clientWidth + 1)).toBe(true);
	await page.keyboard.press('Escape');
	expect(await sync.inspect()).toEqual(before);
});

test('new source query supersedes a held real older response', async ({ page, sync }) => {
	await catalog(page, sync);
	const a = sync.fixture.actors.unicode;
	await select(page, [a]);
	let release!: () => void, captured!: () => void, settled!: () => void;
	const routeSettled = new Promise<void>((r) => (settled = r));
	const hold = new Promise<void>((r) => (release = r));
	const seen = new Promise<void>((r) => (captured = r));
	await page.route('**/api/v1/actress-name-sync/sources?**', async (route) => {
		if (new URL(route.request().url()).searchParams.get('q') !== '同じ名前')
			return route.continue();
		const response = await route.fetch();
		captured();
		await hold;
		try {
			await route.fulfill({ response }).catch(() => {});
		} finally {
			settled();
		}
	});
	const d = dialog(page);
	try {
		await d.getByRole('searchbox').fill('同じ名前');
		await btn(page, 'Search offline evidence').click();
		await seen;
		await d.getByRole('searchbox').fill(a.source_id);
		await btn(page, 'Search offline evidence').click();
		await expect(d.getByText(a.source_id, { exact: true })).toBeVisible();
		release();
		await routeSettled;
		await expect(btn(page, 'Choose this source identity')).toHaveCount(1);
		for (const absent of ['r18-same-b', 'r18-unchanged'])
			await expect(d.getByText(absent, { exact: true })).toHaveCount(0);
		await expect(btn(page, 'Review proposed changes')).toBeDisabled();
		expect((await sync.inspect()).jobs).toHaveLength(0);
	} finally {
		release();
	}
});

test.describe('manual mutation while queued', () => {
	test.use({ syncOptions: { pauseAfter: 0 } });
	test('explicit clear fences confirmed work and preserves credit overrides', async ({
		page,
		sync,
	}) => {
		const a = sync.fixture.actors.managed;
		const before = await prepareReview(page, sync, [a]);
		await confirm(page);
		await sync.waitForPause();
		const r = await page.request.put(`/api/v1/actresses/${a.id}`, {
			data: {
				dmm_id: a.dmm_id,
				first_name: a.name,
				last_name: '',
				japanese_name: '',
				thumb_url: '',
				aliases: 'Keep local alias metadata',
			},
		});
		expect(r.ok(), await r.text()).toBe(true);
		await sync.releaseWorker();
		await completed(page);
		const after = await sync.inspect();
		expect(after.actors.find((x) => x.id === a.id)?.japanese_name).toBe('');
		expect(after.tasks[0].status).toBe('invalidated');
		expect(after.credits).toEqual(before.credits);
	});
});

test('repeated confirmation clicks create only one durable batch', async ({ page, sync }) => {
	await prepareReview(page, sync);
	let posts = 0;
	page.on('request', (r) => {
		if (r.method() === 'POST' && r.url().endsWith('/actress-name-sync/jobs')) posts++;
	});
	await consent(page).check();
	await btn(page, 'Confirm one-shot sync').dblclick();
	await completed(page);
	expect(posts).toBe(1);
	expect((await sync.inspect()).jobs).toHaveLength(1);
});

test('a selected actor deleted before review cannot create a stale identity update', async ({
	page,
	sync,
}) => {
	await catalog(page, sync);
	const a = sync.fixture.actors.managed2;
	await select(page, [a]);
	await choose(page, a);
	expect((await page.request.delete(`/api/v1/actresses/${a.id}`)).ok()).toBe(true);
	await btn(page, 'Review proposed changes').click();
	await expect(dialog(page).getByRole('alert')).toContainText('not found');
	expect((await sync.inspect()).jobs).toHaveLength(0);
});

test('missing Japanese source names never clear a local name', async ({ page, sync }) => {
	await catalog(page, sync);
	const before = await sync.inspect(),
		a = sync.fixture.actors.managed;
	await select(page, [a]);
	await choose(page, a, 'r18-missing-name');
	await btn(page, 'Review proposed changes').click();
	await expect(dialog(page).getByRole('alert')).toContainText('stale');
	expect(await sync.inspect()).toEqual(before);
});

for (const pending of ['sources', 'reviews', 'jobs'] as const)
	test(`navigation while ${pending} response is pending cannot authorize another batch`, async ({
		page,
		sync,
	}) => {
		await catalog(page, sync);
		const before = await sync.inspect(),
			a = sync.fixture.actors.managed;
		await select(page, [a]);
		if (pending !== 'sources') await choose(page, a);
		if (pending === 'jobs') await review(page);
		let release!: () => void, captured!: () => void, settled!: () => void;
		const hold = new Promise<void>((r) => (release = r));
		const received = new Promise<void>((r) => (captured = r));
		const routeSettled = new Promise<void>((r) => (settled = r));
		await page.route(
			`**/api/v1/actress-name-sync/${pending}*`,
			async (route) => {
				const response = await route.fetch();
				captured();
				await hold;
				try {
					await route.fulfill({ response }).catch(() => {});
				} finally {
					settled();
				}
			},
			{ times: 1 },
		);
		try {
			if (pending === 'sources') {
				await dialog(page).getByRole('searchbox').fill(a.source_id);
				await btn(page, 'Search offline evidence').click();
			} else if (pending === 'reviews') await btn(page, 'Review proposed changes').click();
			else {
				await consent(page).check();
				await btn(page, 'Confirm one-shot sync').click();
			}
			await received;
			await page.goto('/');
			release();
			await routeSettled;
			await page.goBack();
			await expect(catalogHeading(page)).toBeVisible();
			await expect(dialog(page)).not.toBeVisible();
			let after = await sync.inspect();
			expect(after.jobs).toHaveLength(pending === 'jobs' ? 1 : 0);
			expect(after.credits).toEqual(before.credits);
			await history(page);
			if (pending === 'jobs') {
				await btn(page, 'Retry same confirmation').click();
				await completed(page);
				expect((await sync.inspect()).jobs).toHaveLength(1);
			} else {
				await expect(btn(page, 'Retry same confirmation')).toHaveCount(0);
				expect(await sync.inspect()).toEqual(before);
			}
		} finally {
			release();
		}
	});

test('revoked session rejects confirmation and login never automatically replays it', async ({
	page,
	sync,
}) => {
	const before = await prepareReview(page, sync);
	expect((await page.request.post('/api/v1/auth/logout')).ok()).toBe(true);
	await consent(page).check();
	const rejectedP = page.waitForResponse(
		(r) => r.request().method() === 'POST' && r.url().endsWith('/actress-name-sync/jobs'),
	);
	await btn(page, 'Confirm one-shot sync').click();
	expect((await rejectedP).status()).toBe(401);
	expect(await sync.inspect()).toEqual(before);
	await page.reload();
	await page.getByLabel('Username', { exact: true }).fill('admin');
	await page.getByLabel('Password', { exact: true }).fill('adminpassword123');
	await page.getByRole('button', { name: 'Sign In', exact: true }).click();
	await expect(catalogHeading(page)).toBeVisible();
	await expect(dialog(page)).not.toBeVisible();
	expect(await sync.inspect()).toEqual(before);
	await history(page);
	expect(await sync.inspect()).toEqual(before);
});

test('explicit same-digest evidence reload preserves reviewed consent but never submits', async ({
	page,
	sync,
}) => {
	const before = await prepareReview(page, sync);
	await consent(page).check();
	await btn(page, 'Reload offline evidence').click();
	await expect(status(page, 'Evidence is unchanged.')).toBeVisible();
	await expect(consent(page)).toBeChecked();
	await expect(btn(page, 'Confirm one-shot sync')).toBeEnabled();
	expect(await sync.inspect()).toEqual(before);
	await confirm(page);
	await completed(page);
	expect((await sync.inspect()).jobs).toHaveLength(1);
});

test('changed evidence invalidates UI choices and consent without changing database state', async ({
	page,
	sync,
}, testInfo) => {
	const a = sync.fixture.actors.managed;
	const before = await prepareReview(page, sync, [a]);
	await consent(page).check();
	await sync.replaceEvidence('stale');
	await btn(page, 'Reload offline evidence').click();
	await expect(status(page, 'Evidence changed.')).toBeVisible();
	await expect(btn(page, 'Review proposed changes')).toBeDisabled();
	await expect(consent(page)).toHaveCount(0);
	await expect(dialog(page).getByText(sync.fixture.digests.stale, { exact: false })).toBeVisible();
	expect(await sync.inspect()).toEqual(before);
	await page.screenshot({ path: testInfo.outputPath('changed-evidence.png'), fullPage: true });
	await sync.replaceEvidence('ready');
	await btn(page, 'Reload offline evidence').click();
	await expect(dialog(page).getByText(sync.fixture.digests.ready, { exact: false })).toBeVisible();
	await choose(page, a);
	await review(page);
	await expect(btn(page, 'Confirm one-shot sync')).toBeDisabled();
	expect(await sync.inspect()).toEqual(before);
});

test('failed evidence reload preserves review and retries only by explicit action', async ({
	page,
	sync,
}) => {
	const before = await prepareReview(page, sync);
	await consent(page).check();
	await sync.replaceEvidence('corrupt');
	await btn(page, 'Reload offline evidence').click();
	await expect(dialog(page).getByRole('alert')).toContainText('last usable evidence');
	await expect(consent(page)).toBeChecked();
	expect(await sync.inspect()).toEqual(before);
	await sync.replaceEvidence('ready');
	await btn(page, 'Retry evidence reload').click();
	await expect(status(page, 'Evidence is unchanged.')).toBeVisible();
	expect(await sync.inspect()).toEqual(before);
});
