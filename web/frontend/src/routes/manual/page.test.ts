import { describe, it, expect, vi, beforeEach } from 'vitest';
import { createTestQueryClient } from '$lib/test-setup';
import { render, fireEvent, waitFor } from '@testing-library/svelte';
import QueryClientWrapper from '$lib/components/QueryClientWrapper.svelte';
import {
	setPendingScrape,
	getPendingScrape,
	buildPendingScrapeSnapshot,
	clearPendingScrape,
} from '$lib/stores/pending-scrape.svelte';
import type { PendingScrape } from '$lib/stores/pending-scrape.svelte';
import ManualPage from './+page.svelte';
import { goto as mockGoto } from '$app/navigation';

vi.mock('$lib/api/client', () => ({
	apiClient: { batchScrape: vi.fn(), getScrapers: vi.fn(), listProfiles: vi.fn() },
}));
vi.mock('$lib/stores/background-job.svelte', () => ({ startJob: vi.fn() }));

const client = createTestQueryClient();
const mod = await import('$lib/api/client');
const bg = await import('$lib/stores/background-job.svelte');
const mockBatchScrape = vi.mocked(mod.apiClient.batchScrape);
const mockGetScrapers = vi.mocked(mod.apiClient.getScrapers);
const mockListProfiles = vi.mocked(mod.apiClient.listProfiles);
const mockStartJob = vi.mocked(bg.startJob);
const invalidateSpy = vi.spyOn(client, 'invalidateQueries');

const snapshot = (overrides: Partial<PendingScrape> = {}): PendingScrape => ({
	version: 2,
	files: ['/library/a.mp4'],
	applyPlan: {
		version: 1,
		video_operation: 'organize',
		destination: '/out',
		nfo_output: 'write',
		media_policy: 'missing',
	},
	showScraperSelector: true,
	selectedScrapers: ['javdb'],
	force: false,
	...overrides,
});
const renderPage = () =>
	render(ManualPage, {}, { wrapper: QueryClientWrapper, wrapperProps: { client } });

beforeEach(() => {
	vi.clearAllMocks();
	client.clear();
	mockBatchScrape.mockResolvedValue({ job_id: 'job-1' } as never);
	mockGetScrapers.mockResolvedValue([] as never);
	mockListProfiles.mockResolvedValue({ profiles: [], total: 0 } as never);
	clearPendingScrape();
	if (typeof sessionStorage !== 'undefined') sessionStorage.clear();
});

describe('/manual tracer', () => {
	it('renders summary + rows, classifies ID/URL badges, submits request, and redirects when empty', async () => {
		renderPage();
		await waitFor(() =>
			expect(mockGoto).toHaveBeenCalledWith(
				'/browse',
				expect.objectContaining({ replaceState: true }),
			),
		);
		vi.mocked(mockGoto).mockClear();

		setPendingScrape(snapshot());
		const { getByText, getByLabelText, getByRole, queryByText } = renderPage();
		for (const t of [
			'Manual Scrape',
			'Organize videos into another location',
			'Destination: /out',
			'a.mp4',
			'/library',
		]) {
			expect(getByText(t)).toBeTruthy();
		}
		expect(queryByText('Preset')).toBeNull();
		const input = getByLabelText('Manual input for /library/a.mp4') as HTMLInputElement;
		await fireEvent.input(input, { target: { value: 'https://example.com/v/123' } });
		expect(getByText('URL')).toBeTruthy();
		await fireEvent.input(input, { target: { value: 'IPX-123' } });
		expect(getByText('ID')).toBeTruthy();

		await fireEvent.click(getByRole('button', { name: 'Start manual scrape' }));
		await waitFor(() => expect(mockBatchScrape).toHaveBeenCalledTimes(1));
		expect(mockBatchScrape).toHaveBeenCalledWith(
			expect.objectContaining({
				files: ['/library/a.mp4'],
				strict: false,
				force: false,
				selected_scrapers: ['javdb'],
				manual_inputs: { '/library/a.mp4': 'IPX-123' },
				apply_plan: expect.objectContaining({ video_operation: 'organize', destination: '/out' }),
			}),
		);
		expect(mockStartJob).toHaveBeenCalledWith('job-1');
		expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['batch-jobs'] });
		expect(mockGoto).not.toHaveBeenCalled();

		clearPendingScrape();
		setPendingScrape(
			snapshot({
				applyPlan: {
					version: 1,
					video_operation: 'leave-in-place',
					nfo_output: 'write',
					media_policy: 'missing',
					merge: { scalar_strategy: 'prefer-scraper', array_strategy: 'replace' },
				},
			}),
		);
		expect(
			renderPage().getByText('Existing metadata: Prefer Scraped, arrays Replace'),
		).toBeTruthy();
	});

	it.each(['remove', 'clear'] as const)(
		'supports %s row/override actions before submitting',
		async (mode) => {
			setPendingScrape(snapshot({ files: ['/library/a.mp4', '/library/b.mp4'] }));
			const view = renderPage();
			const inputA = view.getByLabelText('Manual input for /library/a.mp4') as HTMLInputElement;
			const inputB = view.getByLabelText('Manual input for /library/b.mp4') as HTMLInputElement;
			if (mode === 'remove') {
				await fireEvent.input(inputB, { target: { value: 'IPX-999' } });
				await fireEvent.click(
					view.getByRole('button', { name: 'Remove /library/a.mp4 from batch' }),
				);
				expect(view.queryByText('a.mp4')).toBeNull();
				expect(view.queryByLabelText('Manual input for /library/a.mp4')).toBeNull();
				expect(view.getByText('Files (1)')).toBeTruthy();
			} else {
				await fireEvent.input(inputA, { target: { value: 'IPX-123' } });
				await fireEvent.input(inputB, { target: { value: 'https://example.com/v/1' } });
				await fireEvent.click(view.getByRole('button', { name: 'Clear all overrides' }));
				expect([inputA.value, inputB.value]).toEqual(['', '']);
				expect(view.getByText('Files (2)')).toBeTruthy();
				expect(view.getAllByText('Auto')).toHaveLength(2);
				expect(view.queryByRole('button', { name: 'Clear all overrides' })).toBeNull();
			}
			await fireEvent.click(view.getByRole('button', { name: 'Start manual scrape' }));
			await waitFor(() => expect(mockBatchScrape).toHaveBeenCalledTimes(1));
			expect(mockBatchScrape).toHaveBeenCalledWith(
				expect.objectContaining({
					files: mode === 'remove' ? ['/library/b.mp4'] : ['/library/a.mp4', '/library/b.mp4'],
					manual_inputs: mode === 'remove' ? { '/library/b.mp4': 'IPX-999' } : undefined,
				}),
			);
		},
	);
});

