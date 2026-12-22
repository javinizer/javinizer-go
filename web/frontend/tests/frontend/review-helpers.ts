import type { BrowserContext, Locator, Page, Route } from '@playwright/test';
import type {
	BatchJobResponse,
	FileResult,
	Movie,
	OrganizeRequest,
	ScraperInfo,
	VideoCollisionReport,
} from '$lib/api/types';

export const JOB_ID = 'mock-job-001';

export function makeMovie(id: string, overrides: Partial<Movie> = {}): Movie {
	return { id, title: `${id} Title`, display_title: `${id} Title`, ...overrides };
}

export function makeFileResult(
	movie: Movie,
	filePath?: string,
	overrides: Partial<FileResult> = {},
): FileResult {
	return {
		result_id: `${movie.id}-result`,
		file_path: filePath || `/videos/${movie.id}.mp4`,
		movie_id: movie.id,
		status: 'completed',
		started_at: '2024-01-15T10:00:00Z',
		ended_at: '2024-01-15T10:00:05Z',
		movie,
		is_multi_part: false,
		part_number: 0,
		part_suffix: '',
		...overrides,
	};
}

export function makeSingleResultJob(opts: {
	jobId: string;
	resultId: string;
	movieId: string;
	filePath?: string;
	movie?: Partial<Movie>;
	result?: Partial<FileResult>;
	job?: Partial<BatchJobResponse>;
}): BatchJobResponse {
	const filePath = opts.filePath ?? `/synthetic/${opts.movieId}.mp4`;
	const ts = '2026-01-01T00:00:00Z';
	return {
		id: opts.jobId,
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
		...opts.job,
		results: {
			[filePath]: makeFileResult(
				makeMovie(opts.movieId, { actresses: [], credits: [], ...opts.movie }),
				filePath,
				{ result_id: opts.resultId, revision: 1, started_at: ts, ended_at: ts, ...opts.result },
			),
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

export async function installReviewMockAPI(
	context: BrowserContext,
	opts: {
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
	const unexpected: string[] = [];
	const forbiddenWrites: string[] = [];
	const dest = opts.destination ?? '/synthetic/output';
	const resultPath = `/api/v1/batch/${opts.jobId}/results/${opts.resultId}`;
	const reads: Record<string, unknown> = {
		'/api/v1/auth/status': { initialized: true, authenticated: true, username: 'synthetic' },
		'/api/v1/config': opts.config ?? mockConfig,
		'/api/v1/profiles': { profiles: [], total: 0 },
		'/api/v1/scrapers': { scrapers: opts.scrapers ?? [] },
		'/api/v1/version': { current: 'test', update_available: false, source: 'disabled' },
		'/api/v1/jobs': { jobs: [], total: 0 },
		'/api/v1/genres/favorites': { favorites: [] },
		'/api/v1/actresses/collisions': { collisions: [] },
	};
	if (opts.locale) {
		await context.addInitScript(
			(loc) => localStorage.setItem('javinizer-locale', loc),
			opts.locale,
		);
	}
	await context.routeWebSocket('**/ws/progress', () => {});
	await context.route('**/api/v1/**', async (route) => {
		const method = route.request().method();
		const path = new URL(route.request().url()).pathname;
		if (opts.handle && (await opts.handle(route, method, path))) return;
		if (method === 'GET' && path === `/api/v1/batch/${opts.jobId}`)
			return route.fulfill({ json: opts.getJob() });
		if (method === 'GET' && path === `${resultPath}/existing-nfo`)
			return route.fulfill({ json: { exists: false } });
		if (method === 'POST' && path === `/api/v1/batch/${opts.jobId}/video-collisions`)
			return route.fulfill({
				json: { items: [], new: 0, replaced: 0, skipped: 0, unresolved: 0, same_file: 0 },
			});
		if (method === 'POST' && path === `${resultPath}/preview`)
			return route.fulfill({
				json: {
					folder_name: opts.movieId,
					file_name: `${opts.movieId}.mp4`,
					full_path: `${dest}/${opts.movieId}.mp4`,
				},
			});
		if (method === 'POST' && path === `${resultPath}/display-title-preview`)
			return route.fulfill({
				json: { display_title: opts.displayTitle ?? `${opts.movieId} Title` },
			});
		if (method === 'GET' && Object.hasOwn(reads, path)) return route.fulfill({ json: reads[path] });
		if (method !== 'GET') forbiddenWrites.push(`${method} ${path}`);
		unexpected.push(`${method} ${path}`);
		return route.fulfill({ status: 501, json: { error: 'Unexpected mocked API request' } });
	});
	return { unexpected, forbiddenWrites };
}

const completeMovie = makeMovie('COMPLETE-1', {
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
	screenshot_urls: [
		'https://example.com/ss1.jpg',
		'https://example.com/ss2.jpg',
		'https://example.com/ss3.jpg',
	],
	label: 'Test Label',
	series: 'Test Series',
});
const partialMovie = makeMovie('PARTIAL-1', {
	poster_url: 'https://example.com/poster2.jpg',
	cover_url: 'https://example.com/cover2.jpg',
	actresses: [{ id: 2, first_name: 'Aki', last_name: 'Sora' }],
	genres: [{ name: 'Action' }],
});
const completeMovie2 = makeMovie('COMPLETE-2', {
	poster_url: 'https://example.com/poster3.jpg',
	cover_url: 'https://example.com/cover3.jpg',
	actresses: [{ id: 3, first_name: 'Miku', last_name: 'Abeno' }],
	genres: [{ name: 'Comedy' }, { name: 'Drama' }],
	description: 'Another complete movie',
	maker: 'Another Maker',
	release_date: '2024-03-20',
	runtime: 90,
	screenshot_urls: [
		'https://example.com/ss4.jpg',
		'https://example.com/ss5.jpg',
		'https://example.com/ss6.jpg',
	],
});

function buildBatchJob(excluded: Record<string, boolean> = {}): BatchJobResponse {
	return {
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
		results: {
			'/videos/COMPLETE-1.mp4': makeFileResult(completeMovie),
			'/videos/PARTIAL-1.mp4': makeFileResult(partialMovie),
			'/videos/INCOMPLETE-1.mp4': makeFileResult(makeMovie('INCOMPLETE-1')),
			'/videos/INCOMPLETE-2.mp4': makeFileResult(
				makeMovie('INCOMPLETE-2', { maker: 'Some Maker' }),
			),
			'/videos/COMPLETE-2.mp4': makeFileResult(completeMovie2),
		},
		started_at: '2024-01-15T10:00:00Z',
		completed_at: '2024-01-15T10:00:05Z',
		update: false,
	};
}

export async function setupMockRoutes(page: Page): Promise<void> {
	let excluded: Record<string, boolean> = {};
	await page.route('**/api/v1/batch/**', async (route) => {
		const url = route.request().url();
		const method = route.request().method();
		if (method === 'POST' && new URL(url).pathname === `/api/v1/batch/${JOB_ID}/video-collisions`) {
			const body = route.request().postDataJSON() as OrganizeRequest;
			const job = buildBatchJob(excluded);
			const destination = (
				body?.overrides?.destination ??
				body?.destination ??
				job.destination ??
				'/output'
			).replace(/\/$/, '');
			const items = Object.values(job.results)
				.filter(
					(r) =>
						!excluded[r.file_path] &&
						(!body?.retry_file_paths?.length || body.retry_file_paths.includes(r.file_path)),
				)
				.map((r) => ({
					source: r.file_path,
					destination: `${destination}/${r.movie_id}.mp4`,
					source_size: 1024,
					destination_size: 0,
					kind: 'new' as const,
				}));
			const report: VideoCollisionReport = {
				items,
				new: items.length,
				replaced: 0,
				skipped: 0,
				unresolved: 0,
				same_file: 0,
			};
			await route.fulfill({ json: report });
		} else if (method === 'GET' && url.includes(`/batch/${JOB_ID}`)) {
			await route.fulfill({ json: buildBatchJob(excluded) });
		} else if (method === 'POST' && url.includes('/batch-exclude')) {
			const resultIds: string[] = route.request().postDataJSON()?.result_ids ?? [];
			for (const [fp, r] of Object.entries(buildBatchJob(excluded).results)) {
				if (resultIds.includes((r as FileResult).result_id)) excluded[fp] = true;
			}
			await route.fulfill({
				json: { excluded: resultIds, failed: [], job: buildBatchJob(excluded) },
			});
		} else if (method === 'POST' && url.includes('/exclude')) {
			const parts = url.split('/');
			const resultId = parts[parts.indexOf('results') + 1] ?? '';
			for (const [fp, r] of Object.entries(buildBatchJob(excluded).results)) {
				if ((r as FileResult).result_id === resultId) excluded[fp] = true;
			}
			await route.fulfill({ json: { message: 'excluded' } });
		} else if (method === 'POST' && url.includes('/batch-rescrape')) {
			await route.fulfill({
				json: { results: [], succeeded: 0, failed: 0, job: buildBatchJob(excluded) },
			});
		} else if (
			(method === 'POST' && url.includes('/organize')) ||
			(method === 'PATCH' && url.includes('/movies/'))
		) {
			await route.fulfill({ json: { success: true } });
		} else {
			await route.continue();
		}
	});
	await page.route('**/api/v1/config', (r) => r.fulfill({ json: mockConfig }));
	await page.route('**/api/v1/profiles', (r) => r.fulfill({ json: { profiles: [], total: 0 } }));
	await page.route('**/api/v1/scrapers', (r) =>
		r.fulfill({ json: { scrapers: mockScraperInfos } }),
	);
	await page.route('**/api/v1/auth/status', (r) =>
		r.fulfill({ json: { initialized: true, authenticated: true, username: 'admin' } }),
	);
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

export const getGridCardSelector = () => 'div[role="button"], div[role="checkbox"]';
export const getGridCard = (page: Page, index: number): Locator =>
	page.locator(getGridCardSelector()).nth(index);
export async function getGridCards(page: Page): Promise<Locator[]> {
	const cards = page.locator(getGridCardSelector());
	return Array.from({ length: await cards.count() }, (_, i) => cards.nth(i));
}
export async function switchToGridView(page: Page): Promise<void> {
	await page.getByRole('button', { name: /^poster$/i }).click();
	await page.waitForSelector(getGridCardSelector(), { timeout: 10_000 });
}
export async function enableSelectionMode(page: Page): Promise<void> {
	const selectBtn = page.getByRole('button', { name: /^select$/i }).first();
	await selectBtn.waitFor({ state: 'visible', timeout: 10_000 });
	if ((await selectBtn.getAttribute('aria-pressed')) !== 'true') await selectBtn.click();
}
export const getSelectAllButton = (page: Page) =>
	page.getByRole('button', { name: /select all|deselect all/i });
export const getCompletenessDial = (page: Page, cardIndex: number) =>
	getGridCard(page, cardIndex).locator('div[role="img"][aria-label*="complete"]');
export const getCompletenessFilterButton = (
	page: Page,
	tier: 'Incomplete' | 'Partial' | 'Complete',
) => page.getByRole('button', { name: new RegExp(`^${tier}\\s*\\(\\d+\\)`) }).first();
export const getBulkRemoveButton = (page: Page) => page.getByRole('button', { name: /remove/i });
export const getBulkRescrapeButton = (page: Page) =>
	page.getByRole('button', { name: /rescrape/i });
export const getDetailViewButton = (page: Page) =>
	page.getByRole('button', { name: 'Detail', exact: true });
export const getGridViewButton = (page: Page) => page.getByRole('button', { name: /^poster$/i });
export const getRescrapeModal = (page: Page) =>
	page
		.locator('.fixed.inset-0.bg-black\\/50')
		.filter({ hasText: /rescrape/i })
		.first();
