import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { createTestQueryClient } from '$lib/test-setup';
import { render, fireEvent, waitFor } from '@testing-library/svelte';
import UpdateIndicator from './UpdateIndicator.svelte';
import QueryClientWrapper from './QueryClientWrapper.svelte';
import type { VersionStatusResponse } from '$lib/api/types';
import { toastStore } from '$lib/stores/toast';

vi.mock('$lib/api/client', () => ({
	apiClient: {
		getVersionStatus: vi.fn(),
		checkVersion: vi.fn(),
		upgradeDesktop: vi.fn(),
	},
}));

const mod = await import('$lib/api/client');
const mockGetVersionStatus = vi.mocked(mod.apiClient.getVersionStatus);
const mockCheckVersion = vi.mocked(mod.apiClient.checkVersion);
const mockUpgradeDesktop = vi.mocked(mod.apiClient.upgradeDesktop);

const makeStatus = (overrides: Partial<VersionStatusResponse> = {}): VersionStatusResponse => ({
	current: 'v0.3.14-alpha',
	latest: 'v0.3.15-alpha',
	update_available: true,
	prerelease: true,
	checked_at: '2026-06-27T23:21:20Z',
	source: 'fresh',
	install_environment: 'cli',
	upgrade_commands: [
		{ key: 'cli_binary', command: 'javinizer upgrade' },
		{ key: 'homebrew', command: 'brew upgrade javinizer' },
	],
	...overrides,
});

function renderWithClient(status: VersionStatusResponse | null) {
	if (status !== null) mockGetVersionStatus.mockResolvedValue(status);
	else mockGetVersionStatus.mockRejectedValue(new Error('network'));
	return render(
		UpdateIndicator,
		{},
		{ wrapper: QueryClientWrapper, wrapperProps: { client: createTestQueryClient() } },
	);
}

async function openPopover(status: VersionStatusResponse = makeStatus()) {
	const view = renderWithClient(status);
	let button: HTMLButtonElement | null = null;
	await waitFor(() => {
		button = view.container.querySelector('button[aria-label="Update available"]');
		expect(button).toBeTruthy();
	});
	await fireEvent.click(button!);
	return { ...view, button: button! };
}

beforeEach(() => vi.clearAllMocks());
afterEach(() => vi.restoreAllMocks());

