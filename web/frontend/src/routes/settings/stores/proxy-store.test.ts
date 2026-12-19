import { describe, it, expect, vi } from 'vitest';
import { createProxyStore } from './proxy-store.svelte';
import { apiClient } from '$lib/api/client';
import type { Config } from '$lib/api/types';

vi.mock('$lib/api/client', () => ({ apiClient: { testProxy: vi.fn(), updateConfig: vi.fn() } }));
vi.mock('$lib/stores/toast', () => ({ toastStore: { success: vi.fn(), error: vi.fn() } }));

describe('unsaved proxy profile tests', () => {
	it.each(['main', 'backup'])('tests the selected %s profile and enables saving', async (name) => {
		vi.mocked(apiClient.updateConfig).mockClear();
		const profiles = {
			main: { url: 'http://127.0.0.1:7890', username: '', password: '' },
			backup: { url: 'http://127.0.0.1:7891', username: '', password: '' },
		};
		const config = {
			scrapers: { proxy: { enabled: true, default_profile: 'main', profiles } },
		} as Config;
		vi.mocked(apiClient.testProxy).mockResolvedValue({
			success: true,
			mode: 'direct',
			target_url: 'http://example.com',
			status_code: 200,
			duration_ms: 1,
			message: 'ok',
			verification_token: 'verified',
		});
		const onConfigSaved = vi.fn();
		const store = createProxyStore({
			getConfig: () => config,
			setError: vi.fn(),
			onConfigSaved,
		});
		store.updateProxyConfigBaseline();
		store.setProxyProfileField(name, 'url', 'http://127.0.0.1:7999');
		expect(store.checkProxyConfigDirty()).toBe(true);
		expect(store.canSaveProfile(name)).toBe(false);
		expect(store.canSafelySave()).toBe(false);

		await store.runNamedProxyProfileTest(name);
		expect(apiClient.testProxy).toHaveBeenLastCalledWith({
			mode: 'direct',
			proxy: {
				enabled: true,
				profile: name,
				default_profile: 'main',
				profiles,
			},
		});
		expect(store.canSaveProfile(name)).toBe(true);
		expect(store.canSafelySave()).toBe(true);
		expect(store.verificationTokens['global']).toBe('verified');

		await store.saveProxyProfile(name);
		expect(apiClient.updateConfig).toHaveBeenLastCalledWith({
			...config,
			proxy_verification_tokens: { global: 'verified' },
		});
		expect(store.verificationTokens['global']).toBeUndefined();
		expect(store.profileTestResults).toEqual({});
		expect(store.checkProxyConfigDirty()).toBe(false);
		expect(onConfigSaved).toHaveBeenCalledTimes(1);

		await store.runNamedProxyProfileTest('backup');
		expect(store.canSaveProfile('backup')).toBe(true);
		store.setProxyProfileField('main', 'password', 'changed');
		expect(store.canSaveProfile('backup')).toBe(false);
	});

	it('tracks proxy baseline dirtiness, save guard, and verification token payload', async () => {
		const profiles = {
			main: { url: 'http://127.0.0.1:7890', username: '', password: '' },
		};
		const config = {
			scrapers: { proxy: { enabled: true, default_profile: 'main', profiles } },
		} as Config;
		const store = createProxyStore({
			getConfig: () => config,
			setError: vi.fn(),
		});

		store.updateProxyConfigBaseline();
		expect(store.checkProxyConfigDirty()).toBe(false);
		expect(store.canSafelySave()).toBe(true);
		expect(store.hasUnsavedProxyChanges()).toBe(false);

		store.setProxyProfileField('main', 'url', 'http://127.0.0.1:7899');
		expect(store.checkProxyConfigDirty()).toBe(true);
		expect(store.canSafelySave()).toBe(false);

		vi.mocked(apiClient.testProxy).mockResolvedValueOnce({
			success: true,
			mode: 'direct',
			target_url: 'http://example.com',
			status_code: 200,
			duration_ms: 1,
			message: 'ok',
			verification_token: 'tok-global',
		});
		await store.runNamedProxyProfileTest('main');
		expect(store.hasUnsavedProxyChanges()).toBe(true);
		expect(store.canSafelySave()).toBe(true);
		expect(store.buildVerificationTokenPayload()).toEqual({ global: 'tok-global' });
	});

	it('clears stale global and flaresolverr verification tokens on failed tests', async () => {
		const config = {
			scrapers: {
				proxy: {
					enabled: true,
					default_profile: 'main',
					profiles: { main: { url: 'http://127.0.0.1:7890', username: '', password: '' } },
				},
				flaresolverr: {
					enabled: true,
					url: 'http://127.0.0.1:8191/v1',
					timeout: 30,
					max_retries: 3,
					session_ttl: 300,
				},
			},
		} as Config;
		const store = createProxyStore({ getConfig: () => config, setError: vi.fn() });

		vi.mocked(apiClient.testProxy).mockResolvedValueOnce({
			success: true,
			mode: 'direct',
			target_url: 'http://example.com',
			status_code: 200,
			duration_ms: 1,
			message: 'ok',
			verification_token: 'tok-global',
		});
		await store.runProxyTest('direct');
		expect(store.verificationTokens['global']).toBe('tok-global');

		vi.mocked(apiClient.testProxy).mockResolvedValueOnce({
			success: false,
			mode: 'direct',
			target_url: 'http://example.com',
			status_code: 500,
			duration_ms: 1,
			message: 'failed',
		});
		await store.runProxyTest('direct');
		expect(store.verificationTokens['global']).toBeUndefined();

		vi.mocked(apiClient.testProxy).mockResolvedValueOnce({
			success: true,
			mode: 'flaresolverr',
			target_url: 'https://www.cloudflare.com/cdn-cgi/trace',
			status_code: 200,
			duration_ms: 1,
			message: 'ok',
			verification_token: 'tok-fs',
		});
		await store.runProxyTest('flaresolverr');
		expect(store.verificationTokens['flaresolverr']).toBe('tok-fs');

		vi.mocked(apiClient.testProxy).mockRejectedValueOnce(new Error('network error'));
		await store.runProxyTest('flaresolverr');
		expect(store.verificationTokens['flaresolverr']).toBeUndefined();
	});
});
