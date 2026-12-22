import { browser } from '$app/environment';
import { getLocale } from '$lib/paraglide/runtime';

function activeLocale(): string {
	if (!browser) return 'en';
	return getLocale() ?? 'en';
}

function toDate(input: Date | string | number): Date | null {
	if (input instanceof Date) return Number.isNaN(input.getTime()) ? null : input;
	if (typeof input === 'number' || typeof input === 'string') {
		const d = new Date(input);
		return Number.isNaN(d.getTime()) ? null : d;
	}
	return null;
}

export function formatDate(
	input: Date | string | number,
	options?: Intl.DateTimeFormatOptions,
): string {
	const date = toDate(input);
	if (!date) return '';
	const opts = options ?? { dateStyle: 'medium' };
	try {
		return new Intl.DateTimeFormat(activeLocale(), opts).format(date);
	} catch {
		return new Intl.DateTimeFormat('en', opts).format(date);
	}
}

export function formatDateTime(
	input: Date | string | number,
	options?: Intl.DateTimeFormatOptions,
): string {
	return formatDate(input, options ?? { dateStyle: 'medium', timeStyle: 'short' });
}

export function formatNumber(value: number, options?: Intl.NumberFormatOptions): string {
	try {
		return new Intl.NumberFormat(activeLocale(), options).format(value);
	} catch {
		return new Intl.NumberFormat('en', options).format(value);
	}
}

export function formatRelativeTime(input: Date | string | number): string {
	const date = toDate(input);
	if (!date) return '';
	const seconds = Math.round((date.getTime() - Date.now()) / 1000);
	const abs = Math.abs(seconds);
	const units: Array<{ unit: Intl.RelativeTimeFormatUnit; limit: number; divisor: number }> = [
		{ unit: 'second', limit: 60, divisor: 1 },
		{ unit: 'minute', limit: 3600, divisor: 60 },
		{ unit: 'hour', limit: 86400, divisor: 3600 },
		{ unit: 'day', limit: 2592000, divisor: 86400 },
		{ unit: 'month', limit: 31536000, divisor: 2592000 },
		{ unit: 'year', limit: Infinity, divisor: 31536000 },
	];
	const { unit, divisor } = units.find((u) => abs < u.limit)!;
	const value = Math.round(seconds / divisor);
	try {
		return new Intl.RelativeTimeFormat(activeLocale(), { numeric: 'auto' }).format(value, unit);
	} catch {
		return new Intl.RelativeTimeFormat('en', { numeric: 'auto' }).format(value, unit);
	}
}
