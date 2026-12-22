export type ScraperProxyMode = 'direct' | 'inherit' | 'specific';

export interface ProxyConfig {
	enabled?: boolean;
	profile?: string;
	profiles?: Record<string, ProxyProfile>;
	default_profile?: string;
}

export interface ScraperProxyOverride {
	enabled?: boolean;
	profile?: string;
}

export interface ProxyProfile {
	url: string;
	username?: string;
	password?: string;
}

export function getScraperProxyMode(
	globalEnabled: boolean,
	override?: ScraperProxyOverride,
): ScraperProxyMode {
	if (!globalEnabled) {
		return 'direct';
	}

	if (!override) {
		return 'inherit';
	}

	if (override.enabled !== true) {
		return 'direct';
	}

	if ((override.profile ?? '').trim() !== '') {
		return 'specific';
	}

	return 'inherit';
}

export function isProxyConfigDirty(current: ProxyConfig | undefined, baseline: string): boolean {
	const currentStr = JSON.stringify(current);
	return currentStr !== baseline;
}

export interface TestResult {
	success: boolean;
	timestamp: number;
	message?: string;
	configSnapshot?: string;
	verificationToken?: string;
	tokenExpiresAt?: number;
}

export function isTestValid(
	result: TestResult | null | undefined,
	currentConfig: unknown,
	validityMs: number = 5 * 60 * 1000,
): boolean {
	if (!result) return false;
	if (!result.success) return false;

	const age = Date.now() - result.timestamp;
	if (age >= validityMs) return false;

	if (result.configSnapshot) {
		const currentStr = JSON.stringify(currentConfig);
		if (currentStr !== result.configSnapshot) return false;
	}

	return true;
}

const RESERVED_SCRAPER_CONFIG_KEYS = new Set([
	'priority',
	'proxy',
	'flaresolverr',
	'browser',
	'scrape_actress',
	'user_agent',
	'referer',
	'timeout_seconds',
	'request_timeout_seconds',
]);

export function getProxyProfileNames(
	config: { scrapers?: { proxy?: ProxyConfig } } | null | undefined,
): string[] {
	const profiles = config?.scrapers?.proxy?.profiles;
	if (!profiles) return [];
	return Object.keys(profiles).sort();
}

export function getScraperConfigNames(
	config: { scrapers?: Record<string, unknown> } | null | undefined,
): string[] {
	const scrapers = config?.scrapers;
	if (!scrapers) return [];
	return Object.keys(scrapers).filter((name) => !RESERVED_SCRAPER_CONFIG_KEYS.has(name));
}

export function ensureProxyProfilesInitialized(
	config: { scrapers?: { proxy?: ProxyConfig } } | null | undefined,
): void {
	if (!config) return;
	if (!config.scrapers) config.scrapers = {};
	if (!config.scrapers.proxy) config.scrapers.proxy = { enabled: false };
	if (
		!config.scrapers.proxy.profiles ||
		typeof config.scrapers.proxy.profiles !== 'object' ||
		Array.isArray(config.scrapers.proxy.profiles)
	) {
		config.scrapers.proxy.profiles = {};
	}

	const profiles = config.scrapers.proxy.profiles;
	if (Object.keys(profiles).length === 0) {
		profiles.main = {
			url: '',
			username: '',
			password: '',
		};
	}

	const defaultProfile = config.scrapers.proxy.default_profile;
	if (!defaultProfile || !profiles[defaultProfile]) {
		const names = Object.keys(profiles).sort();
		config.scrapers.proxy.default_profile = names.includes('main') ? 'main' : (names[0] ?? '');
	}
}
