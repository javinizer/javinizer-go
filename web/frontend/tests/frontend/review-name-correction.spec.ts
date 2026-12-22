import { expect, test, type BrowserContext, type Locator, type Page } from '@playwright/test';
import type { ScraperResult } from '../../src/lib/api/types';
import { installReviewMockAPI, makeSingleResultJob, mockConfig } from './review-helpers';

const JOB_ID = 'name-correction-browser-job';
const RESULT_ID = 'name-correction-result';
const MOVIE_ID = 'NAME-001';
const RESULT_PATH = `/api/v1/batch/${JOB_ID}/results/${RESULT_ID}`;
const OVERRIDE_PATH = '/api/v1/scrapers/javlibrary/name-overrides/';
const ORIG = 'Lee Mary Jane';
const ENTITY = 'O&#39;Neil &amp; Jane';
const SCOPE = 'Use this correction for future scrapes only';

interface NameRule {
	source_name: string;
	first_name: string;
	last_name: string;
}
interface PutBody extends NameRule {
	expected_rule: NameRule | null;
}
type ProvState = 'unknown_order' | 'user_corrected' | 'native_unsplit' | 'single_name';
type SourceFixture = ScraperResult & {
	cast_name_provenance?: ({
		source: string;
		source_id: string;
		display_name: string;
		state: ProvState;
	} | null)[];
};

const prov = (source_id: string, display_name: string, state: ProvState) => ({
	source: 'javlibrary',
	source_id,
	display_name,
	state,
});
const sourceResults = (): SourceFixture[] => [
	{
		source: 'javlibrary',
		id: MOVIE_ID,
		title: 'Source title, not the current movie title',
		actresses: [
			{ first_name: 'Lee', last_name: 'Mary Jane' },
			{ japanese_name: '鈴木はるか' },
			{ first_name: 'Rin' },
			{ first_name: 'de', last_name: 'la Cruz Ana María' },
			{ first_name: 'O&#39;Neil', last_name: '&amp; Jane' },
			{ first_name: 'Haruka', last_name: 'Suzuki' },
			{ first_name: 'Legacy', last_name: 'Unknown' },
		],
		cast_name_provenance: [
			prov('a1', ORIG, 'unknown_order'),
			prov('a2', '鈴木はるか', 'native_unsplit'),
			prov('a3', 'Rin', 'single_name'),
			prov('a4', 'de la Cruz Ana María', 'unknown_order'),
			prov('a5', ENTITY, 'unknown_order'),
			prov('a6', 'Suzuki Haruka', 'user_corrected'),
			null,
		],
	},
];
const reviewJob = () =>
	makeSingleResultJob({
		jobId: JOB_ID,
		resultId: RESULT_ID,
		movieId: MOVIE_ID,
		movie: {
			title: 'Unchanged current movie',
			actresses: [{ id: 1, first_name: 'Original', last_name: 'Credit' }],
		},
		result: { field_sources: { title: 'javbus', actresses: 'javbus' } },
	});

