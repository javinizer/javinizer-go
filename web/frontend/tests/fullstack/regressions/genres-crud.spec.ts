import { test, expect, type APIRequestContext, type Page } from '@playwright/test';
import { BACKEND_BASE, loginAgainstRealBackend } from '../helpers';

const TEST_PREFIX = 'E2E-GENRE-';
const HEADING = 'Genres';

interface GenreReplacement {
	id: number;
	original: string;
	replacement: string;
}

async function listGenreReplacements(api: APIRequestContext): Promise<GenreReplacement[]> {
	const resp = await api.get(`${BACKEND_BASE}/api/v1/genres/replacements?limit=1000`);
	expect(resp.ok(), `list genres failed: ${resp.status()}`).toBeTruthy();
	const body = (await resp.json()) as { replacements: GenreReplacement[] };
	return body.replacements ?? [];
}

async function createGenreReplacement(
	api: APIRequestContext,
	original: string,
	replacement: string,
): Promise<GenreReplacement> {
	const resp = await api.post(`${BACKEND_BASE}/api/v1/genres/replacements`, {
		data: { original, replacement },
	});
	expect(resp.ok(), `create genre failed: ${resp.status()} ${await resp.text()}`).toBeTruthy();
	return (await resp.json()) as GenreReplacement;
}

async function deleteGenreReplacement(api: APIRequestContext, id: number): Promise<void> {
	const resp = await api.delete(`${BACKEND_BASE}/api/v1/genres/replacements?id=${id}`);
	expect(resp.ok(), `delete genre ${id} failed: ${resp.status()}`).toBeTruthy();
}

async function cleanupTestReplacements(api: APIRequestContext): Promise<void> {
	const all = await listGenreReplacements(api);
	await Promise.all(
		all
			.filter((r) => r.original.startsWith(TEST_PREFIX))
			.map((r) => deleteGenreReplacement(api, r.id).catch(() => {})),
	);
}

async function navigateToGenres(page: Page): Promise<void> {
	await page.goto('/genres');
	await expect(page.getByRole('heading', { name: HEADING, exact: true })).toBeVisible({
		timeout: 15_000,
	});
	await expect(page.getByPlaceholder('e.g., HD')).toBeVisible({ timeout: 10_000 });
}

test.describe('/genres: real CRUD UI against the e2emock backend', () => {
	test.afterEach(async ({ request }: { request: APIRequestContext }) => {
		await cleanupTestReplacements(request);
	});

	test('list renders a pre-created replacement row', async ({
		page,
		request,
	}: {
		page: Page;
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);
		const original = `${TEST_PREFIX}LIST-${Date.now()}`;
		const replacement = 'High Definition';
		await createGenreReplacement(request, original, replacement);

		await navigateToGenres(page);

		await expect(page.getByText(original, { exact: true })).toBeVisible({ timeout: 10_000 });
		await expect(page.getByText(replacement, { exact: true })).toBeVisible();
	});

	test('add → row renders → edit → replacement updates → delete → row gone', async ({
		page,
		request,
	}: {
		page: Page;
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);
		await navigateToGenres(page);

		const original = `${TEST_PREFIX}CRUD-${Date.now()}`;
		const replacement = 'First Replacement';
		const addRuleCard = page
			.getByText('Add a new genre replacement rule')
			.locator('xpath=ancestor::div[contains(@class,"card")][1]');
		await addRuleCard.getByPlaceholder('e.g., HD').fill(original);
		await addRuleCard.getByPlaceholder('e.g., High Definition').fill(replacement);
		await addRuleCard.getByRole('button', { name: /^Add$/ }).click();

		await expect(page.getByText(original, { exact: true })).toBeVisible({ timeout: 10_000 });
		await expect(page.getByText(replacement, { exact: true })).toBeVisible();

		const originalCell = page.getByText(original, { exact: true });
		await originalCell.locator('xpath=following-sibling::div//button[@title="Edit"]').click();

		const editInput = page.locator('input.font-mono:not([disabled])').last();
		await editInput.fill('Edited Replacement');
		await page.getByRole('button', { name: /^Save$/ }).click();

		await expect(page.getByText('Edited Replacement', { exact: true })).toBeVisible({
			timeout: 10_000,
		});

		const originalCellAfter = page.getByText(original, { exact: true });
		await originalCellAfter
			.locator('xpath=following-sibling::div//button[@title="Delete"]')
			.click();

		await expect(page.getByText(original, { exact: true })).toHaveCount(0, { timeout: 10_000 });
	});

	test('search filters the list + sort toggles the order', async ({
		page,
		request,
	}: {
		page: Page;
		request: APIRequestContext;
	}) => {
		await loginAgainstRealBackend(request);
		const a = await createGenreReplacement(request, `${TEST_PREFIX}ALPHA-${Date.now()}`, 'A-Rep');
		const b = await createGenreReplacement(request, `${TEST_PREFIX}BETA-${Date.now()}`, 'B-Rep');

		await navigateToGenres(page);

		await expect(page.getByText(a.original, { exact: true })).toBeVisible({ timeout: 10_000 });
		await expect(page.getByText(b.original, { exact: true })).toBeVisible();

		await page.getByPlaceholder('Search by original or replacement...').fill('ALPHA');
		await expect(page.getByText(a.original, { exact: true })).toBeVisible();
		await expect(page.getByText(b.original, { exact: true })).toHaveCount(0);

		await page.getByTitle('Clear search').click();
		await expect(page.getByText(b.original, { exact: true })).toBeVisible({ timeout: 10_000 });

		const sortBtn = page.getByTitle('Toggle sort order');
		await expect(sortBtn).toContainText('A-Z');

		await sortBtn.click();
		await expect(sortBtn).toContainText('Z-A');
		await expect(page.getByText(a.original, { exact: true })).toBeVisible();
		await expect(page.getByText(b.original, { exact: true })).toBeVisible();
	});
});