describe('UpdateIndicator', () => {
	it.each([
		['no update available', { update_available: false }],
		['checks disabled', { source: 'disabled' as const, update_available: false, latest: '' }],
		['no state yet', { source: 'none' as const, update_available: false, latest: '' }],
	])('is hidden when %s', async (_name, overrides) => {
		const { container } = renderWithClient(makeStatus(overrides));
		await waitFor(() => expect(mockGetVersionStatus).toHaveBeenCalled());
		expect(container.querySelector('button[aria-label="Update available"]')).toBeNull();
	});

	it('renders the collapsed indicator button and opens popover with versions and CLI rows', async () => {
		const { container } = renderWithClient(makeStatus());
		let button: HTMLButtonElement | null = null;
		await waitFor(() => {
			button = container.querySelector('button[aria-label="Update available"]');
			expect(button).toBeTruthy();
			expect(button?.getAttribute('aria-expanded')).toBe('false');
		});
		await fireEvent.click(button!);
		await waitFor(() => {
			expect(button!.getAttribute('aria-expanded')).toBe('true');
			for (const t of [
				'v0.3.15-alpha',
				'v0.3.14-alpha',
				'prerelease',
				'View release',
				'Check again',
				'Update with one of these commands',
			]) {
				expect(container.textContent).toContain(t);
			}
			const rows = container.querySelectorAll('[data-upgrade-command]');
			expect(Array.from(rows).map((r) => r.getAttribute('data-upgrade-command'))).toEqual([
				'cli_binary',
				'homebrew',
			]);
			expect(
				container.querySelectorAll('[data-upgrade-command] button[aria-label^="Copy"]'),
			).toHaveLength(2);
			expect(container.querySelector('pre')).toBeNull();
		});
	});

	it.each([
		['copies exact clicked row command', 'homebrew', true],
		['toasts when clipboard is unavailable', 'cli_binary', false],
	])('%s', async (_name, key, ok) => {
		const writeText = ok
			? vi.fn().mockResolvedValue(undefined)
			: vi.fn().mockRejectedValue(new Error('denied'));
		Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
		const errorSpy = vi.spyOn(toastStore, 'error');
		const { container } = await openPopover();
		let copyBtn: HTMLButtonElement | null = null;
		await waitFor(() => {
			copyBtn = container.querySelector(`[data-upgrade-command="${key}"] button`);
			expect(copyBtn).toBeTruthy();
		});
		await fireEvent.click(copyBtn!);
		if (ok) {
			await waitFor(() =>
				expect(writeText).toHaveBeenCalledExactlyOnceWith('brew upgrade javinizer'),
			);
			await waitFor(() => expect(copyBtn!.querySelector('svg.text-emerald-500')).toBeTruthy());
		} else {
			await waitFor(() =>
				expect(errorSpy).toHaveBeenCalledWith(expect.stringContaining('clipboard')),
			);
		}
	});

	it('shows Docker pull/compose rows, hides prerelease tag on stable, links release tag, and force checks', async () => {
		const docker = await openPopover(
			makeStatus({
				install_environment: 'docker',
				upgrade_commands: [
					{ key: 'docker_pull', command: 'docker pull ghcr.io/javinizer/javinizer-go:latest' },
					{ key: 'docker_compose', command: 'docker compose pull && docker compose up -d' },
				],
				prerelease: false,
				latest: 'v1.1.0',
			}),
		);
		await waitFor(() => {
			expect(docker.container.textContent).toContain('Running in Docker');
			expect(
				docker.container.querySelector('[data-upgrade-command="docker_pull"]')?.textContent,
			).toContain('docker pull ghcr.io/javinizer/javinizer-go:latest');
			expect(
				docker.container.querySelector('[data-upgrade-command="docker_compose"]')?.textContent,
			).toContain('docker compose pull && docker compose up -d');
			expect(docker.container.querySelector('pre')).toBeNull();
			expect(docker.container.querySelectorAll('span.bg-amber-500\\/15')).toHaveLength(0);
			const link = docker.container.querySelector('a[href*="releases/tag/v1.1.0"]');
			expect(link?.getAttribute('target')).toBe('_blank');
			expect(link?.getAttribute('rel')).toBe('noopener noreferrer');
		});
		mockCheckVersion.mockResolvedValue(makeStatus());
		let checkBtn: HTMLButtonElement | null = null;
		await waitFor(() => {
			checkBtn =
				Array.from(
					docker.container.querySelectorAll<HTMLButtonElement>('[role="dialog"] button'),
				).find((b) => b.textContent?.includes('Check again')) ?? null;
			expect(checkBtn).toBeTruthy();
		});
		await fireEvent.click(checkBtn!);
		await waitFor(() => expect(mockCheckVersion).toHaveBeenCalled());
	});

	it.each([true, false])('desktop upgrade button handles success=%s', async (success) => {
		if (success) mockUpgradeDesktop.mockResolvedValue({ status: 'relaunching', version: 'v1.2.0' });
		else mockUpgradeDesktop.mockRejectedValue(new Error('a bundle upgrade is already in progress'));
		const errorSpy = vi.spyOn(toastStore, 'error');
		const { container } = await openPopover(
			makeStatus({ install_environment: 'desktop', prerelease: false, latest: 'v1.2.0' }),
		);
		let upgradeBtn: HTMLButtonElement | null = null;
		await waitFor(() => {
			upgradeBtn = container.querySelector('button[aria-label="Update and restart"]');
			expect(upgradeBtn).toBeTruthy();
			expect(container.textContent).toContain('Update & restart');
			expect(container.querySelector('a[href*="releases"]')).toBeNull();
			expect(container.querySelector('[data-upgrade-commands]')).toBeNull();
		});
		await fireEvent.click(upgradeBtn!);
		await waitFor(() =>
			expect(mockUpgradeDesktop).toHaveBeenCalledExactlyOnceWith({ force: false }),
		);
		if (success) {
			await waitFor(() => {
				expect(container.textContent).toContain('Restarting');
				expect(upgradeBtn!.hasAttribute('disabled')).toBe(true);
			});
		} else {
			await waitFor(() => {
				expect(errorSpy).toHaveBeenCalledWith(
					expect.stringContaining('a bundle upgrade is already in progress'),
				);
				expect(container.textContent).toContain('Update & restart');
				expect(upgradeBtn!.hasAttribute('disabled')).toBe(false);
			});
		}
	});
});