async function mockAPI(context: BrowserContext) {
	const s = {
		rules: new Map<string, NameRule>(),
		gets: [] as string[],
		completedGets: [] as string[],
		getGates: new Map<string, Promise<void>>(),
		puts: [] as { id: string; body: PutBody }[],
		unexpected: [] as string[],
		forbiddenWrites: [] as string[],
		nextPut: 'success' as 'success' | 'conflict' | 'lost' | 'unavailable',
		concurrentRule: null as NameRule | null,
		putGate: null as Promise<void> | null,
	};
	const base = await installReviewMockAPI(context, {
		jobId: JOB_ID,
		resultId: RESULT_ID,
		movieId: MOVIE_ID,
		displayTitle: 'Unchanged current movie',
		locale: 'en',
		config: { ...mockConfig, output: { ...mockConfig.output, first_name_order: true } },
		scrapers: [{ name: 'javlibrary', display_title: 'JAVLibrary', enabled: true }],
		getJob: reviewJob,
		handle: async (route, method, path) => {
			if (method === 'GET' && path === `${RESULT_PATH}/sources`)
				return route.fulfill({ json: { results: sourceResults() } }).then(() => true);
			if (!path.startsWith(OVERRIDE_PATH)) return false;
			const id = decodeURIComponent(path.slice(OVERRIDE_PATH.length));
			if (method === 'GET') {
				s.gets.push(id);
				const rule = s.rules.get(id) ?? null;
				const gate = s.getGates.get(id);
				if (gate) await gate;
				await route.fulfill({ json: { rule } });
				s.completedGets.push(id);
				return true;
			}
			if (method !== 'PUT') return false;
			const body = route.request().postDataJSON() as PutBody;
			s.puts.push({ id, body });
			if (s.putGate) await s.putGate;
			if (s.nextPut === 'conflict') {
				if (s.concurrentRule) s.rules.set(id, s.concurrentRule);
				return route
					.fulfill({
						status: 409,
						json: { error: 'The saved correction changed. Reload before saving.' },
					})
					.then(() => true);
			}
			if (s.nextPut === 'unavailable')
				return route
					.fulfill({ status: 503, json: { error: 'Synthetic save unavailable' } })
					.then(() => true);
			const rule = {
				source_name: body.source_name,
				first_name: body.first_name,
				last_name: body.last_name,
			};
			s.rules.set(id, rule);
			await (s.nextPut === 'lost' ? route.abort('failed') : route.fulfill({ json: { rule } }));
			return true;
		},
	});
	s.unexpected = base.unexpected;
	s.forbiddenWrites = base.forbiddenWrites;
	return s;
}

const viewer = (p: Page) => p.getByRole('dialog', { name: 'Source Merge Resolver', exact: true });
const corr = (p: Page) => p.getByRole('dialog', { name: 'Correct source name', exact: true });
const given = (d: Locator) => d.getByRole('textbox', { name: 'Given name', exact: true });
const family = (d: Locator) => d.getByRole('textbox', { name: 'Family name', exact: true });
const btn = (d: Locator | Page, name: string) => d.getByRole('button', { name, exact: true });
const scope = (d: Locator) => d.getByRole('checkbox', { name: SCOPE, exact: true });
const savedMsg = (d: Locator) => d.getByText('Saved for future scrapes.', { exact: true });
const fill = async (d: Locator, f = 'Mary Jane', l = 'Lee') => {
	await given(d).fill(f);
	await family(d).fill(l);
};
const submit = async (d: Locator, f?: string, l?: string) => {
	await fill(d, f, l);
	await scope(d).check();
	await btn(d, 'Save for future scrapes').click();
};
const corrBtn = (p: Page, label = ORIG) => btn(viewer(p), `Correct name for ${label}`);

async function openSources(p: Page) {
	await p.goto(`/review/${JOB_ID}?view=detail`);
	await expect(p.getByText('Original Credit', { exact: true })).toBeVisible();
	await btn(p, 'Sources').click();
	const v = viewer(p);
	await expect(v).toBeVisible();
	await v.getByRole('button', { name: /^Actresses(?:\s|$)/ }).click();
	await expect(corrBtn(p)).toBeVisible();
	return v;
}
async function openCorr(p: Page, label = ORIG) {
	await corrBtn(p, label).click();
	const d = corr(p);
	await expect(d).toBeVisible();
	await expect(given(d)).toBeEnabled();
	return d;
}
async function expectUnchanged(p: Page, s: Awaited<ReturnType<typeof mockAPI>>) {
	await btn(viewer(p), 'Close').last().click();
	await expect(viewer(p)).not.toBeVisible();
	await expect(p.getByText('Original Credit', { exact: true })).toBeVisible();
	await expect(p.getByRole('heading', { name: 'Actresses (1)', exact: true })).toBeVisible();
	expect(s.forbiddenWrites).toEqual([]);
	expect(s.unexpected).toEqual([]);
}
const putItem = (
	id: string,
	source_name: string,
	first_name: string,
	last_name: string,
	expected_rule: NameRule | null = null,
) => ({ id, body: { source_name, first_name, last_name, expected_rule } });

