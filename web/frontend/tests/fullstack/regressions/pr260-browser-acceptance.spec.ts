import { expect, test } from '@playwright/test';
import {
	BACKEND_BASE,
	DEFAULT_INPUT_DIR,
	loginAgainstRealBackend,
	navigateToReviewPage,
	seedInputFiles,
	soleResult,
	submitScrape,
	waitForJobCompletion,
} from '../helpers';

let actressRestore: { id: number; payload: Record<string, unknown> } | undefined;
let createdActressID: number | undefined;

test.afterEach(async ({ request }) => {
	if (!actressRestore && !createdActressID) return;
	await loginAgainstRealBackend(request);
	if (createdActressID) {
		const r = await request.delete(`${BACKEND_BASE}/api/v1/actresses/${createdActressID}`, {
			failOnStatusCode: false,
		});
		createdActressID = undefined;
		expect(r.status(), await r.text()).toBe(200);
	}
	if (actressRestore) {
		const restore = actressRestore;
		actressRestore = undefined;
		const r = await request.put(`${BACKEND_BASE}/api/v1/actresses/${restore.id}`, {
			data: restore.payload,
			failOnStatusCode: false,
		});
		expect(r.status(), await r.text()).toBe(200);
	}
});

test('PR260 browser resolve then save and reload preserves canonical cast', async ({
	page,
	request,
}) => {
	test.setTimeout(120_000);
	await loginAgainstRealBackend(request);
	const runTag = String(Date.now() % 100000).padStart(5, '0');
	const targetID = `GOOD-${runTag}`;
	const targetFile = `${targetID}.mp4`;
	const editedTitle = `PR260 browser title ${runTag}`;
	await seedInputFiles([targetFile]);
	const existingResp = await request.get(`${BACKEND_BASE}/api/v1/actresses?limit=100`);
	expect(existingResp.ok(), await existingResp.text()).toBe(true);
	const existingTarget = (await existingResp.json()).actresses.find(
		(a: { dmm_id: number }) => a.dmm_id === 1,
	);
	if (existingTarget) {
		const payload = {
			dmm_id: existingTarget.dmm_id,
			first_name: existingTarget.first_name ?? '',
			last_name: existingTarget.last_name ?? '',
			japanese_name: existingTarget.japanese_name ?? '',
			thumb_url: existingTarget.thumb_url ?? '',
			aliases: existingTarget.aliases ?? '',
		};
		actressRestore = { id: existingTarget.id, payload };
		const rel = await request.put(`${BACKEND_BASE}/api/v1/actresses/${existingTarget.id}`, {
			data: { ...payload, dmm_id: 800000 + Number(runTag) },
			failOnStatusCode: false,
		});
		expect(rel.status(), await rel.text()).toBe(200);
	}
	const createActress = async (dmm_id: number, last_name: string) => {
		const r = await request.post(`${BACKEND_BASE}/api/v1/actresses`, {
			data: {
				dmm_id,
				first_name: `PR260${runTag}`,
				last_name,
				japanese_name: `PR260${runTag} ${last_name}`,
			},
			failOnStatusCode: false,
		});
		expect(r.status(), await r.text()).toBe(201);
		const body = await r.json();
		expect(body.verified).toBe(true);
		expect(body.id).toBeGreaterThan(0);
		return body;
	};
	const target = await createActress(1, 'Canonical');
	createdActressID = target.id;
	const relinkTarget = await createActress(900000 + Number(runTag), 'Relinked');

	const collisionJob = await submitScrape(request, {
		files: [`${DEFAULT_INPUT_DIR}/${targetFile}`],
	});
	const collisionResult = soleResult(
		await waitForJobCompletion(request, collisionJob, { timeoutMs: 120_000 }),
	).result;
	const initialRevision = (collisionResult as { revision?: number }).revision;
	expect(collisionResult.movie_id).toBe(targetID);
	let collisionList: { collisions: Array<Record<string, unknown>> } = { collisions: [] };
	await expect
		.poll(
			async () => {
				const r = await request.get(
					`${BACKEND_BASE}/api/v1/actresses/collisions?movie_id=${encodeURIComponent(collisionResult.movie_id)}`,
				);
				if (!r.ok()) return -1;
				collisionList = await r.json();
				return collisionList.collisions.length;
			},
			{ timeout: 30_000, intervals: [100, 250, 500] },
		)
		.toBe(1);
	expect(collisionList.collisions[0]).toMatchObject({
		movie_content_id: targetID,
		field: 'credited_name',
		status: 'open',
	});

	const batchPromise = page.waitForResponse(
		(r) =>
			r.url().includes(`/api/v1/batch/${collisionJob}`) && r.url().includes('include_data=true'),
	);
	await navigateToReviewPage(page, `${collisionJob}?view=detail`);
	const browserBody = (await (await batchPromise).json()) as {
		results: Record<string, { movie?: { code?: string } }>;
	};
	expect(Object.values(browserBody.results)[0]?.movie?.code).toBe(targetID);
	await expect(
		page.getByRole('region', { name: 'Actress-credit conflicts', exact: true }),
	).toBeVisible();

	await page.getByRole('button', { name: 'Relink', exact: true }).click();
	const chooser = page.getByRole('dialog', { name: 'Choose verified actress to relink' });
	await expect(chooser).toBeVisible();
	await chooser.getByRole('textbox', { name: 'Search verified actresses' }).fill(`PR260${runTag}`);
	await chooser.getByRole('button', { name: 'Search', exact: true }).click();
	const option = chooser.getByRole('button', {
		name: new RegExp(`^Relinked PR260${runTag} #${relinkTarget.id}(?:\\s|$)`),
	});
	await expect(option).toContainText(`Relinked PR260${runTag}`);
	await expect(option.getByText(`PR260${runTag} Relinked`, { exact: true })).toBeVisible();
	await expect(option.getByText(String(relinkTarget.dmm_id), { exact: true })).toBeVisible();
	await option.click();
	const resolvePromise = page.waitForResponse(
		(r) =>
			r.request().method() === 'POST' &&
			r.url().includes('/actresses/collisions/') &&
			r.url().endsWith('/resolve'),
	);
	await chooser.getByRole('button', { name: 'Confirm relink' }).click();
	expect((await resolvePromise).ok()).toBe(true);
	await expect(page.getByRole('button', { name: 'Relink', exact: true })).toHaveCount(0, {
		timeout: 30_000,
	});

	const titleInput = page
		.locator('label')
		.filter({ hasText: /^Title/ })
		.first()
		.locator('..')
		.locator('input')
		.first();
	await expect(titleInput).toHaveValue(new RegExp(`E2E Movie ${targetID}`));
	await titleInput.fill(editedTitle);
	await titleInput.press('Tab');
	const saveButton = page.getByRole('button', { name: /Save changes/ });
	await expect(saveButton).toBeVisible();
	const isSave = (method: string, url: string) =>
		method === 'PATCH' && url.includes(`/api/v1/batch/${collisionJob}/results/`);
	const saveReqP = page.waitForRequest((r) => isSave(r.method(), r.url()));
	const saveRespP = page.waitForResponse((r) => isSave(r.request().method(), r.url()));
	await saveButton.click();
	const [saveReq, saveResp] = await Promise.all([saveReqP, saveRespP]);
	expect(saveResp.ok(), await saveResp.text()).toBe(true);
	const savePayload = saveReq.postDataJSON();
	expect(savePayload.movie).toBeTruthy();
	expect(
		typeof savePayload.expected_result_revision === 'number' ||
			typeof savePayload.expected_result_revisions === 'object',
	).toBe(true);

	const afterBatch = await (
		await request.get(`${BACKEND_BASE}/api/v1/batch/${collisionJob}?include_data=true`)
	).json();
	const afterResult = Object.values(
		afterBatch.results as Record<string, { result_id: string; movie_id: string; revision: number }>,
	).find((r) => r.result_id === collisionResult.result_id);
	expect(afterResult?.movie_id).toBe(targetID);
	expect(afterResult?.revision).toBeGreaterThan(initialRevision ?? 0);
	const movie = (
		await (
			await request.get(`${BACKEND_BASE}/api/v1/movies/${encodeURIComponent(targetID)}`)
		).json()
	).movie;
	expect(movie).toMatchObject({ id: targetID, title: editedTitle });
	expect(movie.actresses).toHaveLength(1);
	expect(movie.actresses[0]).toMatchObject({
		id: relinkTarget.id,
		first_name: `PR260${runTag}`,
		last_name: 'Relinked',
		verified: true,
	});
	expect(movie.actresses[0].id).not.toBe(target.id);
	expect(
		(
			await (
				await request.get(
					`${BACKEND_BASE}/api/v1/actresses/collisions?movie_id=${encodeURIComponent(targetID)}`,
				)
			).json()
		).collisions,
	).toHaveLength(0);
	await page.reload();
	await page.waitForLoadState('networkidle');
	await expect(titleInput).toHaveValue(editedTitle);
	await expect(page.locator(`p[title="Relinked PR260${runTag}"]`)).toBeVisible();
});
