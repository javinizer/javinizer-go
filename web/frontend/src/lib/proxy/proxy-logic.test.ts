import { describe, it, expect } from 'vitest';
import {
	ensureProxyProfilesInitialized,
	getProxyProfileNames,
	getScraperConfigNames,
	getScraperProxyMode,
	isProxyConfigDirty,
	isTestValid,
	type ProxyConfig,
} from './proxy-logic';

describe('getScraperProxyMode', () => {
	it.each([
		[false, undefined, 'direct'],
		[false, { enabled: true, profile: 'backup' }, 'direct'],
		[true, undefined, 'inherit'],
		[true, { enabled: false }, 'direct'],
		[true, { enabled: false, profile: 'backup' }, 'direct'],
		[true, {}, 'direct'],
		[true, { profile: 'backup' }, 'direct'],
		[true, { enabled: true }, 'inherit'],
		[true, { enabled: true, profile: '' }, 'inherit'],
		[true, { enabled: true, profile: 'backup' }, 'specific'],
	] as const)('global=%s override=%j -> %s', (global, override, want) => {
		expect(getScraperProxyMode(global, override)).toBe(want);
	});
});

describe('isProxyConfigDirty', () => {
	const cfg = { enabled: true, default_profile: 'main' };
	it.each([
		[cfg, JSON.stringify(cfg), false],
		[cfg, JSON.stringify({ enabled: true, default_profile: 'backup' }), true],
		[undefined, '{}', true],
		[undefined, 'null', true],
		[undefined, '', true],
	])('dirty(%j, %j) -> %s', (config, baseline, want) => {
		expect(isProxyConfigDirty(config, baseline)).toBe(want);
	});
});

describe('isTestValid', () => {
	const TTL = 5 * 60 * 1000;
	const cfg = { url: 'http://test.com' };
	it.each([
		['null', null, {}, false],
		['undefined', undefined, {}, false],
		['failed', { success: false, timestamp: Date.now() }, {}, false],
		['expired', { success: true, timestamp: Date.now() - TTL - 1000 }, {}, false],
		[
			'config changed',
			{
				success: true,
				timestamp: Date.now(),
				configSnapshot: JSON.stringify({ url: 'http://old.com' }),
			},
			{ url: 'http://new.com' },
			false,
		],
		[
			'valid fresh matching',
			{ success: true, timestamp: Date.now(), configSnapshot: JSON.stringify(cfg) },
			cfg,
			true,
		],
	])('%s', (_name, result, config, want) => {
		expect(isTestValid(result, config, TTL)).toBe(want);
	});
});

describe('proxy config helpers', () => {
	it('sorts proxy profile names, filters reserved scraper keys, and initializes missing default profile', () => {
		expect(getProxyProfileNames(null)).toEqual([]);
		expect(
			getProxyProfileNames({
				scrapers: {
					proxy: { profiles: { zeta: { url: 'http://z' }, alpha: { url: 'http://a' } } },
				},
			}),
		).toEqual(['alpha', 'zeta']);
		expect(getScraperConfigNames(undefined)).toEqual([]);
		expect(
			getScraperConfigNames({
				scrapers: {
					priority: [],
					proxy: {},
					flaresolverr: {},
					browser: {},
					scrape_actress: true,
					user_agent: 'ua',
					referer: 'ref',
					timeout_seconds: 10,
					request_timeout_seconds: 10,
					dmm: { enabled: true },
					r18dev: { enabled: true },
				},
			}),
		).toEqual(['dmm', 'r18dev']);
		const cfg: { scrapers?: { proxy?: ProxyConfig } } = {
			scrapers: { proxy: { enabled: true, default_profile: 'main', profiles: {} } },
		};
		ensureProxyProfilesInitialized(cfg);
		expect(cfg.scrapers?.proxy?.default_profile).toBe('main');
		expect(cfg.scrapers?.proxy?.profiles?.main).toEqual({ url: '', username: '', password: '' });
	});
});
