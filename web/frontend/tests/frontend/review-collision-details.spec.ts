import { expect, test, type Locator } from '@playwright/test';
import type { CreditCollision } from '../../src/lib/api/types';
import { createRequire } from 'node:module';
import { installReviewMockAPI, makeSingleResultJob } from './review-helpers';
const { installOfflineEvidenceBrowserGuard } = createRequire(import.meta.url)(
	'../fullstack/helpers/offline-evidence-browser.cjs',
);

async function expectUnobscuredInViewport(locator: Locator) {
	await expect(locator).toBeVisible();
	await expect
		.poll(() =>
			locator.evaluate((el) => {
				const b = el.getBoundingClientRect();
				const hit = document.elementFromPoint(b.x + b.width / 2, b.y + b.height / 2);
				return {
					inViewport:
						b.width > 0 &&
						b.height > 0 &&
						b.left >= 0 &&
						b.top >= 0 &&
						b.right <= document.documentElement.clientWidth &&
						b.bottom <= window.innerHeight,
					unobscured: hit !== null && el.contains(hit),
				};
			}),
		)
		.toEqual({ inViewport: true, unobscured: true });
}
const centerInViewport = (l: Locator) =>
	l.evaluate((el) =>
		el.scrollIntoView({ block: 'center', inline: 'nearest', behavior: 'instant' }),
	);

