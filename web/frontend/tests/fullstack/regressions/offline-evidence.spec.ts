import {
	expect,
	test,
	type APIRequestContext,
	type Locator,
	type Page,
	type TestInfo,
} from '@playwright/test';
import type {
	Actress,
	BatchJobResponse,
	BatchRescrapeResponse,
	FileResult,
	Movie,
} from '../../../src/lib/api/types';
import { DEFAULT_INPUT_DIR, DEFAULT_OUTPUT_DIR, seedInputFiles } from '../helpers/fixtures';
import { installOfflineEvidenceBrowserGuard } from '../helpers/offline-evidence-browser.cjs';

async function captureEvidenceScreenshots(
	page: Page,
	panel: Locator,
	info: TestInfo,
	mobile: boolean,
) {
	const heading = panel.getByRole('heading', { name: 'R18 source evidence', exact: true });
	await heading.evaluate((el) =>
		window.scrollTo({
			top: window.scrollY + el.getBoundingClientRect().top - 160,
			behavior: 'instant',
		}),
	);
	await expect(heading).toBeInViewport();
	await expect
		.poll(() =>
			heading.evaluate((el) => {
				const r = el.getBoundingClientRect();
				return el.contains(document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2));
			}),
		)
		.toBe(true);
	await info.attach(`${mobile ? 'mobile' : 'desktop'}-evidence-viewport.png`, {
		body: await page.screenshot(),
		contentType: 'image/png',
	});
	await page.evaluate(() => window.scrollTo(0, 0));
	await info.attach(mobile ? 'mobile-evidence.png' : 'read-only-evidence.png', {
		body: await page.screenshot({ fullPage: true }),
		contentType: 'image/png',
	});
}

const canonicalActor = ({
	id,
	dmm_id,
	first_name,
	last_name,
	japanese_name,
	aliases,
	verified,
	origin,
}: Actress) => ({ id, dmm_id, first_name, last_name, japanese_name, aliases, verified, origin });
const canonicalMovie = (movie: Movie | undefined) => ({
	actresses: movie?.actresses?.map(canonicalActor),
	credits: movie?.credits?.map(({ created_at, updated_at, ...credit }) => credit),
});
async function getResult(request: APIRequestContext, jobId: string): Promise<FileResult> {
	const resp = await request.get(`/api/v1/batch/${jobId}?include_data=true`);
	expect(resp.ok()).toBe(true);
	const job: BatchJobResponse = await resp.json();
	expect(Object.keys(job.results)).toHaveLength(1);
	return Object.values(job.results)[0];
}
async function databaseActors(request: APIRequestContext) {
	const resp = await request.get('/api/v1/actresses?limit=100');
	expect(resp.ok()).toBe(true);
	return ((await resp.json()).actresses as Actress[])
		.map(canonicalActor)
		.sort((a, b) => (a.id ?? 0) - (b.id ?? 0));
}

