import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { render, fireEvent, waitFor } from '@testing-library/svelte';
import { tick } from 'svelte';
import Layout from './+layout.svelte';
import { toastStore } from '$lib/stores/toast';
import { deferred } from '$lib/test-fixtures';
import type { AuthStatusResponse } from '$lib/api/types';
import {
	BrowseBootstrapCookie,
	encodeBrowseBootstrap,
	type BrowseBootstrap,
} from '$lib/browse-bootstrap';

const titlePage = vi.hoisted(() => ({
	url: { pathname: '/' },
	route: { id: '/' },
	error: null as null | { message: string },
}));
const bgJobMock = vi.hoisted(() => ({ jobId: null as string | null }));

vi.mock('$app/state', () => ({ page: titlePage }));
vi.mock('$lib/api/client', () => ({
	apiClient: {
		getAuthStatus: vi.fn(),
		setupAuth: vi.fn(),
		loginAuth: vi.fn(),
		logoutAuth: vi.fn(),
		getConfig: vi.fn(),
		updateConfig: vi.fn(),
		updateSecurityConfig: vi.fn(),
		getScrapers: vi.fn(),
		getCurrentWorkingDirectory: vi.fn(),
		listOrganizedJobs: vi.fn(),
	},
}));
vi.mock('$lib/stores/websocket', () => ({
	websocketStore: { connect: vi.fn(), disconnect: vi.fn() },
}));
vi.mock('$lib/stores/background-job.svelte', () => ({
	getBackgroundJobState: () => ({ jobId: bgJobMock.jobId, showModal: false }),
	reopenModal: vi.fn(),
	dismiss: vi.fn(),
	closeModal: vi.fn(),
	restoreJob: vi.fn(),
}));
vi.mock('$lib/stores/theme.svelte', () => ({
	getThemeStore: () => ({ initTheme: vi.fn(), destroyTheme: vi.fn() }),
}));
vi.mock('$lib/query/queries', () => ({
	createConfigQuery: () => ({ data: null }),
	createVersionStatusQuery: () => ({ data: null }),
}));
vi.mock('$lib/components/UpdateIndicator.svelte', () => ({ default: () => {} }));
vi.mock('$lib/components/BackgroundJobIndicator.svelte', () => ({ default: () => {} }));
vi.mock('$lib/components/ProgressModal.svelte', () => ({ default: () => {} }));

const apiClient = vi.mocked((await import('$lib/api/client')).apiClient);
const websocket = await import('$lib/stores/websocket');
const bgJob = await import('$lib/stores/background-job.svelte');

if (typeof globalThis.ResizeObserver === 'undefined') {
	globalThis.ResizeObserver = class {
		observe() {}
		unobserve() {}
		disconnect() {}
	} as unknown as typeof ResizeObserver;
}

const uninitializedStatus = () =>
	({ initialized: false, authenticated: false, username: null }) as never;
const authenticatedStatus = () =>
	({ initialized: true, authenticated: true, username: 'admin' }) as never;
const AUTH_STATUS: AuthStatusResponse = {
	initialized: true,
	authenticated: true,
	username: 'admin',
};

const freshConfig = (allowed: string[] = [], overrides: Record<string, unknown> = {}) =>
	({
		scrapers: { priority: [] },
		api: {
			security: {
				allowed_directories: allowed,
				denied_directories: [],
				allow_unc: false,
				allowed_unc_servers: [],
				...overrides,
			},
		},
	}) as never;

const findButton = (container: HTMLElement, text: string) =>
	Array.from(container.querySelectorAll('button')).find((b) => b.textContent?.includes(text)) as
		| HTMLButtonElement
		| undefined;

async function fillCredentials(container: HTMLElement) {
	await fireEvent.input(container.querySelector('input[placeholder="admin"]')!, {
		target: { value: 'admin' },
	});
	await fireEvent.input(container.querySelector('input[placeholder="At least 8 characters"]')!, {
		target: { value: 'password123' },
	});
	await fireEvent.input(container.querySelector('input[placeholder="Re-enter password"]')!, {
		target: { value: 'password123' },
	});
}

async function proceedToDirectories(container: HTMLElement) {
	await waitFor(() => expect(container.textContent).toContain('Create your admin account'));
	await fillCredentials(container);
	await fireEvent.click(findButton(container, 'Create admin account')!);
	await waitFor(() => expect(apiClient.setupAuth).toHaveBeenCalledTimes(1));
	await waitFor(() => expect(container.textContent).toContain('Your admin account is secured'));
	await fireEvent.click(findButton(container, 'Continue to library setup')!);
	await waitFor(() => expect(container.textContent).toContain('Point Javinizer at your library'));
}

