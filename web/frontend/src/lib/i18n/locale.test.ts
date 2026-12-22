import { describe, it, expect, vi, beforeEach } from 'vitest';
import {
	applyLocale,
	applySavedLocale,
	bootstrapLocale,
	clearMemoryLocaleStorage,
	currentLocaleChoice,
	LOCALE_CHOICE_KEY,
	LOCALE_STORAGE_KEY,
	reconcileWithConfig,
	resolveLocaleTag,
	selectLocale,
	SUPPORTED_LOCALES,
} from './locale';
import type { UIConfig } from '$lib/api/types';

vi.mock('$app/environment', () => ({ browser: true }));

const mockGetLocale = vi.fn();
const mockSetLocale = vi.fn();
const customStrategies = vi.hoisted(
	() =>
		new Map<string, { getLocale: () => string | undefined; setLocale: (locale: string) => void }>(),
);

vi.mock('$lib/paraglide/runtime', () => ({
	baseLocale: 'en',
	locales: ['en', 'en-XA', 'ja', 'zh-Hans', 'zh-Hant'],
	getLocale: (...args: unknown[]) => mockGetLocale(...args),
	setLocale: (...args: unknown[]) => mockSetLocale(...args),
	defineCustomClientStrategy: (
		name: string,
		handler: { getLocale: () => string | undefined; setLocale: (locale: string) => void },
	) => {
		customStrategies.set(name, handler);
	},
}));

const stubLanguages = (langs: string[]) =>
	Object.defineProperty(window.navigator, 'languages', { value: langs, configurable: true });

function resetLocaleEnv(langs: string[] = ['zh-CN']) {
	vi.restoreAllMocks();
	localStorage.clear();
	clearMemoryLocaleStorage();
	mockGetLocale
		.mockReset()
		.mockImplementation(() => localStorage.getItem(LOCALE_STORAGE_KEY) ?? 'en');
	mockSetLocale.mockReset().mockImplementation(async (tag: string) => {
		localStorage.setItem(LOCALE_STORAGE_KEY, tag);
	});
	stubLanguages(langs);
}

describe('resolveLocaleTag', () => {
	it.each([
		['en', 'en'],
		['ja', 'ja'],
		['zh-Hans', 'zh-Hans'],
		['zh-Hant', 'zh-Hant'],
		['JA', 'ja'],
		['JA-JP', 'ja'],
		['zh-hans', 'zh-Hans'],
		['ZH-hans', 'zh-Hans'],
		['zh-HANS', 'zh-Hans'],
		['zh-cn', 'zh-Hans'],
		['zh-CN', 'zh-Hans'],
		['ZH-cn', 'zh-Hans'],
		['zh-tw', 'zh-Hant'],
		['zh-TW', 'zh-Hant'],
		['zh-hk', 'zh-Hant'],
		['zh-Hans-CN', 'zh-Hans'],
		['zh-hans-CN', 'zh-Hans'],
		['zh-Hant-TW', 'zh-Hant'],
		['zh_Hans', 'zh-Hans'],
		['zh_CN', 'zh-Hans'],
		['ja_JP', 'ja'],
		['fr', null],
		['de-DE', null],
		['', null],
	])('resolveLocaleTag(%j) -> %j', (input, expected) => {
		expect(resolveLocaleTag(input)).toBe(expected);
	});

	it('resolves every supported shipped tag to itself', () => {
		for (const locale of SUPPORTED_LOCALES) {
			if (locale.tag !== 'auto') expect(resolveLocaleTag(locale.tag)).toBe(locale.tag);
		}
	});
});

