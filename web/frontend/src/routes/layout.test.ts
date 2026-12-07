import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { render, fireEvent, waitFor } from '@testing-library/svelte';
import Layout from './+layout.svelte';
import { tick } from 'svelte';

const titlePage = vi.hoisted(() => ({
	url: { pathname: '/' },
	route: { id: '/' },
	error: null as null | { message: string },
}));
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

// Mutable holder so tests can simulate a job being tracked midway through
// the restore HTTP call (vi.hoisted: factory-safe for the hoisted vi.mock).
const bgJobMock = vi.hoisted(() => ({ jobId: null as string | null }));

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

import { toastStore } from '$lib/stores/toast';

const mod = await import('$lib/api/client');
const apiClient = vi.mocked(mod.apiClient);
const websocket = await import('$lib/stores/websocket');

if (!Element.prototype.animate) {
	Element.prototype.animate = function () {
		const anim = {
			onfinish: null as (() => void) | null,
			oncancel: null as (() => void) | null,
			cancel() {},
			finish() {
				anim.onfinish?.();
			},
			addEventListener() {},
			removeEventListener() {},
		};
		queueMicrotask(() => anim.onfinish?.());
		return anim as unknown as Animation;
	};
}

// jsdom has no ResizeObserver; the wizard's stage-height measurement effect
// uses one, so polyfill it to avoid uncaught exceptions during render.
if (typeof globalThis.ResizeObserver === 'undefined') {
	globalThis.ResizeObserver = class {
		observe() {}
		unobserve() {}
		disconnect() {}
	} as unknown as typeof ResizeObserver;
}

function uninitializedStatus() {
	return { initialized: false, authenticated: false, username: null } as unknown as Awaited<
		ReturnType<typeof apiClient.getAuthStatus>
	>;
}

function authenticatedStatus() {
	return { initialized: true, authenticated: true, username: 'admin' } as unknown as Awaited<
		ReturnType<typeof apiClient.getAuthStatus>
	>;
}

function freshConfig(allowed: string[] = [], overrides: Record<string, unknown> = {}) {
	return {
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
	} as unknown as Awaited<ReturnType<typeof apiClient.getConfig>>;
}

function scrapersResponse() {
	return [
		{ name: 'r18', display_title: 'R18', enabled: true, options: {} },
		{ name: 'javlibrary', display_title: 'JavLibrary', enabled: true, options: {} },
	] as unknown as Awaited<ReturnType<typeof apiClient.getScrapers>>;
}

function findButton(container: HTMLElement, text: string): HTMLButtonElement | undefined {
	return Array.from(container.querySelectorAll('button')).find((b) =>
		b.textContent?.includes(text),
	) as HTMLButtonElement;
}

async function fillCredentials(container: HTMLElement) {
	const username = container.querySelector('input[placeholder="admin"]') as HTMLInputElement;
	const password = container.querySelector(
		'input[placeholder="At least 8 characters"]',
	) as HTMLInputElement;
	const confirm = container.querySelector(
		'input[placeholder="Re-enter password"]',
	) as HTMLInputElement;
	await fireEvent.input(username, { target: { value: 'admin' } });
	await fireEvent.input(password, { target: { value: 'password123' } });
	await fireEvent.input(confirm, { target: { value: 'password123' } });
	return { username, password, confirm };
}

// Register the admin account and dismiss the credentials-confirmation
// interstitial, landing on the directories step. Registration is now a
// two-click flow: Create admin account → Continue to library setup
// (acknowledges and advances).
async function proceedToDirectories(container: HTMLElement) {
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
	apiClient.getAuthStatus.mockReset();
	apiClient.getAuthStatus.mockResolvedValue(uninitializedStatus());
	apiClient.listOrganizedJobs.mockReset();
	apiClient.listOrganizedJobs.mockResolvedValue({ jobs: [] } as unknown as Awaited<
		ReturnType<typeof apiClient.listOrganizedJobs>
	>);
	bgJobMock.jobId = null;
	apiClient.getScrapers.mockResolvedValue(scrapersResponse());
	apiClient.getConfig.mockResolvedValue(freshConfig());
	apiClient.getCurrentWorkingDirectory.mockResolvedValue({ path: '' });
	apiClient.updateSecurityConfig.mockResolvedValue({
		security: { allowed_directories: [] },
	} as unknown as Awaited<ReturnType<typeof apiClient.updateSecurityConfig>>);
	apiClient.updateConfig.mockResolvedValue({ message: 'ok' });
	toastStore.clear();
	vi.spyOn(toastStore, 'success');
	vi.spyOn(toastStore, 'info');
});