beforeEach(() => {
	titlePage.url.pathname = '/';
	titlePage.route.id = '/';
	titlePage.error = null;
	document.title = '';
	vi.clearAllMocks();
	localStorage.clear();
	apiClient.getAuthStatus.mockReset().mockResolvedValue(uninitializedStatus());
	apiClient.setupAuth.mockResolvedValue(authenticatedStatus());
	apiClient.listOrganizedJobs.mockReset().mockResolvedValue({ jobs: [] } as never);
	bgJobMock.jobId = null;
	apiClient.getScrapers.mockResolvedValue([
		{ name: 'r18', display_title: 'R18', enabled: true, options: {} },
		{ name: 'javlibrary', display_title: 'JavLibrary', enabled: true, options: {} },
	] as never);
	apiClient.getConfig.mockResolvedValue(freshConfig());
	apiClient.getCurrentWorkingDirectory.mockResolvedValue({ path: '' });
	apiClient.updateSecurityConfig.mockResolvedValue({
		security: { allowed_directories: [] },
	} as never);
	apiClient.updateConfig.mockResolvedValue({ message: 'ok' });
	toastStore.clear();
	vi.spyOn(toastStore, 'success');
	vi.spyOn(toastStore, 'info');
});

afterEach(() => {
	vi.restoreAllMocks();
	vi.unstubAllGlobals();
	vi.doUnmock('$app/environment');
	localStorage.clear();
	delete (window as unknown as { __JAVINIZER_SSR__?: unknown }).__JAVINIZER_SSR__;
});

describe('document title', () => {
	it.each([
		['/', '/', null, authenticatedStatus(), 'Javinizer'],
		['/browse', '/browse', null, authenticatedStatus(), 'Javinizer'],
		['/manual', '/manual', null, authenticatedStatus(), 'Manual Scrape'],
		['/manual', '/manual', { message: 'Not found' }, authenticatedStatus(), 'Javinizer'],
		['/manual', '/manual', null, { initialized: false, authenticated: false }, 'Javinizer'],
		['/manual', '/manual', null, { initialized: true, authenticated: false }, 'Javinizer'],
	])('title for %s (error=%o) -> %s', async (pathname, id, error, authStatus, want) => {
		titlePage.url.pathname = pathname;
		titlePage.route.id = id;
		titlePage.error = error;
		render(Layout, { data: { authStatus } as never });
		await waitFor(() => expect(document.title).toBe(want));
	});

	it('uses fallback during auth loading/error and after logout from /manual', async () => {
		titlePage.url.pathname = '/manual';
		titlePage.route.id = '/manual';
		const req = deferred<never>();
		apiClient.getAuthStatus.mockReturnValue(req.promise);
		const v1 = render(Layout);
		await waitFor(() => expect(document.title).toBe('Javinizer'));
		req.reject(new Error('offline'));
		await waitFor(() => expect(document.body.textContent).toContain('offline'));
		expect(document.title).toBe('Javinizer');
		v1.unmount();

		apiClient.getAuthStatus.mockResolvedValue({ initialized: true, authenticated: false } as never);
		const v2 = render(Layout, { data: { authStatus: authenticatedStatus() } });
		await waitFor(() => expect(document.title).toBe('Manual Scrape'));
		await fireEvent.click(v2.getByText('admin · Logout'));
		await waitFor(() => expect(document.title).toBe('Javinizer'));
	});
});

