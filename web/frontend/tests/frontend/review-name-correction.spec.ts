import { expect, test, type BrowserContext, type Locator, type Page } from '@playwright/test';
import type { ScraperResult } from '../../src/lib/api/types';
import { installReviewMockAPI, makeSingleResultJob, mockConfig } from './review-helpers';

const JOB_ID = 'name-correction-browser-job';
const RESULT_ID = 'name-correction-result';
const MOVIE_ID = 'NAME-001';
const RESULT_PATH = `/api/v1/batch/${JOB_ID}/results/${RESULT_ID}`;
const OVERRIDE_PATH = '/api/v1/scrapers/javlibrary/name-overrides/';
const ORIGINAL_LABEL = 'Lee Mary Jane';
const ENTITY_LABEL = 'O&#39;Neil &amp; Jane';
const SCOPE_LABEL = 'Use this correction for future scrapes only';

interface NameRule {
	source_name: string;
	first_name: string;
	last_name: string;
}
interface PutCorrection extends NameRule {
	expected_rule: NameRule | null;
}
interface Provenance {
	source: string;
	source_id: string;
	display_name: string;
	state: 'unknown_order' | 'user_corrected' | 'native_unsplit' | 'single_name';
}
type SourceFixture = ScraperResult & { cast_name_provenance?: (Provenance | null)[] };

const prov = (source_id: string, display_name: string, state: Provenance['state']): Provenance => ({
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
			prov('a1', ORIGINAL_LABEL, 'unknown_order'),
			prov('a2', '鈴木はるか', 'native_unsplit'),
			prov('a3', 'Rin', 'single_name'),
			prov('a4', 'de la Cruz Ana María', 'unknown_order'),
			prov('a5', ENTITY_LABEL, 'unknown_order'),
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
	const state = {
		rules: new Map<string, NameRule>(),
		gets: [] as string[],
		completedGets: [] as string[],
		getGates: new Map<string, Promise<void>>(),
		puts: [] as { id: string; body: PutCorrection }[],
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
			if (method === 'GET' && path === `${RESULT_PATH}/sources`) {
				await route.fulfill({ json: { results: sourceResults() } });
				return true;
			}
			if (!path.startsWith(OVERRIDE_PATH)) return false;
			const id = decodeURIComponent(path.slice(OVERRIDE_PATH.length));
			if (method === 'GET') {
				state.gets.push(id);
				const rule = state.rules.get(id) ?? null;
				const gate = state.getGates.get(id);
				if (gate) await gate;
				await route.fulfill({ json: { rule } });
				state.completedGets.push(id);
				return true;
			}
			if (method === 'PUT') {
				const body = route.request().postDataJSON() as PutCorrection;
				state.puts.push({ id, body });
				if (state.putGate) await state.putGate;
				if (state.nextPut === 'conflict') {
					if (state.concurrentRule) state.rules.set(id, state.concurrentRule);
					await route.fulfill({
						status: 409,
						json: { error: 'The saved correction changed. Reload before saving.' },
					});
					return true;
				}
				if (state.nextPut === 'unavailable') {
					await route.fulfill({ status: 503, json: { error: 'Synthetic save unavailable' } });
					return true;
				}
				const rule = {
					source_name: body.source_name,
					first_name: body.first_name,
					last_name: body.last_name,
				};
				state.rules.set(id, rule);
				if (state.nextPut === 'lost') await route.abort('failed');
				else await route.fulfill({ json: { rule } });
				return true;
			}
			return false;
		},
	});
	state.unexpected = base.unexpected;
	state.forbiddenWrites = base.forbiddenWrites;
	return state;
}

type MockState = Awaited<ReturnType<typeof mockAPI>>;
const sourceViewer = (page: Page) =>
	page.getByRole('dialog', { name: 'Source Merge Resolver', exact: true });
const correctionDialog = (page: Page) =>
	page.getByRole('dialog', { name: 'Correct source name', exact: true });
const givenBox = (dialog: Locator) =>
	dialog.getByRole('textbox', { name: 'Given name', exact: true });
const familyBox = (dialog: Locator) =>
	dialog.getByRole('textbox', { name: 'Family name', exact: true });
const saveButton = (dialog: Locator) =>
	dialog.getByRole('button', { name: 'Save for future scrapes', exact: true });
