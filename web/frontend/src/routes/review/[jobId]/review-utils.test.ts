import { describe, it, expect } from 'vitest';
import { computeCropPreview, resolveDetailArrowNavDelta, resolvePosterUrl } from './review-utils';
import type { PosterCropBox, PosterPreviewOverride } from './review-utils';

function box(width: number, height: number): PosterCropBox {
	return { x: 0, y: 0, width, height };
}

describe('computeCropPreview', () => {
	it('returns empty output when crop box is null', () => {
		expect(computeCropPreview(null, 0)).toEqual({
			outputWidth: 0,
			outputHeight: 0,
			ratioLabel: '',
			willResize: false,
		});
	});

	it('preserves source resolution when max height is 0 (no cap)', () => {
		const result = computeCropPreview(box(1032, 1468), 0);
		expect(result.outputWidth).toBe(1032);
		expect(result.outputHeight).toBe(1468);
		expect(result.willResize).toBe(false);
		expect(result.ratioLabel).toBe('0.703:1');
	});

	it('simplifies 2:3 aspect ratio label', () => {
		const result = computeCropPreview(box(800, 1200), 0);
		expect(result.outputWidth).toBe(800);
		expect(result.outputHeight).toBe(1200);
		expect(result.willResize).toBe(false);
		expect(result.ratioLabel).toBe('2:3');
	});

	it('downscales preserving aspect ratio when source exceeds cap', () => {
		const result = computeCropPreview(box(1032, 1468), 500);
		expect(result.outputWidth).toBe(351);
		expect(result.outputHeight).toBe(500);
		expect(result.willResize).toBe(true);
	});

	it('does not downscale when source equals the cap', () => {
		const result = computeCropPreview(box(800, 500), 500);
		expect(result.outputWidth).toBe(800);
		expect(result.outputHeight).toBe(500);
		expect(result.willResize).toBe(false);
	});

	it('does not downscale when source is below the cap', () => {
		const result = computeCropPreview(box(400, 600), 1000);
		expect(result.outputWidth).toBe(400);
		expect(result.outputHeight).toBe(600);
		expect(result.willResize).toBe(false);
	});

	it('uses decimal ratio when integers do not simplify small', () => {
		const result = computeCropPreview(box(472, 600), 0);
		expect(result.outputWidth).toBe(472);
		expect(result.outputHeight).toBe(600);
		expect(result.willResize).toBe(false);
		expect(result.ratioLabel).toBe('0.787:1');
	});

	it('caps at 1 produce minimal output', () => {
		const result = computeCropPreview(box(200, 300), 1);
		expect(result.outputHeight).toBe(1);
		expect(result.outputWidth).toBe(1);
		expect(result.willResize).toBe(true);
	});
});