describe('authentication bootstrap and background job restore', () => {
	it('renders server-authenticated nav immediately without blank state', () => {
		apiClient.getAuthStatus.mockReturnValue(new Promise(() => {}));
		const { getByText, queryByText } = render(Layout, {
			data: { authStatus: authenticatedStatus() },
		});
		expect(getByText('Scrape')).toBeTruthy();
		expect(getByText('admin · Logout')).toBeTruthy();
		expect(queryByText('Checking authentication...')).toBeNull();
		expect(websocket.websocketStore.connect).toHaveBeenCalledTimes(1);
	});

	it.each([
		[
			'SSR-bootstrapped scrape job',
			true,
			[{ id: 'job-run-1', status: 'running', current_phase: 'scrape' }],
			'job-run-1',
		],
		[
			'auth-fetched legacy job without phase',
			false,
			[{ id: 'job-run-2', status: 'running' }],
			'job-run-2',
		],
		[
			'scrape job behind newer apply job',
			false,
			[
				{ id: 'job-apply-new', status: 'running', current_phase: 'apply' },
				{ id: 'job-scrape-old', status: 'running', current_phase: 'scrape' },
			],
			'job-scrape-old',
		],
		['empty jobs list', false, [], null],
		[
			'apply-phase only job',
			false,
			[{ id: 'job-apply-1', status: 'running', current_phase: 'apply' }],
			null,
		],
		['completed job', false, [{ id: 'job-done-1', status: 'completed' }], null],
	])('restore decision for %s', async (_name, ssr, jobs, wantId) => {
		apiClient.getAuthStatus.mockResolvedValue(authenticatedStatus());
		apiClient.listOrganizedJobs.mockResolvedValue({ jobs } as never);
		render(Layout, ssr ? { data: { authStatus: authenticatedStatus() } } : undefined);
		await waitFor(() =>
			expect(apiClient.listOrganizedJobs).toHaveBeenCalledWith({
				status: 'running',
				phase: 'scrape',
				limit: 1,
			}),
		);
		if (wantId) await waitFor(() => expect(bgJob.restoreJob).toHaveBeenCalledWith(wantId));
		else expect(bgJob.restoreJob).not.toHaveBeenCalled();
	});

	it.each([
		[
			'empty then running',
			() =>
				apiClient.listOrganizedJobs
					.mockResolvedValueOnce({ jobs: [] } as never)
					.mockResolvedValueOnce({
						jobs: [{ id: 'job-flip-1', status: 'running', current_phase: 'scrape' }],
					} as never),
			'job-flip-1',
		],
		[
			'transient failure then running',
			() =>
				apiClient.listOrganizedJobs
					.mockRejectedValueOnce(new Error('temporary 500'))
					.mockResolvedValueOnce({
						jobs: [{ id: 'job-flip-2', status: 'running', current_phase: 'scrape' }],
					} as never),
			'job-flip-2',
		],
	])('reconciles once when restore races (%s)', async (_name, arrange, wantId) => {
		apiClient.getAuthStatus.mockResolvedValue(authenticatedStatus());
		arrange();
		render(Layout);
		await waitFor(() => expect(apiClient.listOrganizedJobs).toHaveBeenCalledTimes(1));
		expect(bgJob.restoreJob).not.toHaveBeenCalled();
		await waitFor(() => expect(bgJob.restoreJob).toHaveBeenCalledWith(wantId), { timeout: 3000 });
		if (wantId === 'job-flip-1') {
			await new Promise((r) => setTimeout(r, 1600));
			expect(apiClient.listOrganizedJobs).toHaveBeenCalledTimes(2);
		}
	});

	it('respects in-flight manual job, API errors, unauthenticated state, and 500ms loading delay', async () => {
		apiClient.getAuthStatus.mockResolvedValue(authenticatedStatus());
		apiClient.listOrganizedJobs.mockImplementation(async () => {
			bgJobMock.jobId = 'job-manual';
			return { jobs: [{ id: 'job-run-3', status: 'running' }] } as never;
		});
		const v1 = render(Layout);
		await waitFor(() => expect(bgJobMock.jobId).toBe('job-manual'));
		expect(bgJob.restoreJob).not.toHaveBeenCalled();
		v1.unmount();

		apiClient.listOrganizedJobs.mockReset().mockRejectedValue(new Error('jobs api down'));
		const v2 = render(Layout);
		await waitFor(() => expect(v2.getByText('Scrape')).toBeTruthy());
		expect(bgJob.restoreJob).not.toHaveBeenCalled();
		v2.unmount();

		apiClient.listOrganizedJobs.mockClear();
		apiClient.getAuthStatus.mockResolvedValue({
			initialized: true,
			authenticated: false,
			username: null,
		} as never);
		const v3 = render(Layout);
		await waitFor(() => expect(apiClient.getAuthStatus).toHaveBeenCalled());
		expect(apiClient.listOrganizedJobs).not.toHaveBeenCalled();
		v3.unmount();

		vi.useFakeTimers();
		try {
			apiClient.getAuthStatus.mockReturnValue(new Promise(() => {}));
			const { queryByText, getByText } = render(Layout);
			expect(queryByText('Checking authentication...')).toBeNull();
			await vi.advanceTimersByTimeAsync(499);
			expect(queryByText('Checking authentication...')).toBeNull();
			await vi.advanceTimersByTimeAsync(1);
			await tick();
			expect(getByText('Checking authentication...')).toBeTruthy();
		} finally {
			vi.useRealTimers();
		}
	});
});