const scopeCheckbox = (dialog: Locator) =>
	dialog.getByRole('checkbox', { name: SCOPE_LABEL, exact: true });

async function openSources(page: Page) {
	await page.goto(`/review/${JOB_ID}?view=detail`);
	await expect(page.getByText('Original Credit', { exact: true })).toBeVisible();
	await page.getByRole('button', { name: 'Sources', exact: true }).click();
	const viewer = sourceViewer(page);
	await expect(viewer).toBeVisible();
	await viewer.getByRole('button', { name: /^Actresses(?:\s|$)/ }).click();
	await expect(
		viewer.getByRole('button', { name: `Correct name for ${ORIGINAL_LABEL}`, exact: true }),
	).toBeVisible();
	return viewer;
}

async function openCorrection(page: Page, label = ORIGINAL_LABEL) {
	await sourceViewer(page)
		.getByRole('button', { name: `Correct name for ${label}`, exact: true })
		.click();
	const dialog = correctionDialog(page);
	await expect(dialog).toBeVisible();
	await expect(givenBox(dialog)).toBeEnabled();
	return dialog;
}

async function fillCorrection(dialog: Locator, first = 'Mary Jane', last = 'Lee') {
	await givenBox(dialog).fill(first);
	await familyBox(dialog).fill(last);
}

async function expectCurrentMovieUnchanged(page: Page, state: MockState) {
	await sourceViewer(page).getByRole('button', { name: 'Close', exact: true }).last().click();
	await expect(sourceViewer(page)).not.toBeVisible();
	await expect(page.getByText('Original Credit', { exact: true })).toBeVisible();
	await expect(page.getByRole('heading', { name: 'Actresses (1)', exact: true })).toBeVisible();
	expect(state.forbiddenWrites).toEqual([]);
	expect(state.unexpected).toEqual([]);
}

test('saving a reviewed split is explicitly future-only and leaves current movie unchanged', async ({
	page,
	context,
}) => {
	const state = await mockAPI(context);
	await openSources(page);
	const dialog = await openCorrection(page);
	await expect(dialog.getByText(ORIGINAL_LABEL, { exact: true })).toBeVisible();
	await expect(givenBox(dialog)).toHaveValue('');
	await expect(familyBox(dialog)).toHaveValue('');
	await expect(scopeCheckbox(dialog)).not.toBeChecked();
	await expect(saveButton(dialog)).toBeDisabled();

	await fillCorrection(dialog, 'Lee', 'Mary Jane');
	await dialog.getByRole('button', { name: 'Swap names', exact: true }).click();
	await expect(givenBox(dialog)).toHaveValue('Mary Jane');
	await expect(familyBox(dialog)).toHaveValue('Lee');
	await expect(saveButton(dialog)).toBeDisabled();
	await scopeCheckbox(dialog).check();
	await page.screenshot({
		path: test.info().outputPath('name-correction-review.png'),
		fullPage: true,
	});
	await saveButton(dialog).click();
	await expect(dialog.getByText('Saved for future scrapes.', { exact: true })).toBeVisible();
	await expect(dialog).toContainText(/current movie/i);
	await expect(dialog).toContainText(/historical/i);
	expect(state.gets).toEqual(['a1']);
	expect(state.puts).toEqual([
		{
			id: 'a1',
			body: {
				source_name: ORIGINAL_LABEL,
				first_name: 'Mary Jane',
				last_name: 'Lee',
				expected_rule: null,
			},
		},
	]);
	await dialog.getByRole('button', { name: 'Done', exact: true }).click();
	await expect(dialog).not.toBeVisible();
	await expect(sourceViewer(page).getByText(ORIGINAL_LABEL, { exact: true }).first()).toBeVisible();
	await expectCurrentMovieUnchanged(page, state);
});

test('Cancel and Escape discard draft without saving or closing source viewer', async ({
	page,
	context,
}) => {
	const state = await mockAPI(context);
	await openSources(page);
	for (const dismissal of ['Cancel', 'Escape']) {
		const dialog = await openCorrection(page);
		await expect(givenBox(dialog)).toHaveValue('');
		await expect(scopeCheckbox(dialog)).not.toBeChecked();
		await fillCorrection(dialog);
		await scopeCheckbox(dialog).check();
		if (dismissal === 'Cancel')
			await dialog.getByRole('button', { name: 'Cancel', exact: true }).click();
		else await givenBox(dialog).press('Escape');
		await expect(dialog).not.toBeVisible();
		await expect(sourceViewer(page)).toBeVisible();
		expect(state.puts).toEqual([]);
	}
	await expectCurrentMovieUnchanged(page, state);
});

