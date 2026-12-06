import { describe, expect, it, vi } from 'vitest';
import { createScraperStore } from './scraper-store.svelte';
import { apiClient } from '$lib/api/client';
import { confirmDialog } from '$lib/stores/dialog.svelte';
import type { Config } from '$lib/api/types';

vi.mock('$lib/api/client', () => ({
	apiClient: { getAvailableScrapers: vi.fn() },
}));
vi.mock('$lib/stores/toast', () => ({
	toastStore: { success: vi.fn(), error: vi.fn(), warning: vi.fn() },
}));
vi.mock('$lib/stores/dialog.svelte', () => ({
	confirmDialog: vi.fn(),
}));

describe('scraper-store priority removal and reserved config keys (P2-73, P2-81)', () => {
	it('removes disabled scraper from scrapers.priority without re-adding it', async () => {
		vi.mocked(confirmDialog).mockResolvedValue(true);
		let config = {
			scrapers: {
				priority: ['r18dev', 'dmm'],
				r18dev: { enabled: true },
				dmm: { enabled: true },
			},
			metadata: {
				priority: {
					title: ['r18dev', 'dmm'],
					content_id: ['dmm'],
				},
			},
		} as unknown as Config;

		const store = createScraperStore({
			getConfig: () => config,
			setConfig: (next) => {
				config = next as Config;
			},
		});
		store.scrapers = [
			{ name: 'r18dev', enabled: true, displayName: 'R18', expanded: false, options: [] },
			{ name: 'dmm', enabled: true, displayName: 'DMM', expanded: false, options: [] },
		];

		expect(store.getScraperUsage('dmm').fields).toContain('Content ID');

		await store.toggleScraper(1);

		expect(store.scrapers[1].enabled).toBe(false);
		expect(config.scrapers?.priority).toEqual(['r18dev']);
		expect(config.metadata?.priority?.title).toEqual(['r18dev']);
		expect(config.metadata?.priority?.content_id).toEqual([]);

		await store.clearAllScrapers();
		expect(config.scrapers?.priority).toEqual([]);
	});

	it('excludes browser, scrape_actress, and other reserved keys in buildScraperList fallback', async () => {
		vi.mocked(apiClient.getAvailableScrapers).mockRejectedValue(new Error('offline'));
		const config = {
			scrapers: {
				priority: ['r18dev'],
				proxy: { enabled: false },
				flaresolverr: { enabled: false },
				browser: { enabled: false },
				scrape_actress: true,
				user_agent: 'UA',
				referer: 'Ref',
				timeout_seconds: 30,
				request_timeout_seconds: 180,
				r18dev: { enabled: true },
				dmm: { enabled: false },
			},
		} as unknown as Config;

		const store = createScraperStore({
			getConfig: () => config,
			setConfig: () => {},
		});

		await store.buildScraperList();

		expect(store.scrapers.map((s) => s.name)).toEqual(['r18dev', 'dmm']);
	});
});
