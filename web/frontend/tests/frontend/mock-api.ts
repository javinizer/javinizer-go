import type { BrowserContext, Page, Route } from '@playwright/test';

export const AUTH_OK = { initialized: true, authenticated: true, username: 'admin' };
export const VERSION_DISABLED = { current: 'test', update_available: false, source: 'disabled' };
export const EMPTY_COLLISIONS = {
	items: [],
	new: 0,
	replaced: 0,
	skipped: 0,
	unresolved: 0,
	same_file: 0,
};
export const EMPTY_PAGE_READS: Record<string, unknown> = {
	'/api/v1/auth/status': AUTH_OK,
	'/api/v1/profiles': { profiles: [], total: 0 },
	'/api/v1/scrapers': { scrapers: [] },
	'/api/v1/version': VERSION_DISABLED,
	'/api/v1/jobs': { jobs: [], total: 0 },
	'/api/v1/genres/favorites': { favorites: [] },
	'/api/v1/actresses/collisions': { collisions: [] },
};
export const BROWSE_CONFIG = {
	output: {
		operation_mode: 'organize',
		folder_format: '',
		file_format: '<ID>',
		subfolder_format: [],
		download_cover: true,
		download_poster: true,
		download_trailer: true,
		download_extrafanart: true,
	},
	api: { security: { allowed_directories: ['/videos', '/output'] } },
	metadata: { completeness: { enabled: false } },
};
export const browseFile = (name: string, is_dir = false) => ({
	name,
	path: `/videos/${name}`,
	is_dir,
	size: is_dir ? 0 : 10,
	mod_time: '2026-01-01T00:00:00Z',
});
export const MOCK_SCRAPER = [{ name: 'mock', display_title: 'Mock', enabled: true }];

export async function installAppMocks(
	target: Page | BrowserContext,
	opts: {
		locale?: string;
		baseURL?: string;
		reads?: Record<string, unknown>;
		handle?: (route: Route, method: string, url: URL) => Promise<boolean> | boolean;
		ws?: 'close' | 'noop';
		fallback?: 'json' | '404' | '501' | 'abort';
		unexpected?: string[];
		forbiddenWrites?: string[];
		pattern?: string;
	} = {},
) {
	const unexpected = opts.unexpected ?? [];
	const forbiddenWrites = opts.forbiddenWrites ?? [];
	if (opts.locale) {
		await target.addInitScript((loc) => {
			if (!localStorage.getItem('javinizer-locale')) {
				localStorage.setItem('javinizer-locale', loc);
				localStorage.setItem('javinizer-locale-choice', loc);
			}
		}, opts.locale);
	}
	if (opts.ws === 'close') await target.routeWebSocket('**/ws/**', (ws) => ws.close());
	else if (opts.ws === 'noop') await target.routeWebSocket('**/ws/progress', () => {});
	const reads = { ...EMPTY_PAGE_READS, ...opts.reads };
	await target.route(opts.pattern ?? '**/*', async (route) => {
		const req = route.request();
		const url = new URL(req.url());
		if (opts.baseURL && url.origin !== new URL(opts.baseURL).origin) {
			unexpected.push(url.href);
			return route.abort();
		}
		if (!url.pathname.startsWith('/api/')) return route.continue();
		const method = req.method();
		if (opts.handle && (await opts.handle(route, method, url))) return;
		if (method === 'GET' && Object.hasOwn(reads, url.pathname))
			return route.fulfill({ json: reads[url.pathname] });
		if (opts.fallback === 'json') return route.fulfill({ json: {} });
		if (method !== 'GET') forbiddenWrites.push(`${method} ${url.pathname}`);
		unexpected.push(`${method} ${url.pathname}`);
		if (opts.fallback === 'abort') return route.abort();
		const status = opts.fallback === '404' ? 404 : 501;
		return route.fulfill({
			status,
			json: { error: status === 404 ? 'Unmocked API request' : 'Unexpected mocked API request' },
		});
	});
	return { unexpected, forbiddenWrites };
}

export async function mockBrowseApp(
	page: Page,
	items = [browseFile('IPX-123.mp4')],
	extraReads: Record<string, unknown> = {},
) {
	await installAppMocks(page, {
		fallback: 'json',
		reads: {
			'/api/v1/config': BROWSE_CONFIG,
			'/api/v1/cwd': { path: '/videos' },
			'/api/v1/scrapers': { scrapers: MOCK_SCRAPER },
			...extraReads,
		},
		handle: async (route, _method, url) => {
			if (url.pathname === '/api/v1/browse') {
				await route.fulfill({ json: { current_path: '/videos', parent_path: '/', items } });
				return true;
			}
			return false;
		},
	});
}

export function trackPageErrors(page: Page) {
	const errors: string[] = [];
	page.on('pageerror', (err) => errors.push(err.message));
	return errors;
}

export async function mockAuthStatus(page: Page) {
	await page.route('**/api/v1/auth/status', (r) => r.fulfill({ status: 200, json: AUTH_OK }));
}