test('keyboard activation never bubbles into applying the source', async ({ page, context }) => {
	const state = await mockAPI(context);
	const viewer = await openSources(page);
	for (const key of ['Enter', 'Space']) {
		let releaseRead!: () => void;
		const readCount = state.gets.length;
		state.getGates.set(
			'a1',
			new Promise<void>((r) => {
				releaseRead = r;
			}),
		);
		try {
			const correction = viewer.getByRole('button', {
				name: `Correct name for ${ORIGINAL_LABEL}`,
				exact: true,
			});
			await correction.focus();
			await correction.press(key);
			const dialog = correctionDialog(page);
			await expect(dialog).toBeVisible();
			await expect.poll(() => state.gets.length).toBe(readCount + 1);
			await expect(givenBox(dialog)).toBeDisabled();
			await expect(familyBox(dialog)).toBeDisabled();
			releaseRead();
			await expect(givenBox(dialog)).toBeEnabled();
			await expect(familyBox(dialog)).toBeEnabled();
			await givenBox(dialog).focus();
			await givenBox(dialog).pressSequentially('Jack');
			await familyBox(dialog).focus();
			await familyBox(dialog).pressSequentially('King');
			await expect(givenBox(dialog)).toHaveValue('Jack');
			await expect(familyBox(dialog)).toHaveValue('King');
			await dialog.getByRole('button', { name: 'Cancel', exact: true }).click();
			await expect(viewer.getByRole('heading', { name: 'Actresses', exact: true })).toBeVisible();
		} finally {
			releaseRead();
			state.getGates.delete('a1');
		}
	}
	expect(state.puts).toEqual([]);
	await expectCurrentMovieUnchanged(page, state);
});

test('rapid repeated submission sends one PUT while save is pending', async ({ page, context }) => {
	const state = await mockAPI(context);
	let releasePut!: () => void;
	state.putGate = new Promise<void>((r) => {
		releasePut = r;
	});
	await openSources(page);
	const dialog = await openCorrection(page);
	await fillCorrection(dialog);
	await scopeCheckbox(dialog).check();
	try {
		await saveButton(dialog).evaluate((el) => {
			(el as HTMLButtonElement).click();
			(el as HTMLButtonElement).click();
		});
		await expect.poll(() => state.puts.length).toBe(1);
		await expect(givenBox(dialog)).toBeDisabled();
	} finally {
		releasePut();
	}
	await expect(dialog.getByText('Saved for future scrapes.', { exact: true })).toBeVisible();
	expect(state.puts).toHaveLength(1);
	await dialog.getByRole('button', { name: 'Done', exact: true }).click();
	await expectCurrentMovieUnchanged(page, state);
});

test('409 preserves draft and requires explicit reload and re-review before replacing newer rule', async ({
	page,
	context,
}) => {
	const state = await mockAPI(context);
	const originalRule: NameRule = {
		source_name: ORIGINAL_LABEL,
		first_name: 'Lee',
		last_name: 'Mary Jane',
	};
	const newerRule: NameRule = {
		source_name: ORIGINAL_LABEL,
		first_name: 'Lee Mary',
		last_name: 'Jane',
	};
	state.rules.set('a1', originalRule);
	state.concurrentRule = newerRule;
	state.nextPut = 'conflict';
	await openSources(page);
	const dialog = await openCorrection(page);
	await expect(givenBox(dialog)).toHaveValue('Lee');
	await fillCorrection(dialog);
	await scopeCheckbox(dialog).check();
	await saveButton(dialog).click();
	const reload = dialog.getByRole('button', { name: 'Reload saved correction', exact: true });
	await expect(reload).toBeVisible();
	await expect(givenBox(dialog)).toHaveValue('Mary Jane');
	await expect(saveButton(dialog)).toBeDisabled();
	expect(state.puts[0].body.expected_rule).toEqual(originalRule);

	state.nextPut = 'success';
	await reload.click();
	await expect(givenBox(dialog)).toHaveValue('Lee Mary');
	await expect(scopeCheckbox(dialog)).not.toBeChecked();
	await expect(saveButton(dialog)).toBeDisabled();
	await fillCorrection(dialog);
	await scopeCheckbox(dialog).check();
	await saveButton(dialog).click();
	await expect(dialog.getByText('Saved for future scrapes.', { exact: true })).toBeVisible();
	expect(state.puts[1].body).toEqual({
		source_name: ORIGINAL_LABEL,
		first_name: 'Mary Jane',
		last_name: 'Lee',
		expected_rule: newerRule,
	});
	await dialog.getByRole('button', { name: 'Done', exact: true }).click();
	await expectCurrentMovieUnchanged(page, state);
});

