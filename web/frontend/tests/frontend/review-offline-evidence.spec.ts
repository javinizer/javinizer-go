import { expect, test, type BrowserContext } from '@playwright/test';
import type { OfflineEvidenceReport } from '../../src/lib/api/types';
import {
	getRescrapeModal,
	installReviewMockAPI,
	makeSingleResultJob,
	mockConfig,
} from './review-helpers';

const jobId = 'offline-evidence-browser';
const resultId = 'offline-evidence-result';
const movieId = 'EVIDENCE-001';
const file = `/synthetic/${movieId}.mp4`;
const resultPath = `/api/v1/batch/${jobId}/results/${resultId}`;
const timestamp = '2026-10-26T10:00:00Z';

const report: OfflineEvidenceReport = {
	outcome: 'evidence_available',
	admitted_at: timestamp,
	snapshot_digest: 'generation-A',
	observations: [
		{
			source: 'r18dev',
			source_id: '007',
			outcome: 'evidence_available',
			japanese_name: 'Source-only name',
			aliases: ['Whole source alias'],
			source_url: 'https://evidence.invalid/not-fetched',
			observed_at: timestamp,
		},
		{ source: 'r18dev', source_id: '7', outcome: 'unmatched' },
	],
};

async function mockAPI(context: BrowserContext, initialReport?: OfflineEvidenceReport) {
	const job = makeSingleResultJob({
		jobId,
		resultId,
		movieId,
		filePath: file,
		movie: {
			title: 'Unchanged current movie',
			actresses: [{ id: 1, first_name: 'Canonical', last_name: 'Actor' }],
		},
		result: { offline_evidence: initialReport },
	});
	const state = {
		requests: [] as Record<string, unknown>[],
		unexpected: [] as string[],
		external: [] as string[],
	};
	await context.route('https://evidence.invalid/**', (route) => {
		state.external.push(route.request().url());
		return route.abort();
	});
	const base = await installReviewMockAPI(context, {
		jobId,
		resultId,
		movieId,
		displayTitle: 'Unchanged current movie',
		locale: 'en',
		config: { ...mockConfig, output: { ...mockConfig.output, first_name_order: true } },
		scrapers: [{ name: 'r18dev', display_title: 'R18.dev', enabled: true }],
		getJob: () => job,
		handle: async (route, method, path) => {
			if (method === 'POST' && path === `${resultPath}/rescrape`) {
				const body = route.request().postDataJSON();
				state.requests.push(body);
				job.results[file].offline_evidence = body.show_offline_evidence
					? structuredClone(report)
					: undefined;
				job.results[file].revision!++;
				await route.fulfill({
					json: {
						movie: job.results[file].movie,
						revision: job.results[file].revision,
						offline_evidence: job.results[file].offline_evidence,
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

for (const mobile of [false, true]) {
	test(`stored R18 evidence is read-only and retains exact references (${mobile ? 'mobile' : 'desktop'})`, async ({
		page,
		context,
	}) => {
		if (mobile) await page.setViewportSize({ width: 390, height: 844 });
		const state = await mockAPI(context, report);
		await page.goto(`/review/${jobId}?view=detail`);
		const panel = page.getByRole('region', { name: 'R18 source evidence', exact: true });
		await expect(panel).toBeVisible();
		for (const text of ['r18dev:007', 'r18dev:7', 'Source-only name']) {
			await expect(panel.getByText(text, { exact: true })).toBeVisible();
		}
		await expect(page.getByText('Canonical Actor', { exact: true })).toBeVisible();
		await expect(panel.locator('button,input,img,a')).toHaveCount(0);
		await panel.getByText('Stored snapshot details', { exact: true }).click();
		await expect(panel.getByText('generation-A', { exact: true })).toBeVisible();
		await page.reload();
		await expect(panel).toBeVisible();
		expect(state.requests).toEqual([]);
		expect(state.external).toEqual([]);
		expect(state.unexpected).toEqual([]);
	});
}

test('rescrape requires a fresh opt-in and a later opt-out clears the stored report', async ({
	page,
	context,
}) => {
	const state = await mockAPI(context);
	await page.goto(`/review/${jobId}?view=detail`);
	const panel = page.getByRole('region', { name: 'R18 source evidence', exact: true });
	await expect(page.getByText('Canonical Actor', { exact: true })).toBeVisible();
	await expect(panel).toHaveCount(0);
	await page.getByRole('button', { name: 'Rescrape', exact: true }).click();
	const modal = getRescrapeModal(page);
	const option = modal.getByRole('checkbox', { name: /Show offline R18/ });
	await expect(option).not.toBeChecked();
	await option.check();
	await modal.getByRole('button', { name: 'Rescrape', exact: true }).click();
	await expect(modal).not.toBeVisible();
	await expect(panel).toBeVisible();
	expect(state.requests[0].show_offline_evidence).toBe(true);
	await page.getByRole('button', { name: 'Rescrape', exact: true }).click();
	await expect(option).not.toBeChecked();
	await modal.getByRole('button', { name: 'Rescrape', exact: true }).click();
	await expect(modal).not.toBeVisible();
	await expect(panel).toHaveCount(0);
	expect(state.requests[1]).not.toHaveProperty('show_offline_evidence');
	await expect(page.getByText('Canonical Actor', { exact: true })).toBeVisible();
	expect(state.external).toEqual([]);
	expect(state.unexpected).toEqual([]);
});
