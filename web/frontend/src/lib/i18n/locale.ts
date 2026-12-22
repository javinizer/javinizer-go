import { browser } from '$app/environment';
import {
	baseLocale,
	defineCustomClientStrategy,
	getLocale,
	locales,
	setLocale,
} from '$lib/paraglide/runtime';
import type { UIConfig } from '$lib/api/types';

export const LOCALE_STORAGE_KEY = 'javinizer-locale';

export const LOCALE_CHOICE_KEY = 'javinizer-locale-choice';

const memoryStorage = new Map<string, string>();
const localeChangeListeners = new Set<() => void>();

export function onLocaleChange(listener: () => void): () => void {
	localeChangeListeners.add(listener);
	return () => {
		localeChangeListeners.delete(listener);
	};
}

export function clearMemoryLocaleStorage(): void {
	memoryStorage.clear();
}

function notifyLocaleChange(): void {
	for (const listener of localeChangeListeners) {
		listener();
	}
}

function readStorage(key: string): string | null {
	if (memoryStorage.has(key)) {
		return memoryStorage.get(key) ?? null;
	}
	try {
		return localStorage.getItem(key);
	} catch {
		return null;
	}
}

function writeStorage(key: string, value: string): boolean {
	try {
		localStorage.setItem(key, value);
		memoryStorage.delete(key);
		return true;
	} catch {
		memoryStorage.set(key, value);
		return false;
	}
}

function canPersistLocale(): boolean {
	try {
		const probeKey = '__javinizer_locale_storage_probe__';
		localStorage.setItem(probeKey, '1');
		localStorage.removeItem(probeKey);
		return true;
	} catch {
		return false;
	}
}

async function applyParaglideLocale(resolved: string, persisted?: boolean): Promise<void> {
	if (persisted === false || (persisted === undefined && !canPersistLocale())) {
		await setLocale(resolved as (typeof locales)[number], { reload: false });
		document.documentElement.lang = resolved;
		document.documentElement.dir = localeDir(resolved);
		notifyLocaleChange();
		return;
	}
	await setLocale(resolved as (typeof locales)[number]);
}

export function currentLocaleChoice(): string {
	if (!browser) return 'auto';
	const choice = readStorage(LOCALE_CHOICE_KEY);
	if (choice === 'auto' || (choice !== null && isSupported(choice))) return choice;
	return 'auto';
}

export interface SupportedLocale {
	tag: string;
	selfName: string;
	dir: 'ltr' | 'rtl';
}

export const SUPPORTED_LOCALES: SupportedLocale[] = [
	{ tag: 'auto', selfName: 'Automatic (browser)', dir: 'ltr' },
	{ tag: 'en', selfName: 'English', dir: 'ltr' },
	{ tag: 'ja', selfName: '日本語', dir: 'ltr' },
	{ tag: 'zh-Hans', selfName: '简体中文', dir: 'ltr' },
	{ tag: 'zh-Hant', selfName: '繁體中文', dir: 'ltr' },
];

function canonicalizeTag(tag: string): string {
	const parts = tag.split('-');
	return parts
		.map((part, i) => {
			if (i === 0) return part.toLowerCase();
			if (part.length === 4) return part.charAt(0).toUpperCase() + part.slice(1).toLowerCase();
			if (part.length === 2 || part.length === 3) return part.toUpperCase();
			return part.toLowerCase();
		})
		.join('-');
}

function isSupported(tag: string): boolean {
	return locales.includes(tag as (typeof locales)[number]);
}

export function resolveLocaleTag(raw: string): string | null {
	if (!raw) return null;
	const tag = canonicalizeTag(raw.replace(/_/g, '-'));
	const mapped = mapBrowserLocale(tag);
	if (isSupported(mapped)) return mapped;
	const parts = mapped.split('-');
	if (parts.length >= 3) {
		const scriptOnly = parts[0] + '-' + parts[1];
		if (isSupported(scriptOnly)) return scriptOnly;
	}
	const base = mapped.split('-')[0];
	if (base && isSupported(base)) return base;
	return null;
}

function resolveBrowserLocale(): string {
	if (!browser) return baseLocale;
	const candidates = navigator.languages ?? [navigator.language];
	for (const raw of candidates) {
		if (!raw) continue;
		const resolved = resolveLocaleTag(raw);
		if (resolved) return resolved;
	}
	return baseLocale;
}