for (const failure of ['lost', 'unavailable'] as const) {
	test(`${failure === 'lost' ? 'lost response after commit' : 'server failure'} keeps draft without automatic retry`, async ({
		page,
		context,
	}) => {
		const state = await mockAPI(context);
		state.nextPut = failure;
		await openSources(page);
		const dialog = await openCorrection(page);
		await fillCorrection(dialog);
		await scopeCheckbox(dialog).check();
		await saveButton(dialog).click();
		const reload = dialog.getByRole('button', { name: 'Reload saved correction', exact: true });
		await expect(reload).toBeVisible();
		await expect(givenBox(dialog)).toHaveValue('Mary Jane');
		await expect(familyBox(dialog)).toHaveValue('Lee');
		await expect(dialog.getByText('Saved for future scrapes.', { exact: true })).not.toBeVisible();
		await expect(saveButton(dialog)).toBeDisabled();
		state.nextPut = 'success';
		await reload.click();
		await expect.poll(() => state.gets.length).toBe(2);
		await expect(scopeCheckbox(dialog)).not.toBeChecked();
		await expect(saveButton(dialog)).toBeDisabled();
		if (failure === 'lost') {
			await expect(givenBox(dialog)).toHaveValue('Mary Jane');
			await expect(familyBox(dialog)).toHaveValue('Lee');
		}
		expect(state.puts).toHaveLength(1);
		await dialog.getByRole('button', { name: 'Cancel', exact: true }).click();
		await expectCurrentMovieUnchanged(page, state);
	});
}

test('provenance labels remain exact, entities are not re-decoded, and only eligible entries offer correction', async ({
	page,
	context,
}) => {
	const state = await mockAPI(context);
	const viewer = await openSources(page);
	for (const label of [
		ORIGINAL_LABEL,
		'鈴木はるか',
		'Rin',
		'de la Cruz Ana María',
		ENTITY_LABEL,
		'Suzuki Haruka',
		'Legacy Unknown',
	]) {
		await expect(viewer.getByText(label, { exact: true }).first()).toBeVisible();
	}
	for (const label of [ORIGINAL_LABEL, 'de la Cruz Ana María', ENTITY_LABEL, 'Suzuki Haruka']) {
		await expect(
			viewer.getByRole('button', { name: `Correct name for ${label}`, exact: true }),
		).toBeVisible();
	}
	for (const label of ['鈴木はるか', 'Rin', 'Legacy Unknown']) {
		await expect(
			viewer.getByRole('button', { name: `Correct name for ${label}`, exact: true }),
		).toHaveCount(0);
	}
	await expect(viewer.getByText("O'Neil & Jane", { exact: true })).toHaveCount(0);
	await expect(viewer.getByText(/\bverified\b/i)).toHaveCount(0);
	await expect(
		viewer.getByText('Name order unverified · original source label', { exact: true }),
	).toHaveCount(3);
	await expect(viewer.getByText('Native name · kept unsplit', { exact: true })).toBeVisible();
	await expect(viewer.getByText('Single name · kept unsplit', { exact: true })).toBeVisible();
	await expect(viewer.getByText(/^Name-order provenance unavailable\./)).toBeVisible();

	for (const [label, id, first, last] of [
		['de la Cruz Ana María', 'a4', 'Ana María', 'de la Cruz'],
		[ENTITY_LABEL, 'a5', '&amp; Jane', 'O&#39;Neil'],
	] as const) {
		const dialog = await openCorrection(page, label);
		await expect(dialog.getByText(label, { exact: true })).toBeVisible();
		if (label === ENTITY_LABEL)
			await expect(dialog.getByText("O'Neil & Jane", { exact: true })).toHaveCount(0);
		await fillCorrection(dialog, first, last);
		await scopeCheckbox(dialog).check();
		await saveButton(dialog).click();
		await expect(dialog.getByText('Saved for future scrapes.', { exact: true })).toBeVisible();
		expect(state.puts.at(-1)).toEqual({
			id,
			body: { source_name: label, first_name: first, last_name: last, expected_rule: null },
		});
		await dialog.getByRole('button', { name: 'Done', exact: true }).click();
	}
	await expectCurrentMovieUnchanged(page, state);
});