describe('first-run setup wizard and locale fallback', () => {
	it('runs credentials -> directories -> scrapers flow, back/skip nav, and commits staged config', async () => {
		apiClient.getConfig.mockResolvedValue(
			freshConfig([], {
				denied_directories: ['/sensitive'],
				allow_unc: true,
				allowed_unc_servers: ['\\\\srv\\share'],
			}),
		);
		const { container } = render(Layout);
		await proceedToDirectories(container);
		expect(findButton(container, 'Back')).toBeUndefined();
		expect(apiClient.getConfig).not.toHaveBeenCalled();
		expect(apiClient.updateSecurityConfig).not.toHaveBeenCalled();

		const dirInput = container.querySelector(
			'input[placeholder*="Add a directory"]',
		) as HTMLInputElement;
		await fireEvent.input(dirInput, { target: { value: '/mnt/videos' } });
		await fireEvent.click(container.querySelector('button[title="Add allowed directory"]')!);
		await tick();
		await fireEvent.click(findButton(container, 'Continue')!);
		await waitFor(() => expect(container.textContent).toContain('Choose your metadata sources'));
		expect(apiClient.updateSecurityConfig).not.toHaveBeenCalled();

		const back = findButton(container, 'Back');
		expect(back).toBeTruthy();
		await fireEvent.click(back!);
		await waitFor(() => expect(container.textContent).toContain('Point Javinizer at your library'));
		await fireEvent.click(findButton(container, 'Continue')!);
		await waitFor(() => expect(apiClient.getScrapers).toHaveBeenCalled());

		await fireEvent.click(findButton(container, 'Finish Setup')!);
		await waitFor(() => expect(apiClient.updateSecurityConfig).toHaveBeenCalledTimes(1));
		expect(apiClient.updateSecurityConfig).toHaveBeenCalledWith(
			expect.objectContaining({
				allowed_directories: ['/mnt/videos'],
				denied_directories: ['/sensitive'],
				allow_unc: true,
				allowed_unc_servers: ['\\\\srv\\share'],
			}),
		);
		await waitFor(() => expect(apiClient.updateConfig).toHaveBeenCalledTimes(1));
		const payload = apiClient.updateConfig.mock.calls[0][0] as {
			scrapers: { priority: string[]; r18: { enabled: boolean }; javlibrary: { enabled: boolean } };
		};
		expect(payload.scrapers.priority).toEqual(['r18', 'javlibrary']);
		expect(payload.scrapers.r18.enabled).toBe(true);
		expect(payload.scrapers.javlibrary.enabled).toBe(true);
		await waitFor(() => expect(vi.mocked(toastStore.success)).toHaveBeenCalled());
	});

	it('commits typed directory on Enter, handles skip, pre-fills /cwd default, and submits form', async () => {
		const v1 = render(Layout);
		await proceedToDirectories(v1.container);
		const dirInput = v1.container.querySelector(
			'input[placeholder*="Add a directory"]',
		) as HTMLInputElement;
		await fireEvent.input(dirInput, { target: { value: '/mnt/videos' } });
		await fireEvent.keyDown(dirInput, { key: 'Enter' });
		await tick();
		await fireEvent.click(findButton(v1.container, 'Continue')!);
		await waitFor(() => expect(v1.container.textContent).toContain('Choose your metadata sources'));
		await fireEvent.click(findButton(v1.container, 'Finish Setup')!);
		await waitFor(() =>
			expect(apiClient.updateSecurityConfig).toHaveBeenCalledWith(
				expect.objectContaining({ allowed_directories: ['/mnt/videos'] }),
			),
		);
		v1.unmount();

		apiClient.updateSecurityConfig.mockClear();
		apiClient.setupAuth.mockClear();
		const v2 = render(Layout);
		await proceedToDirectories(v2.container);
		expect(v2.container.textContent).toContain('No directories added yet');
		await fireEvent.click(findButton(v2.container, 'Skip for now')!);
		await waitFor(() => expect(v2.container.textContent).toContain('Choose your metadata sources'));
		expect(apiClient.updateSecurityConfig).not.toHaveBeenCalled();
		v2.unmount();

		apiClient.setupAuth.mockClear();
		apiClient.getCurrentWorkingDirectory.mockResolvedValue({ path: '/home/test/Videos' });
		const v3 = render(Layout);
		await proceedToDirectories(v3.container);
		await waitFor(() => expect(v3.container.textContent).toContain('/home/test/Videos'));
		await fireEvent.click(findButton(v3.container, 'Continue')!);
		await waitFor(() => expect(v3.container.textContent).toContain('Choose your metadata sources'));
		await fireEvent.click(findButton(v3.container, 'Finish Setup')!);
		await waitFor(() =>
			expect(apiClient.updateSecurityConfig).toHaveBeenCalledWith(
				expect.objectContaining({ allowed_directories: ['/home/test/Videos'] }),
			),
		);
		v3.unmount();

		apiClient.setupAuth.mockClear();
		const v4 = render(Layout);
		await waitFor(() => expect(v4.container.textContent).toContain('Create your admin account'));
		await fillCredentials(v4.container);
		await fireEvent.submit(v4.container.querySelector('#credentials-form')!);
		await waitFor(() => expect(apiClient.setupAuth).toHaveBeenCalledTimes(1));
		await waitFor(() =>
			expect(v4.container.textContent).toContain('Your admin account is secured'),
		);
	});

	it('clears storage/cookies on first-run, keeps them when initialized, and re-renders locale when storage denied', async () => {
		localStorage.setItem('javinizer_test_stale', 'stale');
		localStorage.setItem('javinizer_input_path', '/old/path');
		document.cookie = 'javinizer_test=stale; path=/';
		const v1 = render(Layout);
		await waitFor(() => expect(v1.container.textContent).toContain('Create your admin account'));
		expect(localStorage.length).toBe(0);
		expect(document.cookie).not.toContain('javinizer_test');
		v1.unmount();

		apiClient.getAuthStatus.mockResolvedValue({
			initialized: true,
			authenticated: false,
			username: null,
		} as never);
		localStorage.setItem('javinizer_test_keep', 'keep');
		const v2 = render(Layout);
		await waitFor(() => expect(v2.container.textContent).toContain('Login Required'));
		expect(localStorage.getItem('javinizer_test_keep')).toBe('keep');
		v2.unmount();

		const { clearMemoryLocaleStorage, selectLocale } = await import('$lib/i18n/locale');
		const { setLocale } = await import('$lib/paraglide/runtime');
		const m = await import('$lib/paraglide/messages');
		await setLocale('en', { reload: false });
		clearMemoryLocaleStorage();
		for (const fn of ['getItem', 'setItem', 'removeItem'] as const) {
			vi.spyOn(Storage.prototype, fn).mockImplementation(() => {
				throw new Error('storage denied');
			});
		}
		try {
			const { container } = render(Layout);
			await waitFor(() => expect(container.textContent).toContain('Login Required'));
			await selectLocale('ja');
			await tick();
			await waitFor(() =>
				expect(container.textContent).toContain(m.auth_login_required({ locale: 'ja' })),
			);
		} finally {
			vi.restoreAllMocks();
			clearMemoryLocaleStorage();
			await setLocale('en', { reload: false });
		}
	});
});

