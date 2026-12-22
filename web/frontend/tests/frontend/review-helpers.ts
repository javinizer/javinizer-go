import type { BrowserContext, Locator, Page, Route } from '@playwright/test';
import type {
	BatchJobResponse,
	FileResult,
	Movie,
	OrganizeRequest,
	ScraperInfo,
} from '$lib/api/types';
import { AUTH_OK, EMPTY_COLLISIONS, installAppMocks } from './mock-api';

export const JOB_ID = 'mock-job-001';
const TS = '2024-01-15T10:00:00Z';
const TS_END = '2024-01-15T10:00:05Z';

export const makeMovie = (id: string, o: Partial<Movie> = {}): Movie => ({
	id,
	title: `${id} Title`,
	display_title: `${id} Title`,
	...o,
});
export const makeFileResult = (
	movie: Movie,
	filePath?: string,
	o: Partial<FileResult> = {},
): FileResult => ({
	result_id: `${movie.id}-result`,
	file_path: filePath || `/videos/${movie.id}.mp4`,
	movie_id: movie.id,
	status: 'completed',
	started_at: TS,
	ended_at: TS_END,
	movie,
	is_multi_part: false,
	part_number: 0,
	part_suffix: '',
	...o,
});

export function makeSingleResultJob(o: {
	jobId: string;
	resultId: string;
	movieId: string;
	filePath?: string;
	movie?: Partial<Movie>;
	result?: Partial<FileResult>;
	job?: Partial<BatchJobResponse>;
}): BatchJobResponse {
	const fp = o.filePath ?? `/synthetic/${o.movieId}.mp4`;
	const ts = '2026-01-01T00:00:00Z';
	return {
		id: o.jobId,
		status: 'completed',
		total_files: 1,
		completed: 1,
		failed: 0,
		operation_count: 0,
		reverted_count: 0,
		noop_count: 0,
		excluded: {},
		progress: 100,
		destination: '/synthetic/output',
		started_at: ts,
		completed_at: ts,
		update: false,
		...o.job,
		results: {
			[fp]: makeFileResult(makeMovie(o.movieId, { actresses: [], credits: [], ...o.movie }), fp, {
				result_id: o.resultId,
				revision: 1,
				started_at: ts,
				ended_at: ts,
				...o.result,
			}),
		},
	};
}

export const mockConfig = {
	output: {
		download_cover: true,
		download_poster: true,
		download_trailer: true,
		download_extrafanart: true,
		operation_mode: 'organize',
	},
	metadata: {
		completeness: {
			enabled: true,
			tiers: {
				essential: {
					weight: 3,
					fields: ['title', 'poster_url', 'cover_url', 'actresses', 'genres'],
				},
				important: {
					weight: 2,
					fields: [
						'description',
						'maker',
						'release_date',
						'director',
						'runtime',
						'trailer_url',
						'screenshot_urls',
					],
				},
				nice_to_have: { weight: 1, fields: ['label', 'series', 'rating_score', 'original_title'] },
			},
		},
	},
};

export const mockScraperInfos: ScraperInfo[] = [
	{ name: 'javbus', display_title: 'JavBus', enabled: true },
	{ name: 'javdb', display_title: 'JavDB', enabled: true },
	{ name: 'r18', display_title: 'R18', enabled: false },
];