it.each([false, true])(
	'manual evidence choice is fresh, explicit and reset after accepted submission (%s)',
	async (enabled) => {
		setPendingScrape(Object.assign(snapshot(), { showOfflineEvidence: true }));
		const view = renderPage();
		const option = view.getByRole('checkbox', { name: /Show offline R18/ }) as HTMLInputElement;
		expect(option.checked).toBe(false);
		await fireEvent.input(view.getByLabelText('Manual input for /library/a.mp4'), {
			target: { value: 'IPX-123' },
		});
		if (enabled) await fireEvent.click(option);
		await fireEvent.click(view.getByRole('button', { name: 'Start manual scrape' }));
		await waitFor(() => expect(mockBatchScrape).toHaveBeenCalledTimes(1));
		const request = mockBatchScrape.mock.calls[0][0];
		if (enabled) expect(request.show_offline_evidence).toBe(true);
		else expect(request).not.toHaveProperty('show_offline_evidence');
		await waitFor(() => expect(option.checked).toBe(false));
	},
);

describe('/manual profile forwarding', () => {
	it.each(['prof-anime', ''])('preserves profileId=%j in snapshot', (profileId) => {
		const snap = buildPendingScrapeSnapshot({
			files: ['/library/a.mp4'],
			applyPlan: snapshot().applyPlan!,
			showScraperSelector: false,
			selectedScrapers: [],
			force: false,
			profileId,
		});
		if (profileId) {
			expect(snap.profileId).toBe(profileId);
			setPendingScrape(snap);
			expect(getPendingScrape()?.profileId).toBe(profileId);
		} else {
			expect(snap).not.toHaveProperty('profileId');
		}
	});

	it.each([true, false])('forwards profile_id=%s and badge accurately', async (withProfile) => {
		if (withProfile) {
			mockGetScrapers.mockResolvedValue([
				{ name: 'r18dev', display_title: 'R18.dev', enabled: true },
			] as never);
			mockListProfiles.mockResolvedValue({
				profiles: [{ id: 'prof-anime', slug: 'anime', name: 'Anime 4K' }],
				total: 1,
			} as never);
			setPendingScrape(
				snapshot({ profileId: 'prof-anime', showScraperSelector: false, selectedScrapers: [] }),
			);
		} else {
			setPendingScrape(snapshot());
		}
		const { findByText, queryByText, getByRole } = renderPage();
		await waitFor(() =>
			expect(mockGetScrapers).toHaveBeenCalledWith(withProfile ? 'prof-anime' : undefined),
		);
		if (withProfile) expect(await findByText('Profile: Anime 4K')).toBeTruthy();
		else {
			expect(mockListProfiles).not.toHaveBeenCalled();
			expect(queryByText(/^Profile:/)).toBeNull();
		}
		await fireEvent.click(getByRole('button', { name: 'Start manual scrape' }));
		await waitFor(() => expect(mockBatchScrape).toHaveBeenCalledTimes(1));
		const req = mockBatchScrape.mock.calls[0][0];
		if (withProfile) {
			expect(req.profile_id).toBe('prof-anime');
			expect(req).not.toHaveProperty('selected_scrapers');
		} else {
			expect(req).not.toHaveProperty('profile_id');
		}
	});
});