for (const width of [1280, 390]) {
	test(`same-name conflicts expose identities and safe relinking at ${width}px`, async ({
		page,
		context,
	}) => {
		await page.setViewportSize({ width, height: 900 });
		await installOfflineEvidenceBrowserGuard(context);
		const external: string[] = [];
		context.on('request', (req) => {
			if (!['localhost', '127.0.0.1', '[::1]'].includes(new URL(req.url()).hostname))
				external.push(req.url());
		});
		const identity = {
			id: 7,
			dmm_id: 0,
			first_name: 'Nagisa',
			last_name: 'Hazuki',
			japanese_name: '',
			verified: false,
		};
		const targets = [
			{ ...identity, id: 8, dmm_id: 1109243, japanese_name: '葉月なぎさ', verified: true },
			{ ...identity, id: 9, dmm_id: 1034095, japanese_name: '葉月渚', verified: true },
		];
		const longPrefix = 'https://images.invalid/' + 'shared-path/'.repeat(25);
		const baseCollision = {
			credit_id: 1,
			movie_content_id: 'identities',
			status: 'open' as const,
			occurrences: 1,
			current_actress_id: 7,
			current_actress: identity,
		};
		let collisions: CreditCollision[] = [
			{
				...baseCollision,
				id: 1,
				field: 'identity_link',
				reported_value: 'Hazuki Nagisa',
				canonical_value: 'Hazuki Nagisa',
				allowed_resolutions: ['adopt_canonical', 'reassign'],
			},
			{
				...baseCollision,
				id: 2,
				field: 'reported_thumb_url',
				reported_value: longPrefix + 'reported.jpg',
				canonical_value: longPrefix + 'catalog.jpg',
				allowed_resolutions: ['reassign'],
			},
		];
		const job = makeSingleResultJob({
			jobId: 'collision-details',
			resultId: 'identity-result',
			movieId: 'IDENTITY-1',
			filePath: '/synthetic/IDENTITY-1.mp4',
			movie: {
				code: 'identities',
				title: 'Identity review fixture',
				actresses: [identity],
				credits: [],
			},
			job: { started_at: '2026-11-01T00:00:00Z' },
			result: { started_at: '2026-11-01T00:00:00Z' },
		});
		const collisionMovieIDs: string[] = [];
		const mutations: unknown[] = [];
		const { unexpected } = await installReviewMockAPI(context, {
			jobId: 'collision-details',
			resultId: 'identity-result',
			movieId: 'IDENTITY-1',
			displayTitle: 'Identity review fixture',
			locale: 'en',
			getJob: () => job,
			handle: async (route, method, path) => {
				if (method === 'GET' && path === '/api/v1/actresses/collisions') {
					collisionMovieIDs.push(new URL(route.request().url()).searchParams.get('movie_id') ?? '');
					await route.fulfill({ json: { collisions } });
					return true;
				}
				if (method === 'GET' && path === '/api/v1/actresses/search') {
					await route.fulfill({ json: targets });
					return true;
				}
				if (method === 'POST' && path === '/api/v1/actresses/collisions/1/resolve') {
					mutations.push(route.request().postDataJSON());
					collisions = collisions.filter((row) => row.id !== 1);
					await route.fulfill({ json: { resolved: true, remaining_open: 1 } });
					return true;
				}
				return false;
			},
		});
		await page.goto('/review/collision-details?view=detail');
		await expect.poll(() => collisionMovieIDs).toContain('identities');
		const explanation = page.getByText(/Matching names do not confirm/);
		await expect(explanation).toBeVisible();
		await expect(page.getByText('Unverified candidate', { exact: true })).toHaveCount(2);
		const reported = page.getByText(longPrefix + 'reported.jpg', { exact: true });
		await expect(reported).toBeVisible();
		expect(await reported.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
		expect(await reported.evaluate((el) => getComputedStyle(el).textOverflow)).not.toBe('ellipsis');
		await page.screenshot({
			path: test.info().outputPath(`collision-details-${width}-unresolved.png`),
			fullPage: true,
		});
		const identityConflict = page.getByRole('listitem').filter({ has: explanation });
		const currentDMM = identityConflict.getByText('Unknown', { exact: true });
		await centerInViewport(currentDMM);
		for (const d of [
			identityConflict.getByText('Current linked identity #7', { exact: true }),
			identityConflict.getByText('Japanese name', { exact: true }),
			identityConflict.getByText('DMM ID', { exact: true }),
			currentDMM,
		])
			await expectUnobscuredInViewport(d);
		await page.screenshot({
			path: test.info().outputPath(`collision-details-${width}-unresolved-viewport.png`),
		});
		await page.getByRole('button', { name: 'Relink', exact: true }).first().click();
		let dialog = page.getByRole('dialog', { name: 'Choose verified actress to relink' });
		await expect(dialog.getByRole('button', { name: /#8.*葉月なぎさ.*1109243/ })).toBeVisible();
		await expect(dialog.getByRole('button', { name: /#9.*葉月渚.*1034095/ })).toBeVisible();
		for (const target of targets) {
			const option = dialog.getByRole('button', {
				name: new RegExp(`^Hazuki Nagisa #${target.id}(?:\\s|$)`),
			});
			await centerInViewport(option);
			for (const d of [
				option.getByText(`#${target.id}`, { exact: true }),
				option.getByText(target.japanese_name, { exact: true }),
				option.getByText(String(target.dmm_id), { exact: true }),
			])
				await expectUnobscuredInViewport(d);
			await page.screenshot({
				path: test.info().outputPath(`collision-details-${width}-choice-${target.id}-viewport.png`),
			});
		}
		await dialog.getByRole('button', { name: /#8.*葉月なぎさ.*1109243/ }).click();
		await expect(dialog.getByText('Selected target: Hazuki Nagisa #8')).toBeVisible();
		await expect(dialog.getByText('葉月なぎさ', { exact: true })).toHaveCount(2);
		await page.screenshot({
			path: test.info().outputPath(`collision-details-${width}-selected.png`),
			fullPage: true,
		});
		const selectedDMM = dialog.getByText('1109243', { exact: true }).first();
		await centerInViewport(selectedDMM);
		for (const d of [
			dialog.getByText('Selected target: Hazuki Nagisa #8', { exact: true }),
			dialog.getByText('葉月なぎさ', { exact: true }).first(),
			selectedDMM,
		])
			await expectUnobscuredInViewport(d);
		await page.screenshot({
			path: test.info().outputPath(`collision-details-${width}-selected-viewport.png`),
		});
		await dialog.getByRole('button', { name: 'Cancel', exact: true }).click();
		await expect(dialog).toHaveCount(0);
		expect(mutations).toEqual([]);
		await page.getByRole('button', { name: 'Relink', exact: true }).first().click();
		dialog = page.getByRole('dialog', { name: 'Choose verified actress to relink' });
		await expect(dialog.getByRole('button', { name: 'Confirm relink' })).toBeDisabled();
		await dialog.getByRole('button', { name: /#9.*葉月渚.*1034095/ }).click();
		await dialog.getByRole('button', { name: 'Confirm relink' }).click();
		await expect(explanation).toHaveCount(0);
		expect(mutations).toEqual([{ resolution: 'reassign', target_actress_id: 9 }]);
		expect(unexpected).toEqual([]);
		expect(external).toEqual([]);
		await page.screenshot({
			path: test.info().outputPath(`collision-details-${width}.png`),
			fullPage: true,
		});
	});
}