afterEach(() => {
	vi.restoreAllMocks();
	localStorage.clear();
});

describe('document title', () => {
	it.each(['/', '/browse'])('sets the fallback title on %s', async (path) => {
		titlePage.url.pathname = path;
		titlePage.route.id = path;
		render(Layout, { data: { authStatus: authenticatedStatus() } });
		await waitFor(() => expect(document.title).toBe('Javinizer'));
	});

	it('keeps the manual title when the authenticated manual route is rendered', async () => {
		titlePage.url.pathname = '/manual';
		titlePage.route.id = '/manual';
		render(Layout, { data: { authStatus: authenticatedStatus() } });
		await waitFor(() => expect(document.title).toBe('Manual Scrape'));
	});

	it('uses the fallback for a route error on /manual', async () => {
		titlePage.url.pathname = '/manual';
		titlePage.route.id = '/manual';
		titlePage.error = { message: 'Not found' };
		render(Layout, { data: { authStatus: authenticatedStatus() } });
		await waitFor(() => expect(document.title).toBe('Javinizer'));
	});

	it('uses the fallback during auth loading and on an auth error at /manual', async () => {
		titlePage.url.pathname = '/manual';
		titlePage.route.id = '/manual';
		let rejectStatus!: (error: Error) => void;
		apiClient.getAuthStatus.mockReturnValue(
			new Promise((_, reject) => {
				rejectStatus = reject;
			}),
		);
		render(Layout);
		await waitFor(() => expect(document.title).toBe('Javinizer'));
		rejectStatus(new Error('offline'));
		await waitFor(() => expect(document.body.textContent).toContain('offline'));
		expect(document.title).toBe('Javinizer');
	});

	it.each([false, true])(
		'uses the fallback for unauthenticated manual routes (initialized=%s)',
		async (initialized) => {
			titlePage.url.pathname = '/manual';
			titlePage.route.id = '/manual';
			render(Layout, { data: { authStatus: { initialized, authenticated: false } } });
			await waitFor(() => expect(document.title).toBe('Javinizer'));
		},
	);

	it('restores the fallback after logging out from the manual route', async () => {
		titlePage.url.pathname = '/manual';
		titlePage.route.id = '/manual';
		apiClient.getAuthStatus.mockResolvedValue({ initialized: true, authenticated: false });
		const { getByText } = render(Layout, { data: { authStatus: authenticatedStatus() } });
		await waitFor(() => expect(document.title).toBe('Manual Scrape'));
		await fireEvent.click(getByText('admin · Logout'));
		await waitFor(() => expect(document.title).toBe('Javinizer'));
	});
});