test('saving a reviewed split is explicitly future-only and leaves current movie unchanged', async ({
	page,
	context,
}) => {
	const s = await mockAPI(context);
	await openSources(page);
	const d = await openCorr(page);
	await expect(d.getByText(ORIG, { exact: true })).toBeVisible();
	await expect(given(d)).toHaveValue('');
	await expect(family(d)).toHaveValue('');
	await expect(scope(d)).not.toBeChecked();
	await expect(btn(d, 'Save for future scrapes')).toBeDisabled();
	await fill(d, 'Lee', 'Mary Jane');
	await btn(d, 'Swap names').click();
	await expect(given(d)).toHaveValue('Mary Jane');
	await expect(family(d)).toHaveValue('Lee');
	await expect(btn(d, 'Save for future scrapes')).toBeDisabled();
	await scope(d).check();
	await page.screenshot({
		path: test.info().outputPath('name-correction-review.png'),
		fullPage: true,
	});
	await btn(d, 'Save for future scrapes').click();
	await expect(savedMsg(d)).toBeVisible();
	await expect(d).toContainText(/current movie/i);
	await expect(d).toContainText(/historical/i);
	expect(s.gets).toEqual(['a1']);
	expect(s.puts).toEqual([putItem('a1', ORIG, 'Mary Jane', 'Lee')]);
	await btn(d, 'Done').click();
	await expect(d).not.toBeVisible();
	await expect(viewer(page).getByText(ORIG, { exact: true }).first()).toBeVisible();
	await expectUnchanged(page, s);
});

test('Cancel and Escape discard draft without saving or closing source viewer', async ({
	page,
	context,
}) => {
	const s = await mockAPI(context);
	await openSources(page);
	for (const how of ['Cancel', 'Escape']) {
		const d = await openCorr(page);
		await expect(given(d)).toHaveValue('');
		await expect(scope(d)).not.toBeChecked();
		await fill(d);
		await scope(d).check();
		await (how === 'Cancel' ? btn(d, 'Cancel').click() : given(d).press('Escape'));
		await expect(d).not.toBeVisible();
		await expect(viewer(page)).toBeVisible();
		expect(s.puts).toEqual([]);
	}
	await expectUnchanged(page, s);
});

test('keyboard activation never bubbles into applying the source', async ({ page, context }) => {
	const s = await mockAPI(context);
	const v = await openSources(page);
	for (const key of ['Enter', 'Space']) {
		let release!: () => void;
		const n = s.gets.length;
		s.getGates.set('a1', new Promise<void>((r) => (release = r)));
		try {
			const c = corrBtn(page);
			await c.focus();
			await c.press(key);
			const d = corr(page);
			await expect(d).toBeVisible();
			await expect.poll(() => s.gets.length).toBe(n + 1);
			for (const b of [given(d), family(d)]) await expect(b).toBeDisabled();
			release();
			for (const b of [given(d), family(d)]) await expect(b).toBeEnabled();
			await given(d).focus();
			await given(d).pressSequentially('Jack');
			await family(d).focus();
			await family(d).pressSequentially('King');
			await expect(given(d)).toHaveValue('Jack');
			await expect(family(d)).toHaveValue('King');
			await btn(d, 'Cancel').click();
			await expect(v.getByRole('heading', { name: 'Actresses', exact: true })).toBeVisible();
		} finally {
			release();
			s.getGates.delete('a1');
		}
	}
	expect(s.puts).toEqual([]);
	await expectUnchanged(page, s);
});

