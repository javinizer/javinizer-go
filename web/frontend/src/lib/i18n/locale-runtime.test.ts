import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { getLocale, setLocale } from '$lib/paraglide/runtime';
import * as m from '$lib/paraglide/messages';
import {
	bootstrapLocale,
	clearMemoryLocaleStorage,
	currentLocaleChoice,
	onLocaleChange,
	reconcileWithConfig,
	selectLocale,
} from './locale';
import type { UIConfig } from '$lib/api/types';

vi.mock('$app/environment', () => ({ browser: true }));

describe('real Paraglide runtime locale retention when localStorage is denied', () => {
	function denyLocalStorage() {
		vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
			throw new Error('storage denied');
		});
		vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
			throw new Error('storage denied');
		});
		vi.spyOn(Storage.prototype, 'removeItem').mockImplementation(() => {
			throw new Error('storage denied');
		});
	}

	beforeEach(async () => {
		vi.restoreAllMocks();
		localStorage.clear();
		clearMemoryLocaleStorage();
		Object.defineProperty(window.navigator, 'languages', {
			value: ['en-US'],
			configurable: true,
		});
		await setLocale('en', { reload: false });
	});

	afterEach(async () => {
		vi.restoreAllMocks();
		clearMemoryLocaleStorage();
		localStorage.clear();
		await setLocale('en', { reload: false });
	});

	it('retains explicit locale updates in memory and translates messages when storage throws', async () => {
		const englishLabel = m.auth_login_required();
		const notified = vi.fn();
		const unsubscribe = onLocaleChange(notified);

		try {
			denyLocalStorage();

			await selectLocale('ja');
			expect(getLocale()).toBe('ja');
			expect(currentLocaleChoice()).toBe('ja');
			expect(m.auth_login_required()).not.toBe(englishLabel);
			expect(notified).toHaveBeenCalledTimes(1);

			await reconcileWithConfig({ language: 'zh-Hant' } as UIConfig);
			expect(getLocale()).toBe('zh-Hant');
			expect(currentLocaleChoice()).toBe('zh-Hant');
			expect(notified).toHaveBeenCalledTimes(2);
		} finally {
			unsubscribe();
		}
	});

	it('bootstraps zh-CN browser to zh-Hans in memory when localStorage is denied', async () => {
		Object.defineProperty(window.navigator, 'languages', {
			value: ['zh-CN'],
			configurable: true,
		});
		denyLocalStorage();

		const effective = await bootstrapLocale();
		expect(effective).toBe('zh-Hans');
		expect(getLocale()).toBe('zh-Hans');
		expect(document.documentElement.lang).toBe('zh-Hans');
	});

	it('prefers the in-memory fallback when localStorage reads succeed but writes fail', async () => {
		localStorage.setItem('javinizer-locale', 'en');
		localStorage.setItem('javinizer-locale-choice', 'auto');
		const englishLabel = m.auth_login_required();

		vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
			throw new Error('QuotaExceededError');
		});

		await selectLocale('ja');
		expect(getLocale()).toBe('ja');
		expect(currentLocaleChoice()).toBe('ja');
		expect(m.auth_login_required()).not.toBe(englishLabel);
		expect(document.documentElement.lang).toBe('ja');
	});
});
