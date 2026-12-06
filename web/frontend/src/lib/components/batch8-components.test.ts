import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, waitFor } from '@testing-library/svelte';
import { QueryClient } from '@tanstack/svelte-query';
import QueryClientWrapper from '$lib/components/QueryClientWrapper.svelte';
import ScreenshotManager from '$lib/components/ScreenshotManager.svelte';
import FileBrowser from '$lib/components/FileBrowser.svelte';
import MetadataPriority from '$lib/components/priority/MetadataPriority.svelte';
import HomePage from '../../routes/+page.svelte';
import { apiClient } from '$lib/api/client';
import type { Movie, SettingsConfig } from '$lib/api/types';

vi.mock('$app/environment', () => ({ browser: true }));

vi.mock('svelte/transition', () => ({
	fade: () => ({ duration: 0 }),
	fly: () => ({ duration: 0 }),
	slide: () => ({ duration: 0 }),
	scale: () => ({ duration: 0 }),
}));

vi.mock('svelte/animate', () => ({
	flip: () => ({ duration: 0 }),
}));

afterEach(() => {
	cleanup();
	localStorage.clear();
	vi.restoreAllMocks();
});

describe('P2-74 ScreenshotManager clears crop geometry on manual Poster URL edit', () => {
	it('sets poster_crop_bounds to null and poster_crop_source_full to false', async () => {
		const onUpdate = vi.fn();
		const movie = {
			id: 'IPX-123',
			title: 'Test',
			poster_url: 'https://old.example/poster.jpg',
			cropped_poster_url: '/temp/crop.jpg',
			should_crop_poster: true,
			poster_crop_bounds: { x: 0.1, y: 0.1, width: 0.5, height: 0.8 },
			poster_crop_source_full: true,
			cover_url: '',
			trailer_url: '',
			screenshot_urls: [],
		} as unknown as Movie;

		const view = render(ScreenshotManager, { movie, onUpdate });
		const posterInput = Array.from(view.container.querySelectorAll('input')).find(
			(i) => i.value === 'https://old.example/poster.jpg',
		) as HTMLInputElement | undefined;
		expect(posterInput).toBeTruthy();

		await fireEvent.input(posterInput!, { target: { value: 'https://new.example/poster.jpg' } });
		await fireEvent.change(posterInput!, { target: { value: 'https://new.example/poster.jpg' } });

		expect(onUpdate).toHaveBeenCalledWith(
			expect.objectContaining({
				poster_url: 'https://new.example/poster.jpg',
				should_crop_poster: false,
				cropped_poster_url: '',
				poster_crop_bounds: null,
				poster_crop_source_full: false,
			}),
		);
	});
});

describe('P2-75 FileBrowser Shift+Click selects only video files and invokes onFileSelect', () => {
	it('skips non-video files in range and notifies onFileSelect', async () => {
		const onFileSelect = vi.fn();
		const view = render(FileBrowser, {
			initialPath: '/videos',
			multiSelect: true,
			onFileSelect,
			initialData: {
				current_path: '/videos',
				parent_path: '/',
				items: [
					{
						name: 'a.mp4',
						path: '/videos/a.mp4',
						is_dir: false,
						size: 100,
						mod_time: '2026-01-01T00:00:00Z',
					},
					{
						name: 'b.nfo',
						path: '/videos/b.nfo',
						is_dir: false,
						size: 10,
						mod_time: '2026-01-01T00:00:00Z',
					},
					{
						name: 'c.jpg',
						path: '/videos/c.jpg',
						is_dir: false,
						size: 20,
						mod_time: '2026-01-01T00:00:00Z',
					},
					{
						name: 'd.mkv',
						path: '/videos/d.mkv',
						is_dir: false,
						size: 200,
						mod_time: '2026-01-01T00:00:00Z',
					},
				],
			},
		});

		const firstBtn = view.getByText('a.mp4').closest('button') as HTMLButtonElement;
		const lastBtn = view.getByText('d.mkv').closest('button') as HTMLButtonElement;

		await fireEvent.click(firstBtn);
		expect(onFileSelect).toHaveBeenLastCalledWith(['/videos/a.mp4']);

		await fireEvent.click(lastBtn, { shiftKey: true });
		expect(onFileSelect).toHaveBeenLastCalledWith(['/videos/a.mp4', '/videos/d.mkv']);
	});
});

describe('P2-72 MetadataPriority preserves disabled scrapers when reordering global priority', () => {
	it('keeps disabled scrapers in config.scrapers.priority on global reorder', async () => {
		const onUpdate = vi.fn();
		const config = {
			scrapers: {
				priority: ['r18dev', 'javdb', 'dmm'],
				r18dev: { enabled: true },
				javdb: { enabled: false },
				dmm: { enabled: true },
			},
			metadata: { priority: {} },
		} as unknown as SettingsConfig;

		const view = render(MetadataPriority, { config, onUpdate });
		const moveUpButtons = view.container.querySelectorAll('button[aria-label*="Move"]');
		const moveDmmUp = Array.from(moveUpButtons).find(
			(b) =>
				b.getAttribute('aria-label')?.toLowerCase().includes('up') &&
				!(b as HTMLButtonElement).disabled,
		) as HTMLButtonElement | undefined;
		expect(moveDmmUp).toBeTruthy();

		await fireEvent.click(moveDmmUp!);
		expect(onUpdate).toHaveBeenCalledTimes(1);
		const updated = onUpdate.mock.calls[0][0] as SettingsConfig;
		expect(updated.scrapers.priority).toEqual(['dmm', 'r18dev', 'javdb']);
	});
});

describe('P2-88 Home dashboard reads localStorage paths even when /api/v1/cwd returns empty string', () => {
	it('loads saved input/output paths when cwd is empty', async () => {
		localStorage.setItem('javinizer_input_path', '/saved/in');
		localStorage.setItem('javinizer_output_path', '/saved/out');
		vi.spyOn(apiClient, 'health').mockResolvedValue({ status: 'ok', version: '1.0.0' } as never);
		vi.spyOn(apiClient, 'getHistoryStats').mockResolvedValue({
			total: 0,
			success: 0,
			failed: 0,
			reverted: 0,
		} as never);
		vi.spyOn(apiClient, 'getHistory').mockResolvedValue({ records: [], total: 0 } as never);
		vi.spyOn(apiClient, 'listActresses').mockResolvedValue({ actresses: [], total: 0 } as never);
		vi.spyOn(apiClient, 'getCurrentWorkingDirectory').mockResolvedValue({ path: '' });

		const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
		const view = render(HomePage, {}, { wrapper: QueryClientWrapper, wrapperProps: { client } });

		await waitFor(() => {
			expect(view.container.textContent).toContain('/saved/in');
			expect(view.container.textContent).toContain('/saved/out');
		});
		client.clear();
	});
});
