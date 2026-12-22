import { describe, it, expect } from 'vitest';
import { splitPath, buildPathUp, isRootPath, pathSeparator } from './path';

describe('path helpers', () => {
	it.each([
		['/media/videos', ['media', 'videos']],
		['X:\\Videos\\Anime', ['X:', 'Videos', 'Anime']],
		['C:\\', ['C:']],
		['/', []],
		['', []],
		['C:\\Users/josep\\Videos', ['C:', 'Users', 'josep', 'Videos']],
	])('splitPath(%j) -> %j', (input, want) => {
		expect(splitPath(input)).toEqual(want);
	});

	it.each([
		['X:\\Videos', 'X:\\', 'X:\\'],
		['/media/videos', '/media', '/media'],
		['/media/videos', undefined, '/media'],
		['/media', undefined, '/'],
		['X:\\Videos\\Anime', undefined, 'X:\\Videos'],
		['X:\\Videos', undefined, 'X:\\'],
		['C:\\', undefined, 'C:\\'],
		['C:\\Users\\josep\\Videos', undefined, 'C:\\Users\\josep'],
		['C:\\Users', undefined, 'C:\\'],
	])('buildPathUp(%j, %j) -> %j', (input, serverParent, want) => {
		expect(buildPathUp(input, serverParent)).toBe(want);
	});

	it.each([
		['C:\\Users\\foo', '\\'],
		['C:/Users/foo', '\\'],
		['D:\\Movies', '\\'],
		['\\\\server\\share\\path', '\\'],
		['//server/share/path', '\\'],
		['/Users/foo', '/'],
		['/media/x', '/'],
		['relative/path', '/'],
		[undefined, '/'],
		['', '/'],
	])('pathSeparator(%j) -> %j', (input, want) => {
		expect(pathSeparator(input)).toBe(want);
	});

	it.each([
		['/', true],
		['C:\\', true],
		['X:', true],
		['d:\\', true],
		['/media', false],
		['C:\\Users', false],
		['', true],
		['X:\\Videos', false],
	])('isRootPath(%j) -> %s', (input, want) => {
		expect(isRootPath(input)).toBe(want);
	});
});
