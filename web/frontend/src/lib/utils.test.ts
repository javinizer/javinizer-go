import { describe, expect, it } from 'vitest';
import { formatDiffValue, getErrorMessage } from './utils';

describe('getErrorMessage', () => {
	it('returns the message for Error instances', () => {
		expect(getErrorMessage(new Error('boom'), 'fallback')).toBe('boom');
	});

	it('preserves empty Error messages', () => {
		expect(getErrorMessage(new Error(''), 'fallback')).toBe('');
	});

	it('returns the fallback for non-Error values', () => {
		expect(getErrorMessage('string error', 'fallback')).toBe('fallback');
		expect(getErrorMessage(null, 'fallback')).toBe('fallback');
		expect(getErrorMessage(undefined, 'fallback')).toBe('fallback');
		expect(getErrorMessage({ message: 'plain object' }, 'fallback')).toBe('fallback');
	});
});

describe('formatDiffValue', () => {
	it('renders empty values as em dash', () => {
		expect(formatDiffValue(null)).toBe('—');
		expect(formatDiffValue(undefined)).toBe('—');
		expect(formatDiffValue('')).toBe('—');
	});

	it('renders booleans and scalars as strings', () => {
		expect(formatDiffValue(true)).toBe('true');
		expect(formatDiffValue(false)).toBe('false');
		expect(formatDiffValue(0)).toBe('0');
		expect(formatDiffValue(42)).toBe('42');
		expect(formatDiffValue('hello')).toBe('hello');
	});
});