describe('layout universal load', () => {
	const bootstrap = (overrides: Partial<BrowseBootstrap> = {}): BrowseBootstrap => ({
		version: 1,
		applyPlan: null,
		initialPath: '/videos',
		destinationPath: '',
		forceRefresh: false,
		showScraperSelector: false,
		selectedScrapers: [],
		manualScrapeMode: false,
		planExpanded: false,
		...overrides,
	});
	const importLoad = async (browserValue: boolean) => {
		vi.resetModules();
		vi.doMock('$app/environment', () => ({ browser: browserValue }));
		return import('./+layout');
	};
	const stubCookie = (value: string) => vi.spyOn(document, 'cookie', 'get').mockReturnValue(value);
	const setSSR = (val: unknown) => {
		(window as unknown as { __JAVINIZER_SSR__?: unknown }).__JAVINIZER_SSR__ = val;
	};

	it('browser: uses injected auth/bootstrap, prioritizes cookie over injection, and revalidates unauthenticated injection', async () => {
		const { load } = await importLoad(true);
		setSSR({ authStatus: AUTH_STATUS });
		const globalFetch = vi.fn();
		vi.stubGlobal('fetch', globalFetch);
		stubCookie('');
		const eventFetch = vi.fn();
		expect(await load({ fetch: eventFetch } as never)).toEqual({
			authStatus: AUTH_STATUS,
			browseBootstrap: null,
		});
		expect(globalFetch).not.toHaveBeenCalled();
		expect(eventFetch).not.toHaveBeenCalled();

		setSSR({
			authStatus: AUTH_STATUS,
			browseBootstrap: bootstrap({ planExpanded: true, initialPath: '/injected' }),
		});
		stubCookie(
			`javinizer_session=s1; ${BrowseBootstrapCookie}=${encodeBrowseBootstrap(bootstrap({ planExpanded: false, initialPath: '/cookie' }))}`,
		);
		expect(await load({ fetch: vi.fn() } as never)).toMatchObject({
			browseBootstrap: { planExpanded: false, initialPath: '/cookie' },
		});

		stubCookie('javinizer_session=s1');
		expect(await load({ fetch: vi.fn() } as never)).toMatchObject({
			browseBootstrap: { initialPath: '/injected', planExpanded: true },
		});

		setSSR({ authStatus: AUTH_STATUS });
		stubCookie(`${BrowseBootstrapCookie}=%invalid%`);
		expect(await load({ fetch: vi.fn() } as never)).toEqual({
			authStatus: AUTH_STATUS,
			browseBootstrap: null,
		});

		setSSR({ browseBootstrap: bootstrap({ initialPath: '/injected' }) });
		globalFetch.mockResolvedValue(new Response(JSON.stringify(AUTH_STATUS), { status: 200 }));
		stubCookie('');
		expect(await load({ fetch: vi.fn() } as never)).toMatchObject({
			authStatus: AUTH_STATUS,
			browseBootstrap: { initialPath: '/injected' },
		});
		expect(globalFetch).toHaveBeenCalledWith(
			'/api/v1/auth/status',
			expect.objectContaining({ signal: expect.any(AbortSignal) }),
		);

		const injected = { initialized: true, authenticated: false };
		setSSR({ authStatus: injected });
		localStorage.setItem('javinizer_session', 'sess-desktop');
		globalFetch.mockResolvedValue(new Response(JSON.stringify(AUTH_STATUS), { status: 200 }));
		expect(await load({ fetch: vi.fn() } as never)).toMatchObject({ authStatus: AUTH_STATUS });
		expect(globalFetch).toHaveBeenCalledWith(
			'/api/v1/auth/status',
			expect.objectContaining({ headers: { 'X-Session-ID': 'sess-desktop' } }),
		);

		localStorage.removeItem('javinizer_session');
		vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new Error('offline')));
		expect(await load({ fetch: vi.fn() } as never)).toMatchObject({ authStatus: injected });
	});

	it.each([
		[
			'503 response',
			() => new Response(JSON.stringify({ error: 'Auth not available' }), { status: 503 }),
		],
		['network error', () => Promise.reject(new Error('offline'))],
		['malformed JSON', () => new Response('not json', { status: 200 })],
	])('browser: returns null authStatus on %s', async (_name, responder) => {
		const { load } = await importLoad(true);
		vi.stubGlobal('fetch', vi.fn().mockImplementation(responder));
		stubCookie('');
		expect(await load({ fetch: vi.fn() } as never)).toEqual({
			authStatus: null,
			browseBootstrap: null,
		});
	});

	it('browser: returns null authStatus on 3s abort timeout', async () => {
		const { load } = await importLoad(true);
		vi.stubGlobal(
			'fetch',
			vi.fn(
				(_url: string, init?: RequestInit) =>
					new Promise<Response>((_res, rej) =>
						init?.signal?.addEventListener('abort', () =>
							rej(new DOMException('The operation timed out', 'TimeoutError')),
						),
					),
			),
		);
		stubCookie('');
		expect(await load({ fetch: vi.fn() } as never)).toEqual({
			authStatus: null,
			browseBootstrap: null,
		});
	}, 10000);

	it.each([
		['200 ok', () => new Response(JSON.stringify(AUTH_STATUS), { status: 200 }), AUTH_STATUS],
		['503 error', () => new Response(JSON.stringify({ error: 'nope' }), { status: 503 }), null],
		['network failure', () => Promise.reject(new Error('backend down')), null],
	])('dev SSR branch: %s', async (_name, responder, wantAuth) => {
		const { load } = await importLoad(false);
		const eventFetch = vi.fn().mockImplementation(responder);
		const globalFetch = vi.fn();
		vi.stubGlobal('fetch', globalFetch);
		expect(await load({ fetch: eventFetch } as never)).toEqual({
			authStatus: wantAuth,
			browseBootstrap: null,
		});
		expect(eventFetch).toHaveBeenCalledWith(
			'/api/v1/auth/status',
			expect.objectContaining({ signal: expect.any(AbortSignal) }),
		);
		expect(globalFetch).not.toHaveBeenCalled();
	});
});
