import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { createTestQueryClient } from '$lib/test-setup';
import { cleanup, fireEvent, render, waitFor } from '@testing-library/svelte';
import type { QueryClient } from '@tanstack/svelte-query';
import QueryClientWrapper from '$lib/components/QueryClientWrapper.svelte';
import { apiClient } from '$lib/api/client';
import { toastStore } from '$lib/stores/toast';
import type { Config } from '$lib/api/types';
import Harness from './test/SettingsStoreHarness.svelte';

vi.mock('$lib/api/client', () => ({ apiClient: { getConfig: vi.fn(), updateConfig: vi.fn() } }));
vi.mock('$lib/stores/toast', () => ({ toastStore: { success: vi.fn(), error: vi.fn() } }));
vi.mock('$lib/i18n/locale', () => ({ applySavedLocale: vi.fn() }));

let client: QueryClient;
const config = { ui: { language: 'en' }, scrapers: {}, metadata: {} } as Config;
const renderStore = () =>
	render(Harness, {}, { wrapper: QueryClientWrapper, wrapperProps: { client } });
type View = ReturnType<typeof renderStore>;
const text = (v: View, id: string) => v.getByTestId(id).textContent;
const click = (v: View, name: string) => fireEvent.click(v.getByRole('button', { name }));

async function loaded() {
	const view = renderStore();
	await waitFor(() => expect(text(view, 'loaded')).toBe('true'));
	expect(text(view, 'error')).toBe('');
	return view;
}

beforeEach(() => {
	vi.resetAllMocks();
	client = createTestQueryClient({
		defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
	});
	vi.mocked(apiClient.getConfig).mockResolvedValue(config);
});
afterEach(() => {
	cleanup();
	client.clear();
});

it('handles initial load failure, retry failure, and recovery on reload', async () => {
	vi.mocked(apiClient.getConfig)
		.mockRejectedValueOnce(new Error('Configuration unavailable'))
		.mockRejectedValueOnce(new Error('Reload failure'))
		.mockResolvedValueOnce(config);
	const view = renderStore();
	await waitFor(() => expect(text(view, 'loading')).toBe('false'));
	expect([text(view, 'loaded'), text(view, 'query-error'), text(view, 'error')]).toEqual([
		'false',
		'Configuration unavailable',
		'Configuration unavailable',
	]);
	await click(view, 'Reload');
	await waitFor(() => expect(toastStore.error).toHaveBeenCalledWith('Reload failure', 5000));
	expect([text(view, 'error'), text(view, 'loaded')]).toEqual(['Reload failure', 'false']);
	await click(view, 'Reload');
	await waitFor(() => expect(text(view, 'loaded')).toBe('true'));
	expect(text(view, 'error')).toBe('');
});

it.each([true, false])('save retry handles success=%s cleanly', async (succeeds) => {
	vi.mocked(apiClient.updateConfig).mockRejectedValueOnce(new Error('Invalid timeout'));
	if (succeeds) vi.mocked(apiClient.updateConfig).mockResolvedValueOnce({});
	else vi.mocked(apiClient.updateConfig).mockRejectedValueOnce(new Error('Still invalid'));
	const view = await loaded();
	await click(view, 'Save');
	await waitFor(() => expect(text(view, 'error')).toBe('Invalid timeout'));
	await waitFor(() =>
		expect((view.getByRole('button', { name: 'Save' }) as HTMLButtonElement).disabled).toBe(false),
	);
	await click(view, 'Save');
	if (succeeds) {
		await waitFor(() => expect(toastStore.success).toHaveBeenCalledTimes(1));
		expect(apiClient.updateConfig).toHaveBeenCalledTimes(2);
		expect(text(view, 'error')).toBe('');
	} else {
		await waitFor(() => expect(text(view, 'error')).toBe('Still invalid'));
		expect(toastStore.success).not.toHaveBeenCalled();
	}
});