export function installReviewMockAPI(
	context: BrowserContext,
	o: {
		jobId: string;
		resultId: string;
		movieId: string;
		getJob: () => BatchJobResponse;
		destination?: string;
		displayTitle?: string;
		config?: Record<string, unknown>;
		scrapers?: ScraperInfo[];
		locale?: string;
		handle?: (route: Route, method: string, path: string) => Promise<boolean>;
	},
) {
	const dest = o.destination ?? '/synthetic/output';
	const rPath = `/api/v1/batch/${o.jobId}/results/${o.resultId}`;
	return installAppMocks(context, {
		locale: o.locale,
		ws: 'noop',
		pattern: '**/api/v1/**',
		reads: {
			'/api/v1/auth/status': { ...AUTH_OK, username: 'synthetic' },
			'/api/v1/config': o.config ?? mockConfig,
			'/api/v1/scrapers': { scrapers: o.scrapers ?? [] },
		},
		handle: async (route, method, url) => {
			const p = url.pathname;
			if (o.handle && (await o.handle(route, method, p))) return true;
			const reply = (json: unknown) => route.fulfill({ json }).then(() => true);
			if (method === 'GET' && p === `/api/v1/batch/${o.jobId}`) return reply(o.getJob());
			if (method === 'GET' && p === `${rPath}/existing-nfo`) return reply({ exists: false });
			if (method === 'POST' && p === `/api/v1/batch/${o.jobId}/video-collisions`)
				return reply(EMPTY_COLLISIONS);
			if (method === 'POST' && p === `${rPath}/preview`)
				return reply({
					folder_name: o.movieId,
					file_name: `${o.movieId}.mp4`,
					full_path: `${dest}/${o.movieId}.mp4`,
				});
			if (method === 'POST' && p === `${rPath}/display-title-preview`)
				return reply({ display_title: o.displayTitle ?? `${o.movieId} Title` });
			return false;
		},
	});
}

const ss = (...n: number[]) => n.map((i) => `https://example.com/ss${i}.jpg`);
const sampleMovies = [
	makeMovie('COMPLETE-1', {
		poster_url: 'https://example.com/poster.jpg',
		cover_url: 'https://example.com/cover.jpg',
		actresses: [{ id: 1, first_name: 'Yui', last_name: 'Hatano' }],
		genres: [{ name: 'Drama' }, { name: 'Romance' }],
		description: 'A complete movie with all metadata',
		maker: 'Test Maker',
		release_date: '2024-01-15',
		director: 'Test Director',
		runtime: 120,
		trailer_url: 'https://example.com/trailer.mp4',
		screenshot_urls: ss(1, 2, 3),
		label: 'Test Label',
		series: 'Test Series',
	}),
	makeMovie('PARTIAL-1', {
		poster_url: 'https://example.com/poster2.jpg',
		cover_url: 'https://example.com/cover2.jpg',
		actresses: [{ id: 2, first_name: 'Aki', last_name: 'Sora' }],
		genres: [{ name: 'Action' }],
	}),
	makeMovie('INCOMPLETE-1'),
	makeMovie('INCOMPLETE-2', { maker: 'Some Maker' }),
	makeMovie('COMPLETE-2', {
		poster_url: 'https://example.com/poster3.jpg',
		cover_url: 'https://example.com/cover3.jpg',
		actresses: [{ id: 3, first_name: 'Miku', last_name: 'Abeno' }],
		genres: [{ name: 'Comedy' }, { name: 'Drama' }],
		description: 'Another complete movie',
		maker: 'Another Maker',
		release_date: '2024-03-20',
		runtime: 90,
		screenshot_urls: ss(4, 5, 6),
	}),
];

export const buildBatchJob = (excluded: Record<string, boolean> = {}): BatchJobResponse => ({
	id: JOB_ID,
	status: 'completed',
	total_files: 5,
	completed: 5,
	failed: 0,
	operation_count: 0,
	reverted_count: 0,
	noop_count: 0,
	excluded,
	progress: 100,
	destination: '/output',
	results: Object.fromEntries(sampleMovies.map((m) => [`/videos/${m.id}.mp4`, makeFileResult(m)])),
	started_at: TS,
	completed_at: TS_END,
	update: false,
});

