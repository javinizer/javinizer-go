import { describe, it, expect } from 'vitest';
import { getScraperProxyMode, isTestValid, isProxyConfigDirty } from './proxy-logic';

describe('Regression: Code Review Issues', () => {
	it('treats disabled scraper as direct mode', () => {
		expect(getScraperProxyMode(true, { enabled: false })).toBe('direct');
		expect(getScraperProxyMode(true, { enabled: false, profile: 'backup' })).toBe('direct');
	});

	it('treats nil override as inherit mode', () => {
		expect(getScraperProxyMode(true, undefined)).toBe('inherit');
	});

	it('invalidates test when config changes', () => {
		const config = { url: 'http://original.com' };
		const baseline = JSON.stringify(config);
		const result = {
			success: true,
			timestamp: Date.now(),
			configSnapshot: baseline,
		};

		expect(isTestValid(result, config, 300000)).toBe(true);

		const modifiedConfig = { url: 'http://modified.com' };
		expect(isTestValid(result, modifiedConfig, 300000)).toBe(false);
	});

	it('requires enabled===true for specific/inherit modes', () => {
		expect(getScraperProxyMode(true, { profile: 'backup' })).toBe('direct');
		expect(getScraperProxyMode(true, {})).toBe('direct');

		expect(getScraperProxyMode(true, { enabled: true, profile: 'backup' })).toBe('specific');
		expect(getScraperProxyMode(true, { enabled: true })).toBe('inherit');
	});

	it('detects proxy config as dirty when changed', () => {
		const baseline = JSON.stringify({ enabled: true, default_profile: 'main' });

		expect(isProxyConfigDirty({ enabled: true, default_profile: 'main' }, baseline)).toBe(false);

		expect(isProxyConfigDirty({ enabled: true, default_profile: 'backup' }, baseline)).toBe(true);
		expect(isProxyConfigDirty({ enabled: false, default_profile: 'main' }, baseline)).toBe(true);
	});
});