describe('resolvePosterUrl', () => {
	const filePath = '/path/to/GOOD-001.mp4';
	const noSession = () => null;
	const withSession = () => 'sid-abc';

	function overrides(
		entries: [string, PosterPreviewOverride][] = [],
	): Map<string, PosterPreviewOverride> {
		return new Map(entries);
	}

	it('returns undefined when no override, cropped_poster_url, or poster_url is set', () => {
		expect(resolvePosterUrl({}, filePath, overrides(), noSession)).toBeUndefined();
	});

	it('prefers cropped_poster_url over poster_url', () => {
		const movie = {
			poster_url: 'https://dmm/poster.jpg',
			cropped_poster_url: '/api/v1/temp/posters/job-1/GOOD-001.jpg?v=1',
		};
		expect(resolvePosterUrl(movie, filePath, overrides(), noSession)).toBe(
			'/api/v1/temp/posters/job-1/GOOD-001.jpg?v=1',
		);
	});

	it('falls back to poster_url when cropped_poster_url is empty', () => {
		const movie = { poster_url: 'https://dmm/poster.jpg' };
		expect(resolvePosterUrl(movie, filePath, overrides(), noSession)).toBe(
			'https://dmm/poster.jpg',
		);
	});

	it('appends session query param to /api/v1/ URLs when a session ID is present (desktop WKWebView auth)', () => {
		const movie = { cropped_poster_url: '/api/v1/temp/posters/job-1/GOOD-001.jpg?v=1' };
		const resolved = resolvePosterUrl(movie, filePath, overrides(), withSession);
		expect(resolved).toContain('session=sid-abc');
		expect((resolved?.match(/\?/g) ?? []).length).toBe(1);
	});

	it('uses & (not ?) when appending session to a URL that already has a query string', () => {
		const movie = { cropped_poster_url: '/api/v1/temp/posters/job-1/GOOD-001.jpg?v=1' };
		const resolved = resolvePosterUrl(movie, filePath, overrides(), withSession);
		expect(resolved).toBe('/api/v1/temp/posters/job-1/GOOD-001.jpg?v=1&session=sid-abc');
	});

	it('does not append session to external (non-/api/v1/) URLs', () => {
		const movie = { poster_url: 'https://dmm/poster.jpg' };
		const resolved = resolvePosterUrl(movie, filePath, overrides(), withSession);
		expect(resolved).toBe('https://dmm/poster.jpg');
		expect(resolved).not.toContain('session=');
	});

	it('does not append session when no session ID is available (non-desktop / browser context)', () => {
		const movie = { cropped_poster_url: '/api/v1/temp/posters/job-1/GOOD-001.jpg?v=1' };
		const resolved = resolvePosterUrl(movie, filePath, overrides(), noSession);
		expect(resolved).toBe('/api/v1/temp/posters/job-1/GOOD-001.jpg?v=1');
		expect(resolved).not.toContain('session=');
	});

	it('uses the override URL when present, with a cache-busting v= param', () => {
		const movie = { poster_url: 'https://dmm/original.jpg' };
		const ov = overrides([[filePath, { url: 'https://dmm/edited.jpg', version: 3 }]]);
		expect(resolvePosterUrl(movie, filePath, ov, noSession)).toBe('https://dmm/edited.jpg?v=3');
	});

	it('does not double-append v= when the override URL already has a v= param', () => {
		const movie = { poster_url: 'https://dmm/original.jpg' };
		const ov = overrides([[filePath, { url: 'https://dmm/edited.jpg?v=2', version: 3 }]]);
		expect(resolvePosterUrl(movie, filePath, ov, noSession)).toBe('https://dmm/edited.jpg?v=2');
	});

	it('appends session to an override /api/v1/ URL using the correct separator', () => {
		const movie = { poster_url: 'https://dmm/original.jpg' };
		const ov = overrides([
			[filePath, { url: '/api/v1/temp/posters/job-1/GOOD-001.jpg', version: 3 }],
		]);
		const resolved = resolvePosterUrl(movie, filePath, ov, withSession);
		expect(resolved).toBe('/api/v1/temp/posters/job-1/GOOD-001.jpg?v=3&session=sid-abc');
		expect((resolved?.match(/\?/g) ?? []).length).toBe(1);
	});
});

describe('resolveDetailArrowNavDelta', () => {
	function keyEvent(
		key: string,
		init: KeyboardEventInit = {},
		target?: EventTarget,
	): KeyboardEvent {
		const event = new KeyboardEvent('keydown', { key, cancelable: true, ...init });
		if (target) {
			Object.defineProperty(event, 'target', { value: target });
		}
		return event;
	}

	it('maps ArrowLeft to -1 and ArrowRight to +1', () => {
		expect(resolveDetailArrowNavDelta(keyEvent('ArrowLeft', {}, document.body))).toBe(-1);
		expect(resolveDetailArrowNavDelta(keyEvent('ArrowRight', {}, document.body))).toBe(1);
		expect(resolveDetailArrowNavDelta(keyEvent('ArrowUp', {}, document.body))).toBe(0);
	});

	it('ignores defaultPrevented and modifier-key chords', () => {
		const prevented = keyEvent('ArrowRight', {}, document.body);
		prevented.preventDefault();
		expect(resolveDetailArrowNavDelta(prevented)).toBe(0);
		expect(resolveDetailArrowNavDelta(keyEvent('ArrowLeft', { metaKey: true }))).toBe(0);
		expect(resolveDetailArrowNavDelta(keyEvent('ArrowLeft', { ctrlKey: true }))).toBe(0);
		expect(resolveDetailArrowNavDelta(keyEvent('ArrowLeft', { altKey: true }))).toBe(0);
		expect(resolveDetailArrowNavDelta(keyEvent('ArrowLeft', { shiftKey: true }))).toBe(0);
	});

	it('ignores events originating inside editable controls', () => {
		for (const tag of ['input', 'textarea', 'select']) {
			const el = document.createElement(tag);
			expect(resolveDetailArrowNavDelta(keyEvent('ArrowRight', {}, el))).toBe(0);
		}
		const editable = document.createElement('div');
		editable.setAttribute('contenteditable', 'true');
		const inner = document.createElement('span');
		editable.appendChild(inner);
		expect(resolveDetailArrowNavDelta(keyEvent('ArrowLeft', {}, inner))).toBe(0);

		const combobox = document.createElement('div');
		combobox.setAttribute('role', 'combobox');
		expect(resolveDetailArrowNavDelta(keyEvent('ArrowRight', {}, combobox))).toBe(0);
	});
});
