import { browser } from '$app/environment';
import {
	baseLocale,
	defineCustomClientStrategy,
	getLocale,
	locales,
	setLocale,
} from '$lib/paraglide/runtime';
import type { UIConfig } from '$lib/api/types';

// Mirror key for early bootstrap reads before the protected full-config
// request finishes. Paraglide's own strategy also reads localStorage via the
// configured localStorageKey; this mirror is a fast-path cache that survives
// across reloads and clearClientStorage-tolerant flows.
export const LOCALE_STORAGE_KEY = 'javinizer-locale';

// Records the user's selector choice ('auto' or an explicit tag), kept separate
// from LOCALE_STORAGE_KEY: that key is also Paraglide's rendering cache
// (setLocale writes the resolved tag there for catalogs that preferredLanguage
// can't derive, e.g. zh-CN -> zh-Hans), so it cannot on its own distinguish an
// explicit pick from an auto-resolved one. Without this, choosing Automatic
// would come back as a concrete tag after reload (#165 P2).
export const LOCALE_CHOICE_KEY = 'javinizer-locale-choice';

// currentLocaleChoice returns the selector value for the recorded choice:
// 'auto' (browser preference) or an explicit supported tag. Pre-auth there is
// no config, so this is the source of truth for the dropdown display.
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

// Supported locales that ship a catalog. Currently English only; future
// reviewed locales are added here. Use self-names so the selector stays usable
// when the current locale is wrong.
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

// resolveLocaleTag canonicalizes/resolve a BCP 47 tag against the compiled
// locale set. It reuses the browser locale mapping (region -> script) and the
// script-subtag-stripping logic so a configured variant like `ja-JP` or
// `zh-Hans-CN` resolves to the supported base/script tag. Returns null when no
// supported locale can be derived.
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

// resolveBrowserLocale matches navigator.languages against compiled locales
// and returns the first supported tag, falling back to the base locale.
// Browsers send region-based tags (zh-CN, zh-TW); map to script-based tags
// (zh-Hans, zh-Hant) which are what our catalogs use.
export function resolveBrowserLocale(): string {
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

// readCachedLocale returns a valid cached locale mirror or null when
// absent/invalid/stale.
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

// bootstrapLocale resolves the effective locale before the protected full-config
// request finishes. For an 'auto' choice it always re-resolves the browser
// preference — the concrete tag pinned by setLocale (for catalogs
// preferredLanguage can't derive, e.g. zh-CN -> zh-Hans) is just a rendering
// cache and must not pin the language across browser-language changes. For an
// explicit choice it is authoritative even if the rendering pin is absent
// (e.g. localStorage was unavailable when setLocale tried to write it), so the
// pre-auth selector stays consistent with the rendered locale. With no choice
// recorded it trusts the cached pin and falls back to the browser.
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

// applyLocale sets the Paraglide locale and updates <html lang> and <html dir>.
// setLocale reloads the page by default, so skip it when Paraglide already
// renders the target: its own no-reload guard compares against getLocale(),
// which cannot map region tags like zh-CN onto script locales (zh-Hans) and
// reports baseLocale instead — callers that clear the cached tag before
// applying (the 'auto' flows) would otherwise reload on every pass (#164).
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
	// Heuristic for RTL base languages not yet in the supported list.
	const base = tag.split('-')[0];
	return base === 'ar' || base === 'he' || base === 'fa' || base === 'ur' ? 'rtl' : 'ltr';
}

