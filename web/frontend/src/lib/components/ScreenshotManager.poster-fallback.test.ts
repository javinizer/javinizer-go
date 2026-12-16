import { describe, it, expect, vi } from 'vitest';
import { fireEvent, render } from '@testing-library/svelte';
import type { Movie } from '$lib/api/types';
import ScreenshotManager from './ScreenshotManager.svelte';

vi.mock('$lib/api/client', () => ({
	apiClient: { getPreviewImageURL: (url: string) => url, withSessionParam: (url: string) => url },
}));
const geometry = { x: 0, y: 0, width: 200, height: 300 };
function preview(mode: string, overrides: Partial<Movie> = {}) {
	return render(ScreenshotManager, {
		props: {
			movie: {
				id: 'TEST',
				poster_url: '/source.jpg',
				cropped_poster_url: '/legacy-auto.jpg',
				should_crop_poster: true,
				...overrides,
			} as Movie,
			displayPosterUrl: '/legacy-auto.jpg',
			posterFallbackMode: mode,
			onUpdate: () => {},
		},
	});
}
describe('DMM artwork preview recovery', () => {
	const proxy = (url: string) => `/api/v1/temp/image?url=${encodeURIComponent(url)}&session=test`;

	it.each([
		'/api/v1/temp/posters/job/JUVR-237.jpg',
		proxy('https://example.com/dig/digital/video/juvr00237/juvr00237ps.jpg'),
		proxy('https://awsimgsrc.dmm.com/dig/digital/video/juvr00237/juvr00238ps.jpg'),
		proxy('https://awsimgsrc.dmm.com/dig/digital/video/juvr00237/juvr00237ps.jpg?token=x'),
		proxy('https://awsimgsrc.dmm.com/dig/mono/movie/adult/abp00880/abp00880pl.jpg'),
		proxy('https://pics.dmm.co.jp/mono/movie/abp00880/abp00880pl.jpg'),
	])('does not substitute an unverified preview: %s', async (initial) => {
		const view = render(ScreenshotManager, {
			props: { movie: { id: 'JUVR-237', poster_url: initial } as Movie, onUpdate: vi.fn() },
		});
		const image = view.getByAltText('Poster') as HTMLImageElement;
		await fireEvent.error(image);
		expect(image.hidden).toBe(true);
		expect(image.getAttribute('src')).toBe(initial);
	});

	it.each([
		[
			'https://awsimgsrc.dmm.com/dig/digital/video/juvr00237/juvr00237ps.jpg',
			[
				'https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/juvr00237/juvr00237ps.jpg',
				'https://pics.dmm.co.jp/digital/video/juvr00237/juvr00237ps.jpg',
			],
		],
		[
			'https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/juvr00237/juvr00237pl.jpg',
			[
				'https://awsimgsrc.dmm.com/dig/digital/video/juvr00237/juvr00237pl.jpg',
				'https://pics.dmm.co.jp/digital/video/juvr00237/juvr00237pl.jpg',
			],
		],
		[
			'https://pics.dmm.co.jp/digital/video/juvr00237/juvr00237jp-1.jpg',
			[
				'https://awsimgsrc.dmm.com/dig/digital/video/juvr00237/juvr00237jp-1.jpg',
				'https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/juvr00237/juvr00237jp-1.jpg',
			],
		],
		[
			'https://awsimgsrc.dmm.com/dig/mono/movie/118abp880/118abp880pl.jpg',
			[
				'https://awsimgsrc.dmm.co.jp/pics_dig/mono/movie/118abp880/118abp880pl.jpg',
				'https://pics.dmm.co.jp/mono/movie/adult/118abp880/118abp880pl.jpg',
			],
		],
		[
			'https://pics.dmm.co.jp/mono/movie/adult/118abp880/118abp880-1.jpg',
			[
				'https://awsimgsrc.dmm.com/dig/mono/movie/118abp880/118abp880-1.jpg',
				'https://awsimgsrc.dmm.co.jp/pics_dig/mono/movie/118abp880/118abp880-1.jpg',
			],
		],
		[
			'https://awsimgsrc.dmm.com/dig/digital/amateur/oreco183/oreco183jp.jpg',
			[
				'https://awsimgsrc.dmm.co.jp/pics_dig/digital/amateur/oreco183/oreco183jp.jpg',
				'https://pics.dmm.co.jp/digital/amateur/oreco183/oreco183jp.jpg',
			],
		],
	])(
		'retries %s across DMM hosts through the same proxy without editing the movie',
		async (sourceUrl, expectedAlternates) => {
			const initial = proxy(sourceUrl);
			const onUpdate = vi.fn();
			const view = render(ScreenshotManager, {
				props: { movie: { id: 'JUVR-237', poster_url: initial } as Movie, onUpdate },
			});
			const image = view.getByAltText('Poster') as HTMLImageElement;
			expect(image.getAttribute('src')).toBe(initial);

			let lastFallback = '';
			for (const expectedUrl of expectedAlternates) {
				await fireEvent.error(image);
				expect(image.hidden).toBe(false);
				const fallback = new URL(image.src);
				expect(fallback.pathname).toBe('/api/v1/temp/image');
				expect(fallback.searchParams.get('url')).toBe(expectedUrl);
				expect(fallback.searchParams.get('session')).toBe('test');
				lastFallback = fallback.href;
			}

			await fireEvent.error(image);
			expect(image.hidden).toBe(true);
			expect(image.src).toBe(lastFallback);
			expect(onUpdate).not.toHaveBeenCalled();
		},
	);
});

describe('image manager automatic fallback preview', () => {
	it.each(['center', 'fit'])('ignores legacy temporary crop for %s', (mode) => {
		const view = preview(mode);
		expect(view.getByText(/Source preview;/)).toBeTruthy();
		expect(view.getByAltText('Poster').getAttribute('src')).toBe('/source.jpg');
	});
	it('uses cover-only automatic source', () => {
		const view = preview('fit', {
			poster_url: '',
			cover_url: '/cover.jpg',
			should_crop_poster: false,
		});
		expect(view.getByAltText('Poster').getAttribute('src')).toBe('/cover.jpg');
	});
	it('keeps explicit manual preview', () => {
		const view = preview('center', { poster_crop_bounds: geometry, poster_crop_source_full: true });
		expect(view.queryByText(/Source preview;/)).toBeNull();
		expect(view.getByAltText('Poster').getAttribute('src')).toBe('/legacy-auto.jpg');
	});
	it('keeps legacy preview', () => {
		const view = preview('legacy');
		expect(view.queryByText(/Source preview;/)).toBeNull();
		expect(view.getByAltText('Poster').getAttribute('src')).toBe('/legacy-auto.jpg');
	});
});
