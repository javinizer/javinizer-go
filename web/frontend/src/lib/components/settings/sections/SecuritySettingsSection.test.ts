import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { createTestQueryClient } from '$lib/test-setup';
import { makeBaseConfig } from '$lib/test-fixtures';
import { render, fireEvent, waitFor } from '@testing-library/svelte';
import SecuritySettingsSection from './SecuritySettingsSection.svelte';
import QueryClientWrapper from '$lib/components/QueryClientWrapper.svelte';
import type { SettingsConfig } from '$lib/api/types';
import { toastStore } from '$lib/stores/toast';

vi.mock('$lib/api/client', () => ({
	apiClient: { updateSecurityConfig: vi.fn(), getConfig: vi.fn() },
}));

const { apiClient } = await import('$lib/api/client');
const mockUpdateSecurityConfig = vi.mocked(apiClient.updateSecurityConfig);
const mockGetConfig = vi.mocked(apiClient.getConfig);

const emptySecurity = (overrides: Partial<SettingsConfig['api']['security']> = {}) => ({
	allowed_directories: [],
	denied_directories: [],
	max_files_per_scan: 0,
	scan_timeout_seconds: 0,
	allowed_origins: [],
	allow_unc: false,
	allowed_unc_servers: [],
	rate_limit: { requests_per_minute: 0 },
	trusted_proxies: [],
	force_secure_cookies: false,
	...overrides,
});

const makeConfig = (overrides: Partial<SettingsConfig['api']['security']> = {}): SettingsConfig =>
	makeBaseConfig({ api: { security: emptySecurity(overrides) } }) as unknown as SettingsConfig;

const saveBtn = (container: HTMLElement) =>
	Array.from(container.querySelectorAll('button')).find((b) =>
		b.textContent?.includes('Save Security'),
	) as HTMLButtonElement;

async function renderExpanded(config: SettingsConfig) {
	const view = render(
		SecuritySettingsSection,
		{ config, inputClass: 'w-full', selectClass: 'w-full' },
		{ wrapper: QueryClientWrapper, wrapperProps: { client: createTestQueryClient() } },
	);
	const header = view.container.querySelector('button[aria-expanded="false"]') as HTMLButtonElement;
	if (header) {
		await fireEvent.click(header);
		await waitFor(() => expect(header.getAttribute('aria-expanded')).toBe('true'));
	}
	return view;
}

async function removeFirstAndSave(container: HTMLElement) {
	const save = saveBtn(container);
	expect(save.hasAttribute('disabled')).toBe(true);
	await fireEvent.click(container.querySelector('button[aria-label^="Remove allowed directory"]')!);
	await waitFor(() => expect(saveBtn(container).hasAttribute('disabled')).toBe(false));
	await fireEvent.click(saveBtn(container));
	return saveBtn(container);
}

beforeEach(() => {
	vi.clearAllMocks();
	mockGetConfig.mockResolvedValue(makeConfig());
});
afterEach(() => vi.restoreAllMocks());

describe('SecuritySettingsSection', () => {
	it.each([
		['empty hint', [], ['No allowed directories configured']],
		[
			'lists dirs and marks Default',
			['/mnt/videos', '/mnt/media'],
			['/mnt/videos', '/mnt/media', 'Default'],
		],
	])('renders %s', async (_name, dirs, texts) => {
		const { container } = await renderExpanded(makeConfig({ allowed_directories: dirs }));
		for (const t of texts) expect(container.textContent).toContain(t);
	});

	it('adds an allowed directory and propagates draft edits to shared config', async () => {
		const config = makeConfig();
		const { container } = await renderExpanded(config);
		const input = container.querySelector(
			'input[placeholder*="Add a directory"]',
		) as HTMLInputElement;
		await fireEvent.input(input, { target: { value: '/mnt/videos' } });
		await fireEvent.click(container.querySelector('button[title="Add allowed directory"]')!);
		expect(container.textContent).toContain('/mnt/videos');
		await waitFor(() => expect(config.api.security.allowed_directories).toEqual(['/mnt/videos']));
	});

	it.each([
		['save success', true, []],
		['save error', false, []],
	])('handles %s via dedicated endpoint', async (_name, ok, wantDirs) => {
		if (ok) mockUpdateSecurityConfig.mockResolvedValue({ security: emptySecurity() });
		else mockUpdateSecurityConfig.mockRejectedValue(new Error('server refused'));
		const toastSpy = vi.spyOn(toastStore, ok ? 'success' : 'error');
		const { container } = await renderExpanded(makeConfig({ allowed_directories: ['/existing'] }));
		await removeFirstAndSave(container);
		await waitFor(() => expect(mockUpdateSecurityConfig).toHaveBeenCalledTimes(1));
		if (ok)
			expect(mockUpdateSecurityConfig).toHaveBeenCalledWith(
				expect.objectContaining({ allowed_directories: wantDirs }),
			);
		await waitFor(() => expect(toastSpy).toHaveBeenCalled());
	});

	it('rehydrates after save and adopts reloaded config prop without clobbering it', async () => {
		mockUpdateSecurityConfig.mockResolvedValue({
			security: emptySecurity({
				allowed_directories: ['/persisted'],
				allow_unc: true,
				allowed_unc_servers: ['\\\\srv\\share'],
			}),
		});
		mockGetConfig.mockResolvedValue(
			makeConfig({
				allowed_directories: ['/persisted'],
				allow_unc: true,
				allowed_unc_servers: ['\\\\srv\\share'],
			}),
		);
		const { container, rerender } = await renderExpanded(
			makeConfig({ allowed_directories: ['/existing'] }),
		);
		const save = await removeFirstAndSave(container);
		await waitFor(() => expect(mockGetConfig).toHaveBeenCalledTimes(1));
		await waitFor(() => expect(container.textContent).toContain('/persisted'));
		await waitFor(() => expect(save.hasAttribute('disabled')).toBe(true));

		const reloaded = makeConfig({ allowed_directories: ['/reloaded-from-disk'] });
		await rerender({ config: reloaded, inputClass: 'w-full', selectClass: 'w-full' });
		await waitFor(() => expect(container.textContent).toContain('/reloaded-from-disk'));
		expect(container.textContent).not.toContain('/persisted');
		expect(reloaded.api.security.allowed_directories).toEqual(['/reloaded-from-disk']);
	});
});
