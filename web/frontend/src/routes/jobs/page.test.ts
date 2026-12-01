import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, render, waitFor, within } from '@testing-library/svelte';
import { QueryClient } from '@tanstack/svelte-query';
import QueryClientWrapper from '$lib/components/QueryClientWrapper.svelte';
import { apiClient } from '$lib/api/client';
import { toastStore } from '$lib/stores/toast';
import * as m from '$lib/paraglide/messages';
import type { BatchJobResponse, Config } from '$lib/api/types';
import JobsPage from './+page.svelte';

vi.mock('svelte/transition', () => ({
	fade: () => ({ duration: 0 }),
	fly: () => ({ duration: 0 }),
	scale: () => ({ duration: 0 }),
}));

vi.mock('$app/stores', async () => {
	const { writable } = await import('svelte/store');
	return {
		page: writable({
			url: new URL('http://localhost/jobs'),
		}),
	};
});

function jobFixture(overrides: Partial<BatchJobResponse>): BatchJobResponse {
	return {
		id: 'job-default-1234',
		status: 'completed',
		total_files: 1,
		completed: 1,
		failed: 0,
		operation_count: 0,
		reverted_count: 0,
		noop_count: 0,
		excluded: {},
		progress: 100,
		destination: '/dest',
		results: {},
		files: ['/incoming/ABC-001.mp4'],
		started_at: '2026-01-01T00:00:00Z',
		update: false,
		...overrides,
	};
}

let client: QueryClient;

beforeEach(() => {
	toastStore.clear();
	client = new QueryClient({
		defaultOptions: {
			queries: { retry: false, gcTime: 0 },
			mutations: { retry: false, gcTime: 0 },
		},
	});
	vi.spyOn(apiClient, 'getConfig').mockResolvedValue({
		output: { allow_revert: false },
	} as unknown as Config);
	vi.spyOn(apiClient, 'listProfiles');
});

afterEach(() => {
	cleanup();
	client.clear();
	vi.restoreAllMocks();
	toastStore.clear();
});

describe('jobs page profile badges', () => {
	it('renders profile name badge, fallback id badge, missing warning badge, and omits badge for default jobs without calling listProfiles', async () => {
		vi.spyOn(apiClient, 'listBatchJobs').mockResolvedValue({
			jobs: [
				jobFixture({
					id: 'job-named-1111',
					files: ['/incoming/NAMED-001.mp4'],
					profile_id: 'prof-anime',
					profile_name: 'Anime 4K',
					profile_missing: false,
				}),
				jobFixture({
					id: 'job-idonly-2222',
					files: ['/incoming/IDONLY-002.mp4'],
					profile_id: 'prof-custom',
					profile_missing: false,
				}),
				jobFixture({
					id: 'job-missing-3333',
					files: ['/incoming/MISSING-003.mp4'],
					profile_id: 'prof-deleted',
					profile_missing: true,
				}),
				jobFixture({
					id: 'job-default-4444',
					files: ['/incoming/DEFAULT-004.mp4'],
				}),
			],
		});

		const view = render(JobsPage, {}, { wrapper: QueryClientWrapper, wrapperProps: { client } });

		await waitFor(() => {
			expect(view.queryByText('Anime 4K')).not.toBeNull();
		});

		expect(view.getByText('Anime 4K')).toBeTruthy();
		expect(view.getByText('prof-custom')).toBeTruthy();
		expect(view.getByText(m.jobs_profile_missing())).toBeTruthy();

		const defaultRowId = view.getByText('job-defa');
		const defaultBadgeRow = defaultRowId.parentElement!;
		expect(within(defaultBadgeRow).queryByText(m.jobs_profile_missing())).toBeNull();
		expect(within(defaultBadgeRow).queryByText('Anime 4K')).toBeNull();
		expect(within(defaultBadgeRow).queryByText('prof-custom')).toBeNull();
		expect(defaultBadgeRow.querySelectorAll('span')).toHaveLength(2);

		expect(apiClient.listProfiles).not.toHaveBeenCalled();
	});
});
