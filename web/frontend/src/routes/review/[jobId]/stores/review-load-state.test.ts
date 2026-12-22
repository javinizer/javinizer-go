import { describe, expect, it, vi, afterEach } from 'vitest';
import {
	deriveReviewLoadPhase,
	isAbortError,
	validateReviewJobResponse,
} from './review-load-state';
import { getReviewDetailTimeoutMs, REVIEW_DETAIL_TIMEOUT_MS } from '../review-config';
import type { BatchJobResponse } from '$lib/api/types';

describe('review-load-state', () => {
	it('validates response and recognizes abort errors', () => {
		expect(() => validateReviewJobResponse(undefined, 'job-1')).toThrow(
			'Review job response was empty or for a different job',
		);
		expect(() => validateReviewJobResponse({ id: 'job-2' } as BatchJobResponse, 'job-1')).toThrow();
		expect(isAbortError(new DOMException('aborted', 'AbortError'))).toBe(true);
		expect(isAbortError(new Error('network failed'))).toBe(false);
	});

	it.each([
		[{ hasUsableJob: false, isPending: true, isFetching: true, hasError: false }, 'loading'],
		[{ hasUsableJob: false, isPending: false, isFetching: true, hasError: true }, 'loading'],
		[{ hasUsableJob: false, isPending: false, isFetching: false, hasError: true }, 'error'],
		[{ hasUsableJob: true, isPending: false, isFetching: true, hasError: true }, 'refresh-error'],
		[{ hasUsableJob: true, isPending: false, isFetching: false, hasError: true }, 'refresh-error'],
		[{ hasUsableJob: true, isPending: false, isFetching: false, hasError: false }, 'ready'],
	] as const)('deriveReviewLoadPhase(%j) -> %s', (input, want) => {
		expect(deriveReviewLoadPhase(input)).toBe(want);
	});
});

describe('getReviewDetailTimeoutMs', () => {
	afterEach(() => vi.unstubAllEnvs());

	it.each([
		[false, '5', REVIEW_DETAIL_TIMEOUT_MS],
		[true, '50', 50],
		[true, '0', REVIEW_DETAIL_TIMEOUT_MS],
		[true, '50.5', REVIEW_DETAIL_TIMEOUT_MS],
	])('DEV=%s value=%j -> %d', (dev, value, want) => {
		vi.stubEnv('DEV', dev);
		vi.stubEnv('VITE_REVIEW_DETAIL_TIMEOUT_MS', value);
		expect(getReviewDetailTimeoutMs()).toBe(want);
	});
});
