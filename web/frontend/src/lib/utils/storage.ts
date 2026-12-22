const PRESERVED_KEYS = ['javinizer-locale', 'javinizer-locale-choice', 'javinizer-theme'];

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
		const cookies = document.cookie.split(';');
		const hostname = location.hostname;
		for (const raw of cookies) {
			const name = raw.split('=')[0]?.trim();
			if (!name) continue;
			document.cookie = `${name}=; expires=Thu, 01 Jan 1970 00:00:00 GMT; path=/; max-age=0`;
			if (hostname) {
				document.cookie = `${name}=; expires=Thu, 01 Jan 1970 00:00:00 GMT; path=/; domain=${hostname}; max-age=0`;
				document.cookie = `${name}=; expires=Thu, 01 Jan 1970 00:00:00 GMT; path=/; domain=.${hostname}; max-age=0`;
			}
		}
	} catch {}
}
