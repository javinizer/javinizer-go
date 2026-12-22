import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { createTrackedQueryClient, renderWithQuery } from '../../../test/harness/dom';
import { makeDumpStatus } from '../../../test/harness/fixtures';
import { cleanup, fireEvent, waitFor } from '@testing-library/svelte';
import type { QueryClient } from '@tanstack/svelte-query';
import { apiClient } from '$lib/api/client';
import type { Config } from '$lib/api/types';
import SettingsPage from './+page.svelte';
import GenresPage from '../genres/+page.svelte';

vi.mock('$lib/api/client', () => ({
	apiClient: {
		getConfig: vi.fn(),
		getAvailableScrapers: vi.fn(),
		getVersionStatus: vi.fn(),
		listProfiles: vi.fn(),
		listTokens: vi.fn(),
		r18dev: { getDumpStatus: vi.fn() },
		listGenreReplacements: vi.fn(),
		listIgnoredGenres: vi.fn(),
		listFavoriteGenres: vi.fn(),
	},
}));
vi.mock('svelte/transition', async () => {
	const { noopTransitions } = await import('../../../test/harness/mocks');
	return noopTransitions;
});

let client: QueryClient;
beforeEach(() => {
	vi.resetAllMocks();
	client = createTrackedQueryClient();
	vi.mocked(apiClient.getConfig).mockResolvedValue({
		scrapers: {},
		metadata: { genre_replacement: { enabled: true, auto_add: false } },
	} as Config);
	vi.mocked(apiClient.getAvailableScrapers).mockResolvedValue({ scrapers: [] });
	vi.mocked(apiClient.listProfiles).mockResolvedValue({ profiles: [], total: 0 });
	vi.mocked(apiClient.getVersionStatus).mockResolvedValue({
		current: 'v1.6.4',
		update_available: false,
		source: 'disabled',
	} as Awaited<ReturnType<typeof apiClient.getVersionStatus>>);
	vi.mocked(apiClient.listTokens).mockResolvedValue({ tokens: [], count: 0 });
	vi.mocked(apiClient.r18dev.getDumpStatus).mockResolvedValue(
		makeDumpStatus({ enabled: false, path: '' }),
	);
});
afterEach(() => {
	cleanup();
	client.clear();
});

it('keeps inline genre switches and links to the dedicated manager without fetching rules', async () => {
	const view = renderWithQuery(SettingsPage, {}, client);
	const section = await view.findByRole('button', { name: /^Genre Replacements/ });
	await fireEvent.click(section);

	const enabled = view.getByRole('checkbox', { name: 'Enable genre replacement' });
	const autoAdd = view.getByRole('checkbox', { name: 'Auto-add genres' });
	expect((enabled as HTMLInputElement).checked).toBe(true);
	expect((autoAdd as HTMLInputElement).checked).toBe(false);
	await fireEvent.click(enabled);
	await fireEvent.click(autoAdd);
	expect((enabled as HTMLInputElement).checked).toBe(false);
	expect((autoAdd as HTMLInputElement).checked).toBe(true);
	expect(view.getByRole('link', { name: 'Manage Genres' }).getAttribute('href')).toBe('/genres');
	expect(apiClient.listGenreReplacements).not.toHaveBeenCalled();
});

it('renders and filters replacement rules on the dedicated genre manager', async () => {
	vi.mocked(apiClient.listGenreReplacements).mockResolvedValue({
		replacements: [
			{
				id: 1,
				original: 'Sample original',
				replacement: 'Sample replacement',
				created_at: '2026-10-20T00:00:00Z',
				updated_at: '2026-10-20T00:00:00Z',
			},
		],
		count: 1,
		limit: 500,
		offset: 0,
		total: 1,
	});
	vi.mocked(apiClient.listIgnoredGenres).mockResolvedValue({
		ignored_genres: ['Sample ignored'],
		count: 1,
	});
	vi.mocked(apiClient.listFavoriteGenres).mockResolvedValue({
		favorites: ['Sample favorite'],
		count: 1,
	});
	const view = renderWithQuery(GenresPage, {}, client);
	await view.findByText('Sample original', { exact: true });
	expect(view.getByText('Sample replacement', { exact: true })).toBeTruthy();
	expect(view.getByText('Sample ignored', { exact: true })).toBeTruthy();
	expect(view.getByText('Sample favorite', { exact: true })).toBeTruthy();
	expect(apiClient.listGenreReplacements).toHaveBeenCalledWith({ limit: 500 });

	const search = view.getByPlaceholderText('Search by original or replacement...');
	await fireEvent.input(search, { target: { value: 'not present' } });
	await waitFor(() => expect(view.queryByText('Sample original', { exact: true })).toBeNull());
	await fireEvent.input(search, { target: { value: '' } });
	await view.findByText('Sample original', { exact: true });
});