function mapBrowserLocale(tag: string): string {
	const canonical = canonicalizeTag(tag);
	const lower = canonical.toLowerCase();
	if (lower === 'zh-cn' || lower === 'zh-sg') return 'zh-Hans';
	if (lower === 'zh-tw' || lower === 'zh-hk' || lower === 'zh-mo') return 'zh-Hant';
	return canonical;
}

function readCachedLocale(): string | null {
	if (!browser) return null;
	const cached = readStorage(LOCALE_STORAGE_KEY);
	if (!cached) return null;
	if (isSupported(cached)) return cached;
	return null;
}

if (typeof defineCustomClientStrategy === 'function') {
	defineCustomClientStrategy('custom-localStorage', {
		getLocale: () => readCachedLocale() ?? undefined,
		setLocale: (newLocale) => {
			if (!browser) return;
			writeStorage(LOCALE_STORAGE_KEY, newLocale);
		},
	});
}

export async function bootstrapLocale(): Promise<string> {
	if (!browser) return baseLocale;

	const choice = readStorage(LOCALE_CHOICE_KEY);
	let effective: string;
	if (choice === 'auto') {
		effective = resolveBrowserLocale();
	} else if (choice && isSupported(choice)) {
		effective = choice;
	} else {
		effective = readCachedLocale() ?? resolveBrowserLocale();
	}

	await applyLocale(effective);
	return effective;
}

export async function applyLocale(tag: string, persisted?: boolean): Promise<void> {
	if (!browser) return;
	const resolved = isSupported(tag) ? tag : baseLocale;
	if (getLocale() !== resolved) {
		await applyParaglideLocale(resolved, persisted);
	}
	document.documentElement.lang = resolved;
	document.documentElement.dir = localeDir(resolved);
}

function localeDir(tag: string): 'ltr' | 'rtl' {
	const entry = SUPPORTED_LOCALES.find((l) => l.tag === tag);
	if (entry) return entry.dir;
	const base = tag.split('-')[0];
	return base === 'ar' || base === 'he' || base === 'fa' || base === 'ur' ? 'rtl' : 'ltr';
}

export async function reconcileWithConfig(ui?: UIConfig | null): Promise<string> {
	if (!browser) return getLocale() ?? baseLocale;

	const configured = ui?.language?.trim() ?? '';
	if (configured === '' || canonicalizeTag(configured) === 'auto') {
		const browserLocale = resolveBrowserLocale();
		const persisted = writeStorage(LOCALE_CHOICE_KEY, 'auto');
		if (getLocale() === browserLocale) {
			return browserLocale;
		}
		await applyParaglideLocale(browserLocale, persisted);
		return browserLocale;
	}

	const resolved = resolveLocaleTag(configured);
	if (resolved) {
		const persisted = writeStorage(LOCALE_CHOICE_KEY, resolved);
		await applyLocale(resolved, persisted);
		writeStorage(LOCALE_STORAGE_KEY, resolved);
		return resolved;
	}

	const persisted = writeStorage(LOCALE_CHOICE_KEY, baseLocale);
	await applyLocale(baseLocale, persisted);
	return baseLocale;
}

export async function selectLocale(tag: string): Promise<void> {
	if (!browser) return;
	const resolved = tag === 'auto' ? resolveBrowserLocale() : isSupported(tag) ? tag : baseLocale;
	const persisted = writeStorage(LOCALE_CHOICE_KEY, tag);
	if (getLocale() !== resolved) {
		await applyParaglideLocale(resolved, persisted);
		return;
	}
	if (tag !== 'auto' && isSupported(tag)) {
		writeStorage(LOCALE_STORAGE_KEY, resolved);
	}
	document.documentElement.lang = resolved;
	document.documentElement.dir = localeDir(resolved);
}

export async function applySavedLocale(language?: string | null): Promise<void> {
	if (!browser) return;
	const configured = language?.trim() ?? '';
	const isAuto = configured === '' || canonicalizeTag(configured) === 'auto';
	const resolved = isAuto ? resolveBrowserLocale() : (resolveLocaleTag(configured) ?? baseLocale);
	const persisted = writeStorage(LOCALE_CHOICE_KEY, isAuto ? 'auto' : resolved);
	if (getLocale() === resolved) {
		if (!isAuto) writeStorage(LOCALE_STORAGE_KEY, resolved);
		return;
	}
	await applyParaglideLocale(resolved, persisted);
}