// reconcileWithConfig applies the configured ui.language after the full config
// loads. An explicit supported tag wins and updates the cache. 'auto' clears a
// stale explicit cache so the current browser preference is used. A valid but
// unsupported configured tag is retained for diagnostics but renders English.
export async function reconcileWithConfig(ui?: UIConfig | null): Promise<string> {
	if (!browser) return getLocale() ?? baseLocale;

	const configured = ui?.language?.trim() ?? '';
	if (configured === '' || canonicalizeTag(configured) === 'auto') {
		const browserLocale = resolveBrowserLocale();
		// Sync the choice to 'auto' so bootstrap (which honors an explicit
		// LOCALE_CHOICE_KEY) and reconcile agree — otherwise a pre-auth
		// explicit pick left in the choice key would make bootstrap re-apply
		// it, then reconcile flip back to the browser locale, looping.
		const persisted = writeStorage(LOCALE_CHOICE_KEY, 'auto');
		// Steady state: Paraglide already renders the browser-preferred locale.
		// Clearing the cached tag and reapplying on every reconcile (which runs
		// on each page load post-auth) makes getLocale() fall back to baseLocale
		// for script-based locales (zh-Hans/zh-Hant), so setLocale's reload
		// guard misfires and the page reloads forever (#164).
		if (getLocale() === browserLocale) {
			return browserLocale;
		}
		// Stale pin differs from the browser locale. applyLocale's guard can't
		// force the reload here: once the pin is cleared getLocale() resolves to
		// the browser locale and it would skip setLocale, leaving the already-
		// rendered page in the stale language. setLocale captures its snapshot
		// while the stale pin is still present (so it differs from browserLocale),
		// pins the browser locale, and reloads.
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

	// Valid but unsupported configured tag: render English, do not cache the
	// tag. Record the rendered fallback (baseLocale) as the choice — NOT 'auto'
	// — so bootstrap honors it on the next load instead of re-resolving the
	// browser locale and looping back here (browser -> en -> browser ...).
	const persisted = writeStorage(LOCALE_CHOICE_KEY, baseLocale);
	await applyLocale(baseLocale, persisted);
	return baseLocale;
}

// selectLocale applies a locale picked from a selector. 'auto' resolves the
// browser preference (mapped onto the shipped catalogs). The choice is recorded
// under LOCALE_CHOICE_KEY separately from Paraglide's rendering cache
// (LOCALE_STORAGE_KEY): when the effective locale differs from the rendered
// one, setLocale pins the resolved tag for rendering and reloads so compiled
// messages re-render. For an explicit pick that already matches the rendered
// locale, the rendering cache is still pinned so a later browser-language
// change doesn't override the explicit selection on the next bootstrap; 'auto'
// never pins, so the browser preference stays authoritative.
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

// applySavedLocale applies a just-persisted ui.language after a settings
// save. Unlike reconcileWithConfig (which never reloads in steady state and
// pins before applying, so it can leave the UI rendering the old locale),
// this forces a reload when the saved locale differs from the rendered one —
// otherwise a language change saved in settings would not re-render the page.
// Config values go through resolveLocaleTag so variants like zh-Hans-CN map
// onto shipped catalogs; 'auto' resolves the browser preference.
export async function applySavedLocale(language?: string | null): Promise<void> {
	if (!browser) return;
	const configured = language?.trim() ?? '';
	const isAuto = configured === '' || canonicalizeTag(configured) === 'auto';
	const resolved = isAuto ? resolveBrowserLocale() : (resolveLocaleTag(configured) ?? baseLocale);
	// Sync the selector choice to the just-saved config so bootstrapLocale
	// honors it before the protected config loads on the next startup: 'auto'
	// keeps the browser preference authoritative, an explicit tag is recorded
	// as such. Without this a stale 'auto' choice would make bootstrap re-resolve
	// the browser locale and briefly undo an explicit settings save.
	const persisted = writeStorage(LOCALE_CHOICE_KEY, isAuto ? 'auto' : resolved);
	if (getLocale() === resolved) {
		// Already rendering the target. Don't pin a concrete tag for 'auto' —
		// that would conflate the rendering cache with an explicit choice and
		// mask later browser-preference changes.
		if (!isAuto) writeStorage(LOCALE_STORAGE_KEY, resolved);
		return;
	}
	await applyParaglideLocale(resolved, persisted);
}
