import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, waitFor } from '@testing-library/svelte';
import { apiClient } from '$lib/api/client';
import * as m from '$lib/paraglide/messages';
import LogsPage from '../../routes/logs/+page.svelte';

vi.mock('svelte/transition', () => ({
	fade: () => ({ duration: 0 }),
	fly: () => ({ duration: 0 }),
	slide: () => ({ duration: 0 }),
}));

beforeEach(() => {
	vi.spyOn(apiClient, 'health').mockResolvedValue({
		status: 'ok',
		version: '1.0.0',
	} as Awaited<ReturnType<typeof apiClient.health>>);
	vi.spyOn(apiClient, 'getEventStats').mockResolvedValue({
		total: 2,
		by_type: { scraper: 1, organize: 1, system: 0 },
		by_severity: { error: 0, warn: 0, info: 2, debug: 0 },
	} as unknown as Awaited<ReturnType<typeof apiClient.getEventStats>>);
});

afterEach(() => {
	cleanup();
	vi.useRealTimers();
	vi.restoreAllMocks();
});

describe('logs page reliability fixes (P2-77)', () => {
	it('renders unknown severity safely without throwing and avoids duplicate mount fetch', async () => {
		const listSpy = vi.spyOn(apiClient, 'listEvents').mockResolvedValue({
			events: [
				{
					id: 1,
					event_type: 'system',
					severity: 'critical',
					message: 'Unexpected severity event',
					context: '{}',
					source: 'system',
					created_at: '2026-01-01T00:00:00Z',
				},
			],
			total: 1,
		});

		const view = render(LogsPage);
		await waitFor(() => expect(view.getByText('Unexpected severity event')).toBeTruthy());
		expect(listSpy).toHaveBeenCalledTimes(1);
	});

	it('polls while live mode is enabled and stops when toggled off', async () => {
		vi.useFakeTimers();
		const listSpy = vi.spyOn(apiClient, 'listEvents').mockResolvedValue({
			events: [],
			total: 0,
		});

		const view = render(LogsPage);
		await vi.advanceTimersByTimeAsync(10);
		expect(listSpy).toHaveBeenCalledTimes(1);

		const liveBtn = view.getByRole('button', { name: m.logs_paused() });
		await fireEvent.click(liveBtn);

		await vi.advanceTimersByTimeAsync(5000);
		expect(listSpy).toHaveBeenCalledTimes(2);

		const pauseBtn = view.getByRole('button', { name: m.logs_live() });
		await fireEvent.click(pauseBtn);
		await vi.advanceTimersByTimeAsync(10000);
		expect(listSpy).toHaveBeenCalledTimes(2);
	});
});