test('rapid repeated submission sends one PUT while save is pending', async ({ page, context }) => {
	const s = await mockAPI(context);
	let release!: () => void;
	s.putGate = new Promise<void>((r) => (release = r));
	await openSources(page);
	const d = await openCorr(page);
	await fill(d);
	await scope(d).check();
	try {
		await btn(d, 'Save for future scrapes').evaluate((el) => {
			(el as HTMLButtonElement).click();
			(el as HTMLButtonElement).click();
		});
		await expect.poll(() => s.puts.length).toBe(1);
		await expect(given(d)).toBeDisabled();
	} finally {
		release();
	}
	await expect(savedMsg(d)).toBeVisible();
	expect(s.puts).toHaveLength(1);
	await btn(d, 'Done').click();
	await expectUnchanged(page, s);
});

test('409 preserves draft and requires explicit reload and re-review before replacing newer rule', async ({
	page,
	context,
}) => {
	const s = await mockAPI(context);
	const origRule: NameRule = { source_name: ORIG, first_name: 'Lee', last_name: 'Mary Jane' };
	const newer: NameRule = { source_name: ORIG, first_name: 'Lee Mary', last_name: 'Jane' };
	s.rules.set('a1', origRule);
	s.concurrentRule = newer;
	s.nextPut = 'conflict';
	await openSources(page);
	const d = await openCorr(page);
	await expect(given(d)).toHaveValue('Lee');
	await submit(d);
	await expect(btn(d, 'Reload saved correction')).toBeVisible();
	await expect(given(d)).toHaveValue('Mary Jane');
	await expect(btn(d, 'Save for future scrapes')).toBeDisabled();
	expect(s.puts[0].body.expected_rule).toEqual(origRule);
	s.nextPut = 'success';
	await btn(d, 'Reload saved correction').click();
	await expect(given(d)).toHaveValue('Lee Mary');
	await expect(scope(d)).not.toBeChecked();
	await expect(btn(d, 'Save for future scrapes')).toBeDisabled();
	await submit(d);
	await expect(savedMsg(d)).toBeVisible();
	expect(s.puts[1]).toEqual(putItem('a1', ORIG, 'Mary Jane', 'Lee', newer));
	await btn(d, 'Done').click();
	await expectUnchanged(page, s);
});

for (const failure of ['lost', 'unavailable'] as const) {
	test(`${failure === 'lost' ? 'lost response after commit' : 'server failure'} keeps draft without automatic retry`, async ({
		page,
		context,
	}) => {
		const s = await mockAPI(context);
		s.nextPut = failure;
		await openSources(page);
		const d = await openCorr(page);
		await submit(d);
		await expect(btn(d, 'Reload saved correction')).toBeVisible();
		await expect(given(d)).toHaveValue('Mary Jane');
		await expect(family(d)).toHaveValue('Lee');
		await expect(savedMsg(d)).not.toBeVisible();
		await expect(btn(d, 'Save for future scrapes')).toBeDisabled();
		s.nextPut = 'success';
		await btn(d, 'Reload saved correction').click();
		await expect.poll(() => s.gets.length).toBe(2);
		await expect(scope(d)).not.toBeChecked();
		await expect(btn(d, 'Save for future scrapes')).toBeDisabled();
		if (failure === 'lost') {
			await expect(given(d)).toHaveValue('Mary Jane');
			await expect(family(d)).toHaveValue('Lee');
		}
		expect(s.puts).toHaveLength(1);
		await btn(d, 'Cancel').click();
		await expectUnchanged(page, s);
	});
}