test('existing user correction, older-label CAS notice, and stale-load cancellation', async ({
	page,
	context,
}) => {
	const state = await mockAPI(context);
	const saved: NameRule = {
		source_name: 'Suzuki Haruka',
		first_name: 'Haruka',
		last_name: 'Suzuki',
	};
	const olderRule: NameRule = { source_name: 'Lee Jane', first_name: 'Jane', last_name: 'Lee' };
	state.rules.set('a6', saved);
	state.rules.set('a1', olderRule);
	state.rules.set('a4', {
		source_name: 'de la Cruz Ana María',
		first_name: 'Ana María',
		last_name: 'de la Cruz',
	});
	await openSources(page);

	const d6 = await openCorrection(page, saved.source_name);
	await expect(givenBox(d6)).toHaveValue('Haruka');
	await expect(familyBox(d6)).toHaveValue('Suzuki');
	await fillCorrection(d6, 'Suzuki', 'Haruka');
	await scopeCheckbox(d6).check();
	await saveButton(d6).click();
	await expect(d6.getByText('Saved for future scrapes.', { exact: true })).toBeVisible();
	expect(state.puts[0]).toEqual({
		id: 'a6',
		body: {
			source_name: saved.source_name,
			first_name: 'Suzuki',
			last_name: 'Haruka',
			expected_rule: saved,
		},
	});
	await d6.getByRole('button', { name: 'Done', exact: true }).click();

	const d1 = await openCorrection(page);
	const notice = d1.getByText(/The saved correction is for a different source label:/);
	await expect(notice).toBeVisible();
	await expect(notice).toContainText(olderRule.source_name);
	await expect(givenBox(d1)).toHaveValue('');
	await fillCorrection(d1);
	await scopeCheckbox(d1).check();
	await saveButton(d1).click();
	await expect(d1.getByText('Saved for future scrapes.', { exact: true })).toBeVisible();
	expect(state.puts[1]).toEqual({
		id: 'a1',
		body: {
			source_name: ORIGINAL_LABEL,
			first_name: 'Mary Jane',
			last_name: 'Lee',
			expected_rule: olderRule,
		},
	});
	await d1.getByRole('button', { name: 'Done', exact: true }).click();

	let releaseOldRead!: () => void;
	state.getGates.set(
		'a1',
		new Promise<void>((r) => {
			releaseOldRead = r;
		}),
	);
	try {
		await sourceViewer(page)
			.getByRole('button', { name: `Correct name for ${ORIGINAL_LABEL}`, exact: true })
			.click();
		const firstDialog = correctionDialog(page);
		await expect(firstDialog).toBeVisible();
		await expect(givenBox(firstDialog)).toBeDisabled();
		await firstDialog.getByRole('button', { name: 'Cancel', exact: true }).click();
		const newerDialog = await openCorrection(page, 'de la Cruz Ana María');
		await expect(givenBox(newerDialog)).toHaveValue('Ana María');
		await fillCorrection(newerDialog, 'de la Cruz', 'Ana María');
		await scopeCheckbox(newerDialog).check();
		releaseOldRead();
		await expect.poll(() => state.completedGets.slice(-2)).toEqual(['a4', 'a1']);
		await expect(correctionDialog(page)).toHaveCount(1);
		await expect(givenBox(newerDialog)).toHaveValue('de la Cruz');
		await expect(familyBox(newerDialog)).toHaveValue('Ana María');
		await expect(saveButton(newerDialog)).toBeEnabled();
		await newerDialog.getByRole('button', { name: 'Cancel', exact: true }).click();
	} finally {
		releaseOldRead();
	}
	await expectCurrentMovieUnchanged(page, state);
});
