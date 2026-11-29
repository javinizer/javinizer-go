import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render } from '@testing-library/svelte';
import { QueryClient } from '@tanstack/svelte-query';
import { readable } from 'svelte/store';
import HomePage from './+page.svelte';
import QueryClientWrapper from '$lib/components/QueryClientWrapper.svelte';
import { GITHUB_REPO_URL } from '$lib/constants/links';

vi.mock('$lib/api/client', () => ({
	apiClient: {
		health: vi.fn(),
		getHistoryStats: vi.fn(),
		getHistory: vi.fn(),
		listActresses: vi.fn(),
		getCurrentWorkingDirectory: vi.fn(),
	},
}));

vi.mock('$lib/stores/websocket', () => ({
	websocketStore: readable({
		connected: true,
		skipped: false,
		messages: [],
		messagesByFile: {},
	}),
}));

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

const mod = await import('$lib/api/client');
const apiClient = vi.mocked(mod.apiClient);

describe('Home dashboard', () => {
	beforeEach(() => {
		vi.clearAllMocks();
		apiClient.health.mockResolvedValue({ status: 'ok', version: 'v1.6.7', scrapers: ['dmm'] });
		apiClient.getHistoryStats.mockResolvedValue({
			total: 0,
			success: 0,
			failed: 0,
			reverted: 0,
			by_operation: {
				scrape: 0,
				organize: 0,
				download: 0,
				nfo: 0,
			},
		});
		apiClient.getHistory.mockResolvedValue({ records: [], total: 0, limit: 8, offset: 0 });
		apiClient.listActresses.mockResolvedValue({
			actresses: [],
			count: 0,
			total: 0,
			limit: 1,
			offset: 0,
		});
		apiClient.getCurrentWorkingDirectory.mockResolvedValue({ path: '/videos' });
	});

	it('renders an external GitHub repository link in the footer', () => {
		const client = new QueryClient({
			defaultOptions: { queries: { retry: false } },
		});
		const { getByRole } = render(
			HomePage,
			{},
			{
				wrapper: QueryClientWrapper,
				wrapperProps: { client },
			},
		);

		const link = getByRole('link', { name: 'GitHub' });
		expect(link.getAttribute('href')).toBe(GITHUB_REPO_URL);
		expect(link.getAttribute('target')).toBe('_blank');
		expect(link.getAttribute('rel')).toBe('noopener noreferrer');
	});
});