export async function setupMockRoutes(page: Page): Promise<void> {
	const excluded: Record<string, boolean> = {};
	const excludeIds = (ids: string[]) => {
		for (const [fp, r] of Object.entries(buildBatchJob(excluded).results))
			if (ids.includes(r.result_id)) excluded[fp] = true;
	};
	await page.route('**/api/v1/batch/**', async (route) => {
		const url = route.request().url();
		const m = route.request().method();
		if (m === 'POST' && new URL(url).pathname === `/api/v1/batch/${JOB_ID}/video-collisions`) {
			const b = route.request().postDataJSON() as OrganizeRequest;
			const job = buildBatchJob(excluded);
			const dest = (
				b?.overrides?.destination ??
				b?.destination ??
				job.destination ??
				'/output'
			).replace(/\/$/, '');
			const items = Object.values(job.results)
				.filter(
					(r) =>
						!excluded[r.file_path] &&
						(!b?.retry_file_paths?.length || b.retry_file_paths.includes(r.file_path)),
				)
				.map((r) => ({
					source: r.file_path,
					destination: `${dest}/${r.movie_id}.mp4`,
					source_size: 1024,
					destination_size: 0,
					kind: 'new' as const,
				}));
			return route.fulfill({ json: { ...EMPTY_COLLISIONS, items, new: items.length } });
		}
		if (m === 'GET' && url.includes(`/batch/${JOB_ID}`))
			return route.fulfill({ json: buildBatchJob(excluded) });
		if (m === 'POST' && url.includes('/batch-exclude')) {
			const ids: string[] = route.request().postDataJSON()?.result_ids ?? [];
			excludeIds(ids);
			return route.fulfill({ json: { excluded: ids, failed: [], job: buildBatchJob(excluded) } });
		}
		if (m === 'POST' && url.includes('/exclude')) {
			const parts = url.split('/');
			excludeIds([parts[parts.indexOf('results') + 1] ?? '']);
			return route.fulfill({ json: { message: 'excluded' } });
		}
		if (m === 'POST' && url.includes('/batch-rescrape'))
			return route.fulfill({
				json: { results: [], succeeded: 0, failed: 0, job: buildBatchJob(excluded) },
			});
		if ((m === 'POST' && url.includes('/organize')) || (m === 'PATCH' && url.includes('/movies/')))
			return route.fulfill({ json: { success: true } });
		return route.continue();
	});
	const jsonRoutes: [string, unknown][] = [
		['**/api/v1/config', mockConfig],
		['**/api/v1/profiles', { profiles: [], total: 0 }],
		['**/api/v1/scrapers', { scrapers: mockScraperInfos }],
		['**/api/v1/auth/status', AUTH_OK],
	];
	for (const [pat, json] of jsonRoutes) await page.route(pat, (r) => r.fulfill({ json }));
	await page.route('**/api/v1/temp/image**', (r) =>
		r.fulfill({
			status: 200,
			contentType: 'image/svg+xml',
			body: '<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"/>',
		}),
	);
}

export async function navigateToReviewPage(page: Page): Promise<void> {
	await setupMockRoutes(page);
	await page.goto(`/review/${JOB_ID}`);
	await page.waitForLoadState('domcontentloaded');
}

export const GRID_CARD_SEL = 'div[role="button"], div[role="checkbox"]';
export const gridCard = (page: Page, i: number): Locator => page.locator(GRID_CARD_SEL).nth(i);
export async function gridCards(page: Page): Promise<Locator[]> {
	const c = page.locator(GRID_CARD_SEL);
	return Array.from({ length: await c.count() }, (_, i) => c.nth(i));
}
export async function switchToGridView(page: Page): Promise<void> {
	await page.getByRole('button', { name: /^poster$/i }).click();
	await page.waitForSelector(GRID_CARD_SEL, { timeout: 10_000 });
}
export async function enableSelectionMode(page: Page): Promise<void> {
	const btn = page.getByRole('button', { name: /^select$/i }).first();
	await btn.waitFor({ state: 'visible', timeout: 10_000 });
	if ((await btn.getAttribute('aria-pressed')) !== 'true') await btn.click();
}
export const filterBtn = (page: Page, tier: 'Incomplete' | 'Partial' | 'Complete') =>
	page.getByRole('button', { name: new RegExp(`^${tier}\\s*\\(\\d+\\)`) }).first();
export const rescrapeModal = (page: Page) =>
	page
		.locator('.fixed.inset-0.bg-black\\/50')
		.filter({ hasText: /rescrape/i })
		.first();
export const getRescrapeModal = rescrapeModal;