it('reconciles save errors vs reload errors and automatic query recovery', async () => {
	vi.mocked(apiClient.updateConfig).mockRejectedValue(new Error('Save unavailable'));
	const v1 = await loaded();
	await click(v1, 'Save');
	await waitFor(() => expect(text(v1, 'error')).toBe('Save unavailable'));
	vi.mocked(apiClient.getConfig).mockRejectedValue(new Error('Reload unavailable'));
	await click(v1, 'Reload');
	await waitFor(() => expect(toastStore.error).toHaveBeenCalledWith('Reload unavailable', 5000));
	expect([text(v1, 'error'), text(v1, 'loaded')]).toEqual(['Reload unavailable', 'true']);
	vi.mocked(apiClient.getConfig).mockResolvedValue(config);
	await click(v1, 'Reload');
	await waitFor(() => expect(toastStore.success).toHaveBeenCalledTimes(1));
	expect(text(v1, 'error')).toBe('');
	v1.unmount();

	const v2 = await loaded();
	vi.mocked(apiClient.getConfig).mockRejectedValue(new Error('Reload unavailable'));
	await click(v2, 'Reload');
	await waitFor(() => expect(toastStore.error).toHaveBeenCalledWith('Reload unavailable', 5000));
	vi.mocked(apiClient.updateConfig).mockRejectedValue(new Error('New save failure'));
	await click(v2, 'Save');
	await waitFor(() => expect(text(v2, 'error')).toBe('New save failure'));
	expect(text(v2, 'query-error')).toBe('Reload unavailable');
	vi.mocked(apiClient.getConfig).mockResolvedValue(config);
	await client.refetchQueries({ queryKey: ['config'] });
	await waitFor(() => expect(text(v2, 'query-error')).toBe(''));
	expect(text(v2, 'error')).toBe('New save failure');
	v2.unmount();

	vi.mocked(toastStore.success).mockClear();
	vi.mocked(apiClient.updateConfig).mockRejectedValue(new Error('Save unavailable'));
	const v3 = await loaded();
	await click(v3, 'Save');
	await waitFor(() => expect(text(v3, 'error')).toBe('Save unavailable'));
	vi.mocked(apiClient.getConfig).mockRejectedValue(new Error('Reload unavailable'));
	await click(v3, 'Reload');
	await waitFor(() => expect(text(v3, 'error')).toBe('Reload unavailable'));
	vi.mocked(apiClient.getConfig).mockResolvedValue(config);
	await client.refetchQueries({ queryKey: ['config'] });
	await waitFor(() => expect(text(v3, 'query-error')).toBe(''));
	expect(text(v3, 'error')).toBe('');
	expect(toastStore.success).not.toHaveBeenCalled();
});

it.each([true, false])(
	'clears local reload error after save success, refetch=%s',
	async (refetchSucceeds) => {
		const view = await loaded();
		vi.mocked(apiClient.updateConfig).mockRejectedValueOnce(new Error('Save unavailable'));
		await click(view, 'Save');
		await waitFor(() => expect(text(view, 'error')).toBe('Save unavailable'));
		vi.mocked(apiClient.getConfig).mockRejectedValue(new Error('Reload unavailable'));
		await click(view, 'Reload');
		await waitFor(() => expect(toastStore.error).toHaveBeenCalledWith('Reload unavailable', 5000));
		vi.mocked(apiClient.updateConfig).mockResolvedValue({});
		if (refetchSucceeds) vi.mocked(apiClient.getConfig).mockResolvedValue(config);
		else
			vi.mocked(apiClient.getConfig).mockRejectedValue(new Error('Post-save refresh unavailable'));
		await click(view, 'Save');
		await waitFor(() => expect(toastStore.success).toHaveBeenCalledTimes(1));
		await waitFor(() => expect(apiClient.getConfig).toHaveBeenCalledTimes(3));
		await waitFor(() =>
			expect(text(view, 'error')).toBe(refetchSucceeds ? '' : 'Post-save refresh unavailable'),
		);
		expect(text(view, 'loaded')).toBe('true');
	},
);