describe('authentication bootstrap', () => {
	it('renders server-authenticated navigation immediately without a blank or loading state', () => {
		apiClient.getAuthStatus.mockReturnValue(new Promise(() => {}));
		const { getByText, queryByText } = render(Layout, {
			data: { authStatus: authenticatedStatus() },
		});
		expect(getByText('Scrape')).toBeTruthy();
		expect(getByText('admin · Logout')).toBeTruthy();
		expect(queryByText('Checking authentication...')).toBeNull();
		expect(websocket.websocketStore.connect).toHaveBeenCalledTimes(1);
	});
	it('restores an in-flight job indicator on SSR-bootstrapped reload', async () => {
		const bgJob = await import('$lib/stores/background-job.svelte');
		apiClient.listOrganizedJobs.mockResolvedValue({
			jobs: [{ id: 'job-run-1', status: 'running', current_phase: 'scrape' }],
		} as unknown as Awaited<ReturnType<typeof apiClient.listOrganizedJobs>>);

		render(Layout, { data: { authStatus: authenticatedStatus() } });

		await waitFor(() => expect(apiClient.listOrganizedJobs).toHaveBeenCalledTimes(1));
		expect(apiClient.listOrganizedJobs).toHaveBeenCalledWith({
			status: 'running',
			phase: 'scrape',
			limit: 1,
		});
		expect(bgJob.restoreJob).toHaveBeenCalledWith('job-run-1');
	});

	it('restores an in-flight job indicator after the auth fetch path', async () => {
		const bgJob = await import('$lib/stores/background-job.svelte');
		apiClient.getAuthStatus.mockResolvedValue(authenticatedStatus());
		apiClient.listOrganizedJobs.mockResolvedValue({
			jobs: [{ id: 'job-run-2', status: 'running' }],
		} as unknown as Awaited<ReturnType<typeof apiClient.listOrganizedJobs>>);

		render(Layout);

		await waitFor(() => expect(bgJob.restoreJob).toHaveBeenCalledWith('job-run-2'));
	});

	it('does not restore when no job is running', async () => {
		const bgJob = await import('$lib/stores/background-job.svelte');
		apiClient.getAuthStatus.mockResolvedValue(authenticatedStatus());
		apiClient.listOrganizedJobs.mockResolvedValue({ jobs: [] } as unknown as Awaited<
			ReturnType<typeof apiClient.listOrganizedJobs>
		>);

		render(Layout);

		await waitFor(() => expect(apiClient.listOrganizedJobs).toHaveBeenCalledTimes(1));
		expect(bgJob.restoreJob).not.toHaveBeenCalled();
	});

	it('does not restore an apply-phase job (organize running is not a scrape)', async () => {
		const bgJob = await import('$lib/stores/background-job.svelte');
		apiClient.getAuthStatus.mockResolvedValue(authenticatedStatus());
		apiClient.listOrganizedJobs.mockResolvedValue({
			jobs: [{ id: 'job-apply-1', status: 'running', current_phase: 'apply' }],
		} as unknown as Awaited<ReturnType<typeof apiClient.listOrganizedJobs>>);

		render(Layout);

		await waitFor(() => expect(apiClient.listOrganizedJobs).toHaveBeenCalledTimes(1));
		expect(bgJob.restoreJob).not.toHaveBeenCalled();
	});

	it('restores when current_phase is absent (legacy backend)', async () => {
		const bgJob = await import('$lib/stores/background-job.svelte');
		apiClient.getAuthStatus.mockResolvedValue(authenticatedStatus());
		apiClient.listOrganizedJobs.mockResolvedValue({
			jobs: [{ id: 'job-legacy-1', status: 'running' }],
		} as unknown as Awaited<ReturnType<typeof apiClient.listOrganizedJobs>>);

		render(Layout);

		await waitFor(() => expect(bgJob.restoreJob).toHaveBeenCalledWith('job-legacy-1'));
	});

	it('restores the scrape row even when a newer apply job heads the running list (codex P2)', async () => {
		const bgJob = await import('$lib/stores/background-job.svelte');
		apiClient.getAuthStatus.mockResolvedValue(authenticatedStatus());
		apiClient.listOrganizedJobs.mockResolvedValue({
			jobs: [
				{ id: 'job-apply-new', status: 'running', current_phase: 'apply' },
				{ id: 'job-scrape-old', status: 'running', current_phase: 'scrape' },
			],
		} as unknown as Awaited<ReturnType<typeof apiClient.listOrganizedJobs>>);

		render(Layout);

		// no row cap: any limit would let newest-first SQL discard the scrape row
		await waitFor(() =>
			expect(apiClient.listOrganizedJobs).toHaveBeenCalledWith({
				status: 'running',
				phase: 'scrape',
				limit: 1,
			}),
		);
		await waitFor(() => expect(bgJob.restoreJob).toHaveBeenCalledWith('job-scrape-old'));
	});

	it('reconciles once when the probe races the pending-to-running flip (issue #256)', async () => {
		const bgJob = await import('$lib/stores/background-job.svelte');
		apiClient.getAuthStatus.mockResolvedValue(authenticatedStatus());
		apiClient.listOrganizedJobs
			.mockResolvedValueOnce({ jobs: [] } as unknown as Awaited<
				ReturnType<typeof apiClient.listOrganizedJobs>
			>)
			.mockResolvedValueOnce({
				jobs: [{ id: 'job-flip-1', status: 'running', current_phase: 'scrape' }],
			} as unknown as Awaited<ReturnType<typeof apiClient.listOrganizedJobs>>);

		render(Layout);

		await waitFor(() => expect(apiClient.listOrganizedJobs).toHaveBeenCalledTimes(1));
		expect(bgJob.restoreJob).not.toHaveBeenCalled();

		await waitFor(() => expect(bgJob.restoreJob).toHaveBeenCalledWith('job-flip-1'), {
			timeout: 3000,
		});
		// The reconcile is one-shot: nothing probes a third time.
		await new Promise((resolve) => setTimeout(resolve, 1600));
		expect(apiClient.listOrganizedJobs).toHaveBeenCalledTimes(2);
	});

	it('re-probes once after a transient restore lookup failure (codex P2)', async () => {
		const bgJob = await import('$lib/stores/background-job.svelte');
		apiClient.getAuthStatus.mockResolvedValue(authenticatedStatus());
		apiClient.listOrganizedJobs
			.mockRejectedValueOnce(new Error('temporary 500'))
			.mockResolvedValueOnce({
				jobs: [{ id: 'job-flip-2', status: 'running', current_phase: 'scrape' }],
			} as unknown as Awaited<ReturnType<typeof apiClient.listOrganizedJobs>>);

		render(Layout);

		await waitFor(() => expect(apiClient.listOrganizedJobs).toHaveBeenCalledTimes(1));
		expect(bgJob.restoreJob).not.toHaveBeenCalled();

		// the failed probe schedules the bounded retry, and the retry restores
		await waitFor(() => expect(bgJob.restoreJob).toHaveBeenCalledWith('job-flip-2'), {
			timeout: 3000,
		});
	});

	it('does not restore a completed job returned despite the running filter', async () => {
		const bgJob = await import('$lib/stores/background-job.svelte');
		apiClient.getAuthStatus.mockResolvedValue(authenticatedStatus());
		apiClient.listOrganizedJobs.mockResolvedValue({
			jobs: [{ id: 'job-done-1', status: 'completed' }],
		} as unknown as Awaited<ReturnType<typeof apiClient.listOrganizedJobs>>);

		render(Layout);

		await waitFor(() => expect(apiClient.listOrganizedJobs).toHaveBeenCalledTimes(1));
		expect(bgJob.restoreJob).not.toHaveBeenCalled();
	});

	it('does not clobber a job started while the restore call was in flight', async () => {
		const bgJob = await import('$lib/stores/background-job.svelte');
		apiClient.getAuthStatus.mockResolvedValue(authenticatedStatus());
		// Simulate the user starting a new scrape after restore was triggered
		// but before the listOrganizedJobs response lands.
		apiClient.listOrganizedJobs.mockImplementation(async () => {
			bgJobMock.jobId = 'job-manual';
			return { jobs: [{ id: 'job-run-3', status: 'running' }] } as unknown as Awaited<
				ReturnType<typeof apiClient.listOrganizedJobs>
			>;
		});

		render(Layout);

		await waitFor(() => expect(apiClient.listOrganizedJobs).toHaveBeenCalledTimes(1));
		await waitFor(() => expect(bgJobMock.jobId).toBe('job-manual'));
		expect(bgJob.restoreJob).not.toHaveBeenCalled();
	});

	it('silently ignores restore API failures and renders normally', async () => {
		const bgJob = await import('$lib/stores/background-job.svelte');
		apiClient.getAuthStatus.mockResolvedValue(authenticatedStatus());
		apiClient.listOrganizedJobs.mockRejectedValue(new Error('jobs api down'));

		const { getByText } = render(Layout);

		await waitFor(() => expect(apiClient.listOrganizedJobs).toHaveBeenCalledTimes(1));
		expect(bgJob.restoreJob).not.toHaveBeenCalled();
		await waitFor(() => expect(getByText('Scrape')).toBeTruthy());
	});

	it('does not call the jobs API when unauthenticated', async () => {
		apiClient.getAuthStatus.mockResolvedValue({
			initialized: true,
			authenticated: false,
			username: null,
		} as unknown as Awaited<ReturnType<typeof apiClient.getAuthStatus>>);

		render(Layout);

		await waitFor(() => expect(apiClient.getAuthStatus).toHaveBeenCalledTimes(1));
		expect(apiClient.listOrganizedJobs).not.toHaveBeenCalled();
	});

	it('shows no loading message for fast checks and reveals one only after 500ms', async () => {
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
describe('first-run setup wizard', () => {
	it('shows the credentials step before auth is initialized', async () => {
		const { container } = render(Layout);
		await waitFor(() => expect(container.textContent).toContain('Create your admin account'));
		expect(container.textContent).toContain('Admin Account');
		expect(findButton(container, 'Create admin account')).toBeTruthy();
	});

	it('creates the admin account and advances to the directories step', async () => {
		apiClient.setupAuth.mockResolvedValue(
			authenticatedStatus() as unknown as Awaited<ReturnType<typeof apiClient.setupAuth>>,
		);

		const { container } = render(Layout);
		await waitFor(() => expect(container.textContent).toContain('Create your admin account'));
		await proceedToDirectories(container);
		// directories/scrapers are staged — no config/security calls yet at step 1
		expect(apiClient.getConfig).not.toHaveBeenCalled();
		expect(apiClient.updateSecurityConfig).not.toHaveBeenCalled();
	});

	it('hides the Back button on the directories step (credentials are committed)', async () => {
		apiClient.setupAuth.mockResolvedValue(
			authenticatedStatus() as unknown as Awaited<ReturnType<typeof apiClient.setupAuth>>,
		);

		const { container } = render(Layout);
		await waitFor(() => expect(container.textContent).toContain('Create your admin account'));
		await proceedToDirectories(container);
		expect(findButton(container, 'Back')).toBeUndefined();
	});

	it('stages directories and advances to the scrapers step without committing', async () => {
		apiClient.setupAuth.mockResolvedValue(
			authenticatedStatus() as unknown as Awaited<ReturnType<typeof apiClient.setupAuth>>,
		);

		const { container } = render(Layout);
		await waitFor(() => expect(container.textContent).toContain('Create your admin account'));
		await proceedToDirectories(container);

		const dirInput = container.querySelector(
			'input[placeholder*="Add a directory"]',
		) as HTMLInputElement;
		await fireEvent.input(dirInput, { target: { value: '/mnt/videos' } });
		await fireEvent.click(
			container.querySelector('button[title="Add allowed directory"]') as HTMLButtonElement,
		);
		await tick();

		await fireEvent.click(findButton(container, 'Continue')!);

		await waitFor(() => expect(container.textContent).toContain('Choose your metadata sources'));
		// staged — nothing committed yet
		expect(apiClient.updateSecurityConfig).not.toHaveBeenCalled();
	});

	it('commits staged directories and scraper selection together on Finish', async () => {
		apiClient.setupAuth.mockResolvedValue(
			authenticatedStatus() as unknown as Awaited<ReturnType<typeof apiClient.setupAuth>>,
		);
		apiClient.getConfig.mockResolvedValue({
			scrapers: { priority: [] },
			api: {
				security: {
					allowed_directories: [],
					denied_directories: ['/sensitive'],
					allow_unc: true,
					allowed_unc_servers: ['\\\\srv\\share'],
				},
			},
		} as unknown as Awaited<ReturnType<typeof apiClient.getConfig>>);

		const { container } = render(Layout);
		await waitFor(() => expect(container.textContent).toContain('Create your admin account'));
		await proceedToDirectories(container);

		const dirInput = container.querySelector(
			'input[placeholder*="Add a directory"]',
		) as HTMLInputElement;
		await fireEvent.input(dirInput, { target: { value: '/mnt/videos' } });
		await fireEvent.click(
			container.querySelector('button[title="Add allowed directory"]') as HTMLButtonElement,
		);
		await tick();

		await fireEvent.click(findButton(container, 'Continue')!);

		await waitFor(() => expect(container.textContent).toContain('Choose your metadata sources'));
		await waitFor(() => expect(apiClient.getScrapers).toHaveBeenCalledTimes(1));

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
			scrapers: {
				priority: string[];
				r18: { enabled: boolean };
				javlibrary: { enabled: boolean };
			};
		};
		expect(payload.scrapers.priority).toEqual(['r18', 'javlibrary']);
		expect(payload.scrapers.r18.enabled).toBe(true);
		expect(payload.scrapers.javlibrary.enabled).toBe(true);
		await waitFor(() => expect(vi.mocked(toastStore.success)).toHaveBeenCalled());
	});

	it('commits a typed directory on Enter before finishing', async () => {
		apiClient.setupAuth.mockResolvedValue(
			authenticatedStatus() as unknown as Awaited<ReturnType<typeof apiClient.setupAuth>>,
		);

		const { container } = render(Layout);
		await waitFor(() => expect(container.textContent).toContain('Create your admin account'));
		await proceedToDirectories(container);

		const dirInput = container.querySelector(
			'input[placeholder*="Add a directory"]',
		) as HTMLInputElement;
		await fireEvent.input(dirInput, { target: { value: '/mnt/videos' } });
		await fireEvent.keyDown(dirInput, { key: 'Enter' });
		await tick();

		await fireEvent.click(findButton(container, 'Continue')!);
		await waitFor(() => expect(container.textContent).toContain('Choose your metadata sources'));
		await fireEvent.click(findButton(container, 'Finish Setup')!);

		await waitFor(() => expect(apiClient.updateSecurityConfig).toHaveBeenCalledTimes(1));
		expect(apiClient.updateSecurityConfig).toHaveBeenCalledWith(
			expect.objectContaining({ allowed_directories: ['/mnt/videos'] }),
		);
	});

	it('skips the directories step and still advances to scrapers', async () => {
		apiClient.setupAuth.mockResolvedValue(
			authenticatedStatus() as unknown as Awaited<ReturnType<typeof apiClient.setupAuth>>,
		);

		const { container } = render(Layout);
		await waitFor(() => expect(container.textContent).toContain('Create your admin account'));
		await proceedToDirectories(container);

		await fireEvent.click(findButton(container, 'Skip for now')!);

		await waitFor(() => expect(container.textContent).toContain('Choose your metadata sources'));
		expect(apiClient.updateSecurityConfig).not.toHaveBeenCalled();
	});

	it('shows a Back button on the scrapers step that returns to directories', async () => {
		apiClient.setupAuth.mockResolvedValue(
			authenticatedStatus() as unknown as Awaited<ReturnType<typeof apiClient.setupAuth>>,
		);

		const { container } = render(Layout);
		await waitFor(() => expect(container.textContent).toContain('Create your admin account'));
		await proceedToDirectories(container);
		await fireEvent.click(findButton(container, 'Continue')!);

		await waitFor(() => expect(container.textContent).toContain('Choose your metadata sources'));
		const back = findButton(container, 'Back');
		expect(back).toBeTruthy();
		await fireEvent.click(back!);

		await waitFor(() => expect(container.textContent).toContain('Point Javinizer at your library'));
	});

	it('pre-fills the directories list with a sensible default path after registration', async () => {
		apiClient.setupAuth.mockResolvedValue(
			authenticatedStatus() as unknown as Awaited<ReturnType<typeof apiClient.setupAuth>>,
		);
		apiClient.getCurrentWorkingDirectory.mockResolvedValue({ path: '/home/test/Videos' });

		const { container } = render(Layout);
		await waitFor(() => expect(container.textContent).toContain('Create your admin account'));
		await proceedToDirectories(container);

		await waitFor(() => expect(container.textContent).toContain('/home/test/Videos'));
		// The pre-filled path is staged as the default (first) allowed directory.
		expect(apiClient.getCurrentWorkingDirectory).toHaveBeenCalledTimes(1);
	});

	it('commits the pre-filled default directory on Finish', async () => {
		apiClient.setupAuth.mockResolvedValue(
			authenticatedStatus() as unknown as Awaited<ReturnType<typeof apiClient.setupAuth>>,
		);
		apiClient.getCurrentWorkingDirectory.mockResolvedValue({ path: '/home/test/Videos' });

		const { container } = render(Layout);
		await waitFor(() => expect(container.textContent).toContain('Create your admin account'));
		await proceedToDirectories(container);
		await waitFor(() => expect(container.textContent).toContain('/home/test/Videos'));

		await fireEvent.click(findButton(container, 'Continue')!);
		await waitFor(() => expect(container.textContent).toContain('Choose your metadata sources'));
		await waitFor(() => expect(apiClient.getScrapers).toHaveBeenCalledTimes(1));
		await fireEvent.click(findButton(container, 'Finish Setup')!);

		await waitFor(() => expect(apiClient.updateSecurityConfig).toHaveBeenCalledTimes(1));
		expect(apiClient.updateSecurityConfig).toHaveBeenCalledWith(
			expect.objectContaining({ allowed_directories: ['/home/test/Videos'] }),
		);
	});

	it('leaves the directories list empty when /cwd returns an empty path', async () => {
		apiClient.setupAuth.mockResolvedValue(
			authenticatedStatus() as unknown as Awaited<ReturnType<typeof apiClient.setupAuth>>,
		);
		apiClient.getCurrentWorkingDirectory.mockResolvedValue({ path: '' });

		const { container } = render(Layout);
		await waitFor(() => expect(container.textContent).toContain('Create your admin account'));
		await proceedToDirectories(container);

		await waitFor(() => expect(apiClient.getCurrentWorkingDirectory).toHaveBeenCalledTimes(1));
		expect(container.textContent).toContain('No directories added yet');
		expect(container.textContent).not.toContain('/home');
	});

	it('clears all localStorage and cookies when the wizard is shown (first-run)', async () => {
		localStorage.setItem('javinizer_test_stale', 'stale');
		localStorage.setItem('javinizer_input_path', '/old/path');
		localStorage.setItem('javinizer_session', 'old-session-id');
		expect(localStorage.getItem('javinizer_test_stale')).toBe('stale');

		document.cookie = 'javinizer_test=stale; path=/';
		expect(document.cookie).toContain('javinizer_test');

		const { container } = render(Layout);
		await waitFor(() => expect(container.textContent).toContain('Create your admin account'));

		expect(localStorage.getItem('javinizer_test_stale')).toBeNull();
		expect(localStorage.getItem('javinizer_input_path')).toBeNull();
		expect(localStorage.getItem('javinizer_session')).toBeNull();
		expect(localStorage.length).toBe(0);
		expect(document.cookie).not.toContain('javinizer_test');
	});

	it('does not clear localStorage when the app is already initialized', async () => {
		apiClient.getAuthStatus.mockResolvedValue({
			initialized: true,
			authenticated: false,
			username: null,
		} as unknown as Awaited<ReturnType<typeof apiClient.getAuthStatus>>);
		localStorage.setItem('javinizer_test_keep', 'keep');

		const { container } = render(Layout);
		await waitFor(() => expect(container.textContent).toContain('Login Required'));

		expect(localStorage.getItem('javinizer_test_keep')).toBe('keep');
	});
});

it('creates the admin account when submitting the credentials form', async () => {
	apiClient.setupAuth.mockResolvedValue(
		authenticatedStatus() as unknown as Awaited<ReturnType<typeof apiClient.setupAuth>>,
	);

	const { container } = render(Layout);
	await waitFor(() => expect(container.textContent).toContain('Create your admin account'));
	await fillCredentials(container);

	const form = container.querySelector('#credentials-form') as HTMLFormElement;
	await fireEvent.submit(form);

	await waitFor(() => expect(apiClient.setupAuth).toHaveBeenCalledTimes(1));
	await waitFor(() => expect(container.textContent).toContain('Your admin account is secured'));
});

it('re-renders translated login UI without reloading when localStorage is denied', async () => {
	const { clearMemoryLocaleStorage, selectLocale } = await import('$lib/i18n/locale');
	const { setLocale } = await import('$lib/paraglide/runtime');
	const m = await import('$lib/paraglide/messages');
	await setLocale('en', { reload: false });
	clearMemoryLocaleStorage();

	apiClient.getAuthStatus.mockResolvedValue({
		initialized: true,
		authenticated: false,
		username: null,
	} as unknown as Awaited<ReturnType<typeof apiClient.getAuthStatus>>);

	vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
		throw new Error('storage denied');
	});
	vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
		throw new Error('storage denied');
	});
	vi.spyOn(Storage.prototype, 'removeItem').mockImplementation(() => {
		throw new Error('storage denied');
	});

	try {
		const { container } = render(Layout);
		await waitFor(() => expect(container.textContent).toContain('Login Required'));

		await selectLocale('ja');
		await tick();

		const expectedJapanese = m.auth_login_required({ locale: 'ja' });
		await waitFor(() => expect(container.textContent).toContain(expectedJapanese));
	} finally {
		vi.restoreAllMocks();
		clearMemoryLocaleStorage();
		await setLocale('en', { reload: false });
	}
});
