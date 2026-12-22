import { describe, it, expect } from 'vitest';
import { computeCropPreview, resolveDetailArrowNavDelta, resolvePosterUrl } from './review-utils';
import type { PosterCropBox, PosterPreviewOverride } from './review-utils';

const box = (width: number, height: number): PosterCropBox => ({ x: 0, y: 0, width, height });

describe('computeCropPreview', () => {
	it.each([
		['null box', null, 0, { outputWidth: 0, outputHeight: 0, ratioLabel: '', willResize: false }],
		[
			'max height 0 preserves resolution',
			box(1032, 1468),
			0,
			{ outputWidth: 1032, outputHeight: 1468, ratioLabel: '0.703:1', willResize: false },
		],
		[
			'simplifies 2:3 ratio',
			box(800, 1200),
			0,
			{ outputWidth: 800, outputHeight: 1200, ratioLabel: '2:3', willResize: false },
		],
		[
			'downscales preserving aspect ratio',
			box(1032, 1468),
			500,
			{ outputWidth: 351, outputHeight: 500, willResize: true },
		],
		['equals cap', box(800, 500), 500, { outputWidth: 800, outputHeight: 500, willResize: false }],
		['below cap', box(400, 600), 1000, { outputWidth: 400, outputHeight: 600, willResize: false }],
		[
			'decimal ratio',
			box(472, 600),
			0,
			{ outputWidth: 472, outputHeight: 600, ratioLabel: '0.787:1', willResize: false },
		],
		['cap at 1', box(200, 300), 1, { outputWidth: 1, outputHeight: 1, willResize: true }],
	])('%s', (_name, crop, maxHeight, expected) => {
		expect(computeCropPreview(crop, maxHeight)).toMatchObject(expected);
	});
});

describe('resolvePosterUrl', () => {
	const filePath = '/path/to/GOOD-001.mp4';
	const noSession = () => null;
	const withSession = () => 'sid-abc';
	const ov = (entries: [string, PosterPreviewOverride][] = []) => new Map(entries);
	const apiPoster = '/api/v1/temp/posters/job-1/GOOD-001.jpg?v=1';

	it.each([
		['empty movie', {}, ov(), noSession, undefined],
		[
			'prefers cropped_poster_url',
			{ poster_url: 'https://dmm/poster.jpg', cropped_poster_url: apiPoster },
			ov(),
			noSession,
			apiPoster,
		],
		[
			'falls back to poster_url',
			{ poster_url: 'https://dmm/poster.jpg' },
			ov(),
			noSession,
			'https://dmm/poster.jpg',
		],
		[
			'appends &session= when query exists',
			{ cropped_poster_url: apiPoster },
			ov(),
			withSession,
			`${apiPoster}&session=sid-abc`,
		],
		[
			'skips session for external URL',
			{ poster_url: 'https://dmm/poster.jpg' },
			ov(),
			withSession,
			'https://dmm/poster.jpg',
		],
		[
			'override appends v= param',
			{ poster_url: 'https://dmm/original.jpg' },
			ov([[filePath, { url: 'https://dmm/edited.jpg', version: 3 }]]),
			noSession,
			'https://dmm/edited.jpg?v=3',
		],
		[
			'override keeps existing v= param',
			{ poster_url: 'https://dmm/original.jpg' },
			ov([[filePath, { url: 'https://dmm/edited.jpg?v=2', version: 3 }]]),
			noSession,
			'https://dmm/edited.jpg?v=2',
		],
		[
			'override /api/v1/ appends v= and session',
			{ poster_url: 'https://dmm/original.jpg' },
			ov([[filePath, { url: '/api/v1/temp/posters/job-1/GOOD-001.jpg', version: 3 }]]),
			withSession,
			'/api/v1/temp/posters/job-1/GOOD-001.jpg?v=3&session=sid-abc',
		],
	])('%s', (_name, movie, overrides, getSession, want) => {
		const resolved = resolvePosterUrl(movie, filePath, overrides, getSession);
		expect(resolved).toBe(want);
		if (want) expect((resolved?.match(/\?/g) ?? []).length).toBeLessThanOrEqual(1);
	});
});

describe('resolveDetailArrowNavDelta', () => {
	function keyEvent(key: string, init: KeyboardEventInit = {}, target?: EventTarget) {
		const event = new KeyboardEvent('keydown', { key, cancelable: true, ...init });
		if (target) Object.defineProperty(event, 'target', { value: target });
		return event;
	}

	it.each([
		['ArrowLeft', {}, -1],
		['ArrowRight', {}, 1],
		['ArrowUp', {}, 0],
		['ArrowLeft', { metaKey: true }, 0],
		['ArrowLeft', { ctrlKey: true }, 0],
		['ArrowLeft', { altKey: true }, 0],
		['ArrowLeft', { shiftKey: true }, 0],
	])('%s %j -> %d', (key, init, want) => {
		expect(resolveDetailArrowNavDelta(keyEvent(key, init, document.body))).toBe(want);
	});

	it('ignores defaultPrevented and events inside editable controls', () => {
		const prevented = keyEvent('ArrowRight', {}, document.body);
		prevented.preventDefault();
		expect(resolveDetailArrowNavDelta(prevented)).toBe(0);
		for (const tag of ['input', 'textarea', 'select']) {
			expect(
				resolveDetailArrowNavDelta(keyEvent('ArrowRight', {}, document.createElement(tag))),
			).toBe(0);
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
