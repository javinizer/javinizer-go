const PRESERVED_KEYS = ['javinizer-locale', 'javinizer-locale-choice', 'javinizer-theme'];

function getStore(kind: 'local' | 'session'): Storage | null {
	if (typeof window === 'undefined') return null;
	try {
		return kind === 'local' ? window.localStorage : window.sessionStorage;
	} catch {
		return null;
	}
}

export function readStorage(key: string, kind: 'local' | 'session' = 'local'): string | null {
	try {
		return getStore(kind)?.getItem(key) ?? null;
	} catch {
		return null;
	}
}

export function writeStorage(
	key: string,
	value: string,
	kind: 'local' | 'session' = 'local',
): boolean {
	try {
		const store = getStore(kind);
		if (!store) return false;
		store.setItem(key, value);
		return true;
	} catch {
		return false;
	}
}

export function removeStorage(key: string, kind: 'local' | 'session' = 'local'): void {
	try {
		getStore(kind)?.removeItem(key);
	} catch {}
}

export function readJsonStorage<T>(key: string, kind: 'local' | 'session' = 'local'): T | null {
	const raw = readStorage(key, kind);
	if (!raw) return null;
	try {
		return JSON.parse(raw) as T;
	} catch {
		return null;
	}
}

export function writeJsonStorage(
	key: string,
	value: unknown,
	kind: 'local' | 'session' = 'local',
): boolean {
	return writeStorage(key, JSON.stringify(value), kind);
}

export function clearClientStorage(): void {
	if (typeof window === 'undefined') return;

	try {
		const keysToRemove: string[] = [];
		for (let i = 0; i < localStorage.length; i++) {
			const key = localStorage.key(i);
			if (key && !PRESERVED_KEYS.includes(key)) keysToRemove.push(key);
		}
		for (const key of keysToRemove) {
			localStorage.removeItem(key);
		}
	} catch {}

	try {
		const hostname = location.hostname;
		for (const raw of document.cookie.split(';')) {
			const name = raw.split('=')[0]?.trim();
			if (!name) continue;
			const base = `${name}=; expires=Thu, 01 Jan 1970 00:00:00 GMT; path=/; max-age=0`;
			document.cookie = base;
			if (hostname) {
				document.cookie = `${base}; domain=${hostname}`;
				document.cookie = `${base}; domain=.${hostname}`;
			}
		}
	} catch {}
}