test('provenance labels remain exact, entities are not re-decoded, and only eligible entries offer correction', async ({
	page,
	context,
}) => {
	const s = await mockAPI(context);
	const v = await openSources(page);
	for (const l of [
		ORIG,
		'鈴木はるか',
		'Rin',
		'de la Cruz Ana María',
		ENTITY,
		'Suzuki Haruka',
		'Legacy Unknown',
	])
		await expect(v.getByText(l, { exact: true }).first()).toBeVisible();
	for (const l of [ORIG, 'de la Cruz Ana María', ENTITY, 'Suzuki Haruka'])
		await expect(corrBtn(page, l)).toBeVisible();
	for (const l of ['鈴木はるか', 'Rin', 'Legacy Unknown'])
		await expect(corrBtn(page, l)).toHaveCount(0);
	await expect(v.getByText("O'Neil & Jane", { exact: true })).toHaveCount(0);
	await expect(v.getByText(/\bverified\b/i)).toHaveCount(0);
	await expect(
		v.getByText('Name order unverified · original source label', { exact: true }),
	).toHaveCount(3);
	for (const t of ['Native name · kept unsplit', 'Single name · kept unsplit'])
		await expect(v.getByText(t, { exact: true })).toBeVisible();
	await expect(v.getByText(/^Name-order provenance unavailable\./)).toBeVisible();
	for (const [label, id, f, l] of [
		['de la Cruz Ana María', 'a4', 'Ana María', 'de la Cruz'],
		[ENTITY, 'a5', '&amp; Jane', 'O&#39;Neil'],
	] as const) {
		const d = await openCorr(page, label);
		await expect(d.getByText(label, { exact: true })).toBeVisible();
		if (label === ENTITY)
			await expect(d.getByText("O'Neil & Jane", { exact: true })).toHaveCount(0);
		await submit(d, f, l);
		await expect(savedMsg(d)).toBeVisible();
		expect(s.puts.at(-1)).toEqual(putItem(id, label, f, l));
		await btn(d, 'Done').click();
	}
	await expectUnchanged(page, s);
});

test('existing user correction, older-label CAS notice, and stale-load cancellation', async ({
	page,
	context,
}) => {
	const s = await mockAPI(context);
	const saved: NameRule = {
		source_name: 'Suzuki Haruka',
		first_name: 'Haruka',
		last_name: 'Suzuki',
	};
	const older: NameRule = { source_name: 'Lee Jane', first_name: 'Jane', last_name: 'Lee' };
	s.rules.set('a6', saved);
	s.rules.set('a1', older);
	s.rules.set('a4', {
		source_name: 'de la Cruz Ana María',
		first_name: 'Ana María',
		last_name: 'de la Cruz',
	});
	await openSources(page);
	const d6 = await openCorr(page, saved.source_name);
	await expect(given(d6)).toHaveValue('Haruka');
	await expect(family(d6)).toHaveValue('Suzuki');
	await submit(d6, 'Suzuki', 'Haruka');
	await expect(savedMsg(d6)).toBeVisible();
	expect(s.puts[0]).toEqual(putItem('a6', saved.source_name, 'Suzuki', 'Haruka', saved));
	await btn(d6, 'Done').click();
	const d1 = await openCorr(page);
	const notice = d1.getByText(/The saved correction is for a different source label:/);
	await expect(notice).toBeVisible();
	await expect(notice).toContainText(older.source_name);
	await expect(given(d1)).toHaveValue('');
	await submit(d1);
	await expect(savedMsg(d1)).toBeVisible();
	expect(s.puts[1]).toEqual(putItem('a1', ORIG, 'Mary Jane', 'Lee', older));
	await btn(d1, 'Done').click();
	let release!: () => void;
	s.getGates.set('a1', new Promise<void>((r) => (release = r)));
	try {
		await corrBtn(page).click();
		const first = corr(page);
		await expect(first).toBeVisible();
		await expect(given(first)).toBeDisabled();
		await btn(first, 'Cancel').click();
		const newer = await openCorr(page, 'de la Cruz Ana María');
		await expect(given(newer)).toHaveValue('Ana María');
		await fill(newer, 'de la Cruz', 'Ana María');
		await scope(newer).check();
		release();
		await expect.poll(() => s.completedGets.slice(-2)).toEqual(['a4', 'a1']);
		await expect(corr(page)).toHaveCount(1);
		await expect(given(newer)).toHaveValue('de la Cruz');
		await expect(family(newer)).toHaveValue('Ana María');
		await expect(btn(newer, 'Save for future scrapes')).toBeEnabled();
		await btn(newer, 'Cancel').click();
	} finally {
		release();
	}
	await expectUnchanged(page, s);
});