test('real R18 dump evidence is explicitly requested, read-only, preserved on failure and cleared by opt-out', async ({
	page,
	context,
	request,
}, testInfo) => {
	await installOfflineEvidenceBrowserGuard(context);
	await context.addInitScript(() => localStorage.setItem('javinizer-locale', 'en'));
	await seedInputFiles(['EVIDENCE-001.mp4']);
	const initialRequest = {
		files: [`${DEFAULT_INPUT_DIR}/EVIDENCE-001.mp4`],
		selected_scrapers: ['r18dev'],
		destination: DEFAULT_OUTPUT_DIR,
		operation_mode: 'organize',
		update: false,
	};
	expect(initialRequest).not.toHaveProperty('show_offline_evidence');
	const start = await request.post('/api/v1/batch/scrape', { data: initialRequest });
	expect(start.ok(), await start.text()).toBe(true);
	const { job_id: jobId } = await start.json();
	await expect
		.poll(async () => {
			const resp = await request.get(`/api/v1/batch/${jobId}?include_data=true`);
			expect(resp.ok()).toBe(true);
			return (
				Object.values(((await resp.json()) as BatchJobResponse).results ?? {})[0]?.status ??
				'pending'
			);
		})
		.toBe('completed');
	const initial = await getResult(request, jobId);
	expect(initial.offline_evidence).toBeUndefined();
	expect(initial.movie?.id).toBe('EVIDENCE-001');
	const canonical = canonicalMovie(initial.movie),
		actors = await databaseActors(request);
	expect(JSON.stringify(canonical)).not.toContain('Supplemental');
	expect(initial.movie?.actresses?.length).toBeGreaterThan(0);
	const endpoint = `/api/v1/batch/${jobId}/results/${initial.result_id}/rescrape`;
	const requests: Record<string, unknown>[] = [];
	page.on('request', (req) => {
		if (req.method() === 'POST' && new URL(req.url()).pathname === endpoint)
			requests.push(req.postDataJSON());
	});
	const waitEndpoint = () =>
		page.waitForResponse(
			(res) => res.request().method() === 'POST' && new URL(res.url()).pathname === endpoint,
		);
	await page.goto(`/review/${jobId}?view=detail`);
	const panel = page.getByRole('region', { name: 'R18 source evidence', exact: true });
	await expect(page.getByText('Original dump actor', { exact: true }).first()).toBeVisible();
	await expect(panel).toHaveCount(0);
	const modal = page
		.locator('.fixed.inset-0.bg-black\\/50')
		.filter({ has: page.getByRole('checkbox', { name: /Show offline R18/ }) });
	const option = modal.getByRole('checkbox', { name: /Show offline R18/ });

	await page.getByRole('button', { name: 'Rescrape', exact: true }).click();
	await expect(option).not.toBeChecked();
	await option.check();
	const optedP = waitEndpoint();
	await modal.getByRole('button', { name: 'Rescrape', exact: true }).click();
	const response = await optedP;
	expect(response.ok(), await response.text()).toBe(true);
	const withEvidence: BatchRescrapeResponse = await response.json();
	await expect(modal).not.toBeVisible();
	expect(requests).toHaveLength(1);
	expect(requests[0].show_offline_evidence).toBe(true);
	expect(withEvidence.offline_evidence?.outcome).toBe('evidence_available');
	expect(withEvidence.offline_evidence?.snapshot_digest).toMatch(/^[a-f0-9]{64}$/);
	expect(withEvidence.offline_evidence?.observations?.map((i) => i.source_id).sort()).toEqual([
		'007',
		'7',
	]);
	expect(
		withEvidence.offline_evidence?.observations?.every(
			(i) => i.source === 'r18dev' && i.outcome === 'evidence_available',
		),
	).toBe(true);
	expect(canonicalMovie(withEvidence.movie)).toEqual(canonical);
	expect(await databaseActors(request)).toEqual(actors);
	await expect(panel).toBeVisible();
	for (const text of [
		'r18dev:7',
		'r18dev:007',
		'Supplemental evidence name',
		'Supplemental leading-zero name',
		'Supplemental whole alias',
		'Supplemental leading-zero alias',
	])
		await expect(panel.getByText(text, { exact: true })).toBeVisible();
	await expect(panel.locator('input,button,img,a')).toHaveCount(0);
	await panel.getByText('Stored snapshot details', { exact: true }).click();
	await expect(
		panel.getByText(withEvidence.offline_evidence!.snapshot_digest!, { exact: true }),
	).toBeVisible();
	await expect(page.getByRole('alert').filter({ hasText: 'Successfully rescraped' })).toHaveCount(
		0,
	);
	await captureEvidenceScreenshots(page, panel, testInfo, false);

	await page.setViewportSize({ width: 390, height: 844 });
	for (const text of ['r18dev:007', 'r18dev:7'])
		await expect(panel.getByText(text, { exact: true })).toBeVisible();
	await expect(page.getByText('Original dump actor', { exact: true }).first()).toBeVisible();
	await expect(panel.locator('input,button,img,a')).toHaveCount(0);
	const bounds = await panel.boundingBox();
	expect(bounds).not.toBeNull();
	expect(bounds!.x).toBeGreaterThanOrEqual(0);
	expect(bounds!.x + bounds!.width).toBeLessThanOrEqual(391);
	const mobileLayout = await page.evaluate(() => ({
		viewport: window.innerWidth,
		document: document.documentElement.scrollWidth,
		overflow: Array.from(document.querySelectorAll('body *'))
			.map((el) => {
				const r = el.getBoundingClientRect();
				return {
					tag: el.tagName,
					id: el.id,
					classes: el.getAttribute('class'),
					left: r.left,
					right: r.right,
					width: r.width,
				};
			})
			.filter((el) => el.width > 0 && (el.right > window.innerWidth || el.left < 0))
			.slice(0, 30),
	}));
	await testInfo.attach('mobile-layout.json', {
		body: JSON.stringify(mobileLayout),
		contentType: 'application/json',
	});
	expect(mobileLayout.document, JSON.stringify(mobileLayout)).toBeLessThanOrEqual(
		mobileLayout.viewport,
	);
	await captureEvidenceScreenshots(page, panel, testInfo, true);
	await page.setViewportSize({ width: 1280, height: 720 });
	await page.reload();
	await expect(panel.getByText('Supplemental evidence name', { exact: true })).toBeVisible();
	expect((await getResult(request, jobId)).offline_evidence).toEqual(withEvidence.offline_evidence);

	await page.getByRole('button', { name: 'Rescrape', exact: true }).click();
	await expect(option).not.toBeChecked();
	await option.check();
	await modal.getByRole('button', { name: 'Manual Search', exact: true }).click();
	await modal.locator('#manual-search-input').fill('UNKNOWN-999');
	const failedP = waitEndpoint();
	await modal.getByRole('button', { name: 'Search', exact: true }).click();
	expect((await failedP).ok()).toBe(false);
	expect(requests).toHaveLength(2);
	expect(requests[1].show_offline_evidence).toBe(true);
	const retained = await getResult(request, jobId);
	expect(retained.offline_evidence).toEqual(withEvidence.offline_evidence);
	expect(canonicalMovie(retained.movie)).toEqual(canonical);
	expect(await databaseActors(request)).toEqual(actors);
	await modal.getByRole('button', { name: 'Cancel', exact: true }).click();
	await expect(panel.getByText('Supplemental evidence name', { exact: true })).toBeVisible();

	await page.getByRole('button', { name: 'Rescrape', exact: true }).click();
	await expect(option).not.toBeChecked();
	await modal.getByRole('button', { name: 'Rescrape from File', exact: true }).click();
	const optOutP = waitEndpoint();
	await modal.getByRole('button', { name: 'Rescrape', exact: true }).click();
	const optedOut = await optOutP;
	expect(optedOut.ok(), await optedOut.text()).toBe(true);
	expect((await optedOut.json()).offline_evidence).toBeUndefined();
	expect(requests).toHaveLength(3);
	expect(requests[2]).not.toHaveProperty('show_offline_evidence');
	await expect(modal).not.toBeVisible();
	await expect(panel).toHaveCount(0);
	await page.reload();
	await expect(page.getByText('Original dump actor', { exact: true }).first()).toBeVisible();
	await expect(panel).toHaveCount(0);
	const final = await getResult(request, jobId);
	expect(final.offline_evidence).toBeUndefined();
	expect(canonicalMovie(final.movie)).toEqual(canonical);
	expect(await databaseActors(request)).toEqual(actors);
	await testInfo.attach('real-api-evidence-contract.json', {
		body: JSON.stringify({ requests, report: withEvidence.offline_evidence }),
		contentType: 'application/json',
	});
});