describe('reconcileWithConfig, applyLocale, selectLocale, applySavedLocale, bootstrapLocale', () => {
	beforeEach(() => resetLocaleEnv(['zh-CN']));

	it.each([
		{
			name: 'auto steady state',
			lang: 'auto',
			stored: 'zh-Hans',
			nav: ['zh-CN'],
			want: 'zh-Hans',
			setTo: null,
		},
		{
			name: 'auto unpinned ja steady',
			lang: 'auto',
			stored: null,
			nav: ['ja-JP'],
			fallback: 'ja',
			want: 'ja',
			setTo: null,
		},
		{
			name: 'auto unsupported browser fallback',
			lang: 'auto',
			stored: null,
			nav: ['de-DE'],
			fallback: 'en',
			want: 'en',
			setTo: null,
		},
		{
			name: 'auto stale pin synced to browser',
			lang: 'auto',
			stored: 'ja',
			choice: 'ja',
			nav: ['en-US'],
			want: 'en',
			setTo: 'en',
			wantChoice: 'auto',
		},
		{
			name: 'auto corrects stale cached tag',
			lang: 'auto',
			stored: 'en',
			nav: ['zh-CN'],
			want: 'zh-Hans',
			setTo: 'zh-Hans',
		},
		{
			name: 'explicit config invokes setLocale once',
			lang: 'zh-Hant',
			stored: null,
			nav: ['en-US'],
			want: 'zh-Hant',
			setTo: 'zh-Hant',
		},
	])(
		'reconcileWithConfig: $name',
		async ({ lang, stored, choice, nav, fallback, want, setTo, wantChoice }) => {
			if (stored) localStorage.setItem(LOCALE_STORAGE_KEY, stored);
			if (choice) localStorage.setItem(LOCALE_CHOICE_KEY, choice);
			if (fallback)
				mockGetLocale.mockImplementation(
					() => localStorage.getItem(LOCALE_STORAGE_KEY) ?? fallback,
				);
			stubLanguages(nav);
			expect(await reconcileWithConfig({ language: lang } as UIConfig)).toBe(want);
			if (setTo) expect(mockSetLocale).toHaveBeenCalledWith(setTo);
			else expect(mockSetLocale).not.toHaveBeenCalled();
			if (wantChoice) expect(localStorage.getItem(LOCALE_CHOICE_KEY)).toBe(wantChoice);
			const callsBefore = mockSetLocale.mock.calls.length;
			expect(await reconcileWithConfig({ language: lang } as UIConfig)).toBe(want);
			expect(mockSetLocale).toHaveBeenCalledTimes(callsBefore);
		},
	);

	it('applyLocale skips setLocale when unchanged and delegates when changed', async () => {
		mockGetLocale.mockReturnValue('zh-Hans');
		await applyLocale('zh-Hans');
		expect(mockSetLocale).not.toHaveBeenCalled();
		expect(document.documentElement.lang).toBe('zh-Hans');

		mockGetLocale.mockReturnValue('en');
		await applyLocale('zh-Hans');
		expect(mockSetLocale).toHaveBeenCalledWith('zh-Hans');
	});

	it.each([
		{ pick: 'auto', stored: 'en', setTo: 'zh-Hans', wantChoice: 'auto' },
		{ pick: 'ja', stored: 'en', setTo: 'ja', wantChoice: 'ja' },
		{
			pick: 'zh-Hans',
			stored: 'zh-Hans',
			setTo: null,
			wantChoice: 'zh-Hans',
			wantStored: 'zh-Hans',
		},
		{ pick: 'auto', stored: 'zh-Hans', setTo: null, wantChoice: 'auto' },
		{
			pick: 'ja',
			stored: null,
			nav: ['ja-JP'],
			fallback: 'ja',
			setTo: null,
			wantChoice: 'ja',
			wantStored: 'ja',
		},
		{ pick: 'fr', stored: 'ja', setTo: 'en' },
	])(
		'selectLocale($pick) with stored=$stored',
		async ({ pick, stored, nav, fallback, setTo, wantChoice, wantStored }) => {
			if (stored) localStorage.setItem(LOCALE_STORAGE_KEY, stored);
			if (nav) stubLanguages(nav);
			if (fallback)
				mockGetLocale.mockImplementation(
					() => localStorage.getItem(LOCALE_STORAGE_KEY) ?? fallback,
				);
			await selectLocale(pick);
			if (setTo) expect(mockSetLocale).toHaveBeenCalledWith(setTo);
			else expect(mockSetLocale).not.toHaveBeenCalled();
			if (wantChoice) {
				expect(localStorage.getItem(LOCALE_CHOICE_KEY)).toBe(wantChoice);
				expect(currentLocaleChoice()).toBe(wantChoice);
			}
			if (wantStored) expect(localStorage.getItem(LOCALE_STORAGE_KEY)).toBe(wantStored);
		},
	);

	it.each([
		{ saved: 'ja', stored: 'zh-Hans', setTo: 'ja', wantChoice: 'ja' },
		{ saved: 'auto', stored: 'zh-Hans', setTo: null, wantChoice: 'auto', wantStored: 'zh-Hans' },
		{ saved: 'auto', stored: 'ja', setTo: 'zh-Hans', wantChoice: 'auto' },
		{ saved: 'zh-Hans-CN', stored: 'en', setTo: 'zh-Hans', wantChoice: 'zh-Hans' },
		{
			saved: 'zh-Hans',
			stored: 'zh-Hans',
			setTo: null,
			wantChoice: 'zh-Hans',
			wantStored: 'zh-Hans',
		},
		{ saved: 'pt-BR', stored: 'ja', setTo: 'en', wantChoice: 'en' },
	])(
		'applySavedLocale($saved) with stored=$stored',
		async ({ saved, stored, setTo, wantChoice, wantStored }) => {
			localStorage.setItem(LOCALE_STORAGE_KEY, stored);
			await applySavedLocale(saved);
			if (setTo) expect(mockSetLocale).toHaveBeenCalledWith(setTo);
			else expect(mockSetLocale).not.toHaveBeenCalled();
			expect(localStorage.getItem(LOCALE_CHOICE_KEY)).toBe(wantChoice);
			if (wantStored) expect(localStorage.getItem(LOCALE_STORAGE_KEY)).toBe(wantStored);
		},
	);

	it.each([
		{ stored: 'zh-Hans', choice: 'auto', nav: ['ja-JP'], want: 'ja', setTo: 'ja' },
		{ stored: 'ja', choice: 'ja', nav: ['zh-CN'], want: 'ja', setTo: null },
		{ stored: null, choice: 'ja', nav: ['en-US'], want: 'ja', setTo: 'ja' },
		{ stored: null, choice: null, nav: ['zh-CN'], want: 'zh-Hans', setTo: 'zh-Hans' },
	])(
		'bootstrapLocale(choice=$choice, stored=$stored) -> $want',
		async ({ stored, choice, nav, want, setTo }) => {
			if (stored) localStorage.setItem(LOCALE_STORAGE_KEY, stored);
			if (choice) localStorage.setItem(LOCALE_CHOICE_KEY, choice);
			stubLanguages(nav);
			expect(await bootstrapLocale()).toBe(want);
			if (setTo) expect(mockSetLocale).toHaveBeenCalledWith(setTo);
			else expect(mockSetLocale).not.toHaveBeenCalled();
		},
	);

	it.each([
		[null, 'auto'],
		['ja', 'ja'],
		['auto', 'auto'],
		['klingon', 'auto'],
	])('currentLocaleChoice with stored=%j -> %j', (choice, want) => {
		if (choice) localStorage.setItem(LOCALE_CHOICE_KEY, choice);
		localStorage.setItem(LOCALE_STORAGE_KEY, 'zh-Hans');
		expect(currentLocaleChoice()).toBe(want);
	});
});

