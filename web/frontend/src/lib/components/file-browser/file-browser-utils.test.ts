import { describe, expect, it } from 'vitest';
import type { FileInfo } from '$lib/api/types';
import {
	ancestorDirsOf,
	ariaChecked,
	baseName,
	breadcrumbsFor,
	dirName,
	isInsideFolder,
	fileKind,
	hasThumbnail,
	isImageFile,
	isVideoFile,
	sortForColumn,
	thumbnailBucket,
} from './file-browser-utils';

const file = (name: string, is_dir = false): FileInfo => ({
	name,
	path: `/lib/${name}`,
	is_dir,
	size: 1,
	mod_time: '2024-01-01T00:00:00Z',
});

describe('breadcrumbsFor', () => {
	it.each([
		['', []],
		['/', [['/', '/']]],
		[
			'/media/jav',
			[
				['/', '/'],
				['media', '/media'],
				['jav', '/media/jav'],
			],
		],
		[
			'C:\\Videos\\New',
			[
				['C:', 'C:\\'],
				['Videos', 'C:\\Videos'],
				['New', 'C:\\Videos\\New'],
			],
		],
		[
			'\\\\nas\\share\\jav',
			[
				['\\\\nas\\share', '\\\\nas\\share'],
				['jav', '\\\\nas\\share\\jav'],
			],
		],
	])('splits %j into clickable segments', (path, expected) => {
		expect(breadcrumbsFor(path).map((c) => [c.label, c.path])).toEqual(expected);
	});

	it('marks only the first segment as the root', () => {
		expect(breadcrumbsFor('/a/b').map((c) => c.root)).toEqual([true, false, false]);
	});
});

describe('file type helpers', () => {
	it('recognises videos and images case-insensitively', () => {
		expect(isVideoFile('A.MKV')).toBe(true);
		expect(isVideoFile('notes.txt')).toBe(false);
		expect(isImageFile('poster.JPG')).toBe(true);
		expect(isImageFile('.webp')).toBe(false);
	});

	it('only requests thumbnails for previewable files', () => {
		expect(hasThumbnail(file('a.mp4'))).toBe(true);
		expect(hasThumbnail(file('fanart.png'))).toBe(true);
		expect(hasThumbnail(file('movie.nfo'))).toBe(false);
		expect(hasThumbnail(file('posters.jpg', true))).toBe(false);
	});

	it('describes the kind of each entry', () => {
		expect(fileKind(file('x', true))).toBe('Folder');
		expect(fileKind(file('a.mp4'))).toBe('Video');
		expect(fileKind(file('a.nfo'))).toBe('NFO');
		expect(fileKind(file('README'))).toBe('File');
	});
});

describe('thumbnailBucket', () => {
	it.each([
		[96, 1, 128],
		[144, 1, 256],
		[144, 2, 384],
		[240, 2, 512],
		[240, 3, 512],
	])('requests %ipx tiles at DPR %i as %i', (px, dpr, expected) => {
		expect(thumbnailBucket(px, dpr)).toBe(expected);
	});
});

describe('sortForColumn', () => {
	it('puts folders first and sorts names naturally', () => {
		const sorted = sortForColumn([
			file('b10.mp4'),
			file('z', true),
			file('b2.mp4'),
			file('a', true),
		]);
		expect(sorted.map((f) => f.name)).toEqual(['a', 'z', 'b2.mp4', 'b10.mp4']);
	});
});

describe('path helpers', () => {
	it.each([
		['/lib/a/x.mp4', '/lib/a', true],
		['/lib/a/deep/x.mp4', '/lib/a', true],
		['/lib/ab/x.mp4', '/lib/a', false],
		['/lib/a', '/lib/a', false],
		['/x.mp4', '/', true],
		['C:\\Videos\\a.mp4', 'C:\\Videos', true],
		['C:\\Videos\\a.mp4', 'C:\\', true],
		['/lib/a/x.mp4', '', false],
	])('isInsideFolder(%j, %j) is %s', (path, folder, expected) => {
		expect(isInsideFolder(path, folder)).toBe(expected);
	});

	it.each([
		['/lib/a/x.mp4', '/lib/a', 'x.mp4'],
		['/x.mp4', '/', 'x.mp4'],
		['C:\\a.mp4', 'C:\\', 'a.mp4'],
		['\\\\nas\\share\\a.mp4', '\\\\nas\\share', 'a.mp4'],
		['a.mp4', '', 'a.mp4'],
	])('splits %j into %j and %j', (path, dir, base) => {
		expect(dirName(path)).toBe(dir);
		expect(baseName(path)).toBe(base);
	});

	it('names folders by their last segment', () => {
		expect(baseName('/lib/a/')).toBe('a');
		expect(baseName('/')).toBe('/');
	});

	it('maps selection states to aria-checked', () => {
		expect([
			ariaChecked('all'),
			ariaChecked('none'),
			ariaChecked('partial'),
			ariaChecked('loading'),
		]).toEqual(['true', 'false', 'mixed', 'mixed']);
	});
});

describe('ancestorDirsOf', () => {
	const paths = [
		'/a/b/c.mp4',
		'/c.mp4',
		'C:\\Videos\\a.mp4',
		'C:/Videos/a.mp4',
		'\\\\server\\share\\x.mp4',
		'rel/x.mp4',
		'D:\\x.mp4',
	];

	it.each(paths)('lists exactly the folders isInsideFolder accepts for %s', (path) => {
		const dirs = new Set(ancestorDirsOf(path));
		const candidates = new Set(['', '/', '\\', 'C:', 'C:\\', 'D:\\']);
		for (let i = 0; i <= path.length; i++) candidates.add(path.slice(0, i));
		for (const folder of candidates)
			expect(dirs.has(folder), folder).toBe(isInsideFolder(path, folder));
	});
});
