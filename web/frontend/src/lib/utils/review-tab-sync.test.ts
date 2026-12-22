import { describe, it, expect } from 'vitest';
import { shouldSyncTab, buildTabUrl } from './review-tab-sync';

describe('review-tab-sync', () => {
	it.each([
		[null, 'movies', false],
		['failed', 'movies', true],
		['garbage', 'movies', true],
		['failed', 'failed', false],
		[null, 'failed', true],
		['movies', 'failed', true],
	] as const)('shouldSyncTab(%j, %j) -> %s', (param, tab, want) => {
		expect(shouldSyncTab(param, tab)).toBe(want);
	});

	it.each([
		['http://localhost/review/job-123', 'movies', 'http://localhost/review/job-123'],
		['http://localhost/review/job-123', 'failed', 'http://localhost/review/job-123?tab=failed'],
		[
			'http://localhost/review/job-123?tab=movies',
			'failed',
			'http://localhost/review/job-123?tab=failed',
		],
		[
			'http://localhost/review/job-123?foo=bar&baz=qux',
			'failed',
			'http://localhost/review/job-123?foo=bar&baz=qux&tab=failed',
		],
	] as const)('buildTabUrl(%s, %s) -> %s', (input, tab, want) => {
		const url = new URL(input);
		const original = url.toString();
		expect(buildTabUrl(url, tab).toString()).toBe(want);
		expect(url.toString()).toBe(original);
	});
});