describe('custom-localStorage strategy and denied storage resilience', () => {
	function denyLocalStorage() {
		for (const fn of ['getItem', 'setItem', 'removeItem'] as const) {
			vi.spyOn(Storage.prototype, fn).mockImplementation(() => {
				throw new Error('storage denied');
			});
		}
	}

	beforeEach(() => {
		resetLocaleEnv(['ja-JP']);
		mockGetLocale.mockReturnValue('en');
		mockSetLocale.mockResolvedValue(undefined);
	});

	it('validates stored tags and tolerates denied storage without reload loops', async () => {
		const strategy = customStrategies.get('custom-localStorage')!;
		expect(strategy).toBeDefined();
		localStorage.setItem(LOCALE_STORAGE_KEY, 'ja');
		expect(strategy.getLocale()).toBe('ja');
		localStorage.setItem(LOCALE_STORAGE_KEY, 'fr');
		expect(strategy.getLocale()).toBeUndefined();
		strategy.setLocale('zh-Hans');
		expect(localStorage.getItem(LOCALE_STORAGE_KEY)).toBe('zh-Hans');

		denyLocalStorage();
		expect(strategy.getLocale()).toBeUndefined();
		expect(() => strategy.setLocale('ja')).not.toThrow();
		expect(currentLocaleChoice()).toBe('auto');

		await expect(bootstrapLocale()).resolves.toBe('ja');
		expect(mockSetLocale).toHaveBeenLastCalledWith('ja', { reload: false });
		mockSetLocale.mockClear();
		await expect(reconcileWithConfig({ language: 'zh-Hans' } as UIConfig)).resolves.toBe('zh-Hans');
		expect(mockSetLocale).toHaveBeenLastCalledWith('zh-Hans', { reload: false });
		mockSetLocale.mockClear();
		await expect(selectLocale('zh-Hant')).resolves.toBeUndefined();
		expect(mockSetLocale).toHaveBeenLastCalledWith('zh-Hant', { reload: false });
		mockSetLocale.mockClear();
		await expect(applySavedLocale('ja')).resolves.toBeUndefined();
		expect(mockSetLocale).toHaveBeenLastCalledWith('ja', { reload: false });
	});
});
