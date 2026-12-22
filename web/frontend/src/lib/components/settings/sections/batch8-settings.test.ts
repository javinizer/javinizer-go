import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, waitFor } from '@testing-library/svelte';
import { makeBaseConfig } from '$lib/test-fixtures';
import DatabaseSettingsSection from './DatabaseSettingsSection.svelte';
import FileOperationsSettingsSection from './FileOperationsSettingsSection.svelte';
import NfoSettingsSection from './NfoSettingsSection.svelte';
import ServerSettingsSection from './ServerSettingsSection.svelte';
import FileMatchingSettingsSection from './FileMatchingSettingsSection.svelte';
import ProfileMetadataRulesSection from '../../../../routes/settings/components/ProfileMetadataRulesSection.svelte';
import RevertConfirmationModal from '$lib/components/RevertConfirmationModal.svelte';
import TokenDisplayModal from '$lib/components/settings/TokenDisplayModal.svelte';
import * as m from '$lib/paraglide/messages';
import type { SettingsConfig } from '$lib/api/types';

vi.mock('$lib/api/client', () => ({
	apiClient: {
		getVersionStatus: vi
			.fn()
			.mockResolvedValue({ current: 'v1.0.0', update_available: false, source: 'disabled' }),
		checkVersion: vi.fn(),
	},
}));
vi.mock('svelte/transition', () => ({
	fade: () => ({ duration: 0 }),
	fly: () => ({ duration: 0 }),
	scale: () => ({ duration: 0 }),
	slide: () => ({ duration: 0 }),
}));
afterEach(cleanup);

const makeConfig = (): SettingsConfig =>
	makeBaseConfig({
		server: { host: 'localhost', port: 8765 },
		system: { temp_dir: 'data/temp', version_check_enabled: false },
		metadata: {
			ignore_genres: ['Sample'],
			required_fields: ['id'],
			actress_database: { auto_add: false, convert_alias: false },
			nfo: { tag: ['<SET>'], credits: ['Director A'] },
		},
		output: { subtitle_extensions: ['.srt'] },
		file_matching: { min_size_mb: 0, exclude_patterns: [] },
	}) as unknown as SettingsConfig;

async function expand(container: HTMLElement) {
	const btn = container.querySelector('button[aria-expanded="false"]') as HTMLButtonElement | null;
	if (btn) {
		await fireEvent.click(btn);
		await waitFor(() => expect(btn.getAttribute('aria-expanded')).toBe('true'));
	}
}

describe('comma-separated settings inputs preserve trailing commas/spaces while typing', () => {
	it.each([
		{
			name: 'DatabaseSettingsSection ignore_genres',
			component: DatabaseSettingsSection,
			props: { inputClass: 'w-full', selectClass: 'w-full' },
			checks: [
				{
					label: () => m.settings_database_ignore_genres_label(),
					steps: [
						['Sample, Big ', ['Sample', 'Big']],
						['Sample, Big Title,', ['Sample', 'Big Title']],
					] as const,
					read: (c: SettingsConfig) => c.metadata.ignore_genres,
					blurVal: 'Sample, Big Title',
				},
			],
		},
		{
			name: 'FileOperationsSettingsSection subtitle_extensions',
			component: FileOperationsSettingsSection,
			props: {},
			checks: [
				{
					label: () => m.settings_file_ops_subtitle_ext_label(),
					steps: [['.srt, ', ['.srt']]] as const,
					read: (c: SettingsConfig) => c.output.subtitle_extensions,
				},
			],
		},
		{
			name: 'NfoSettingsSection tag and credits',
			component: NfoSettingsSection,
			props: {},
			checks: [
				{
					label: () => m.settings_nfo_tag_template_label(),
					steps: [['<SET>, ', ['<SET>']]] as const,
					read: (c: SettingsConfig) => c.metadata.nfo?.tag,
				},
				{
					label: () => m.settings_nfo_credits_label(),
					steps: [['Director A, Writer ', ['Director A', 'Writer']]] as const,
					read: (c: SettingsConfig) => c.metadata.nfo?.credits,
				},
			],
		},
		{
			name: 'ProfileMetadataRulesSection required_fields',
			component: ProfileMetadataRulesSection,
			props: { selectClass: 'w-full' },
			checks: [
				{
					label: () => m.settings_database_required_fields_label(),
					steps: [['id, title, ', ['id', 'title']]] as const,
					read: (c: SettingsConfig) => c.metadata.required_fields,
				},
			],
		},
	])('$name', async ({ component, props, checks }) => {
		const config = makeConfig();
		const view = render(component as never, { config, ...props } as never);
		await expand(view.container);
		for (const check of checks) {
			const input = view.getByLabelText(check.label()) as HTMLInputElement;
			for (const [raw, want] of check.steps) {
				await fireEvent.input(input, { target: { value: raw } });
				expect(input.value).toBe(raw);
				expect(check.read(config)).toEqual(want);
			}
			if ('blurVal' in check && check.blurVal) {
				await fireEvent.blur(input);
				expect(input.value).toBe(check.blurVal);
			}
		}
	});
});

it('preserves absolute temp_dir paths and drops empty file extensions', async () => {
	const config = makeConfig();
	const s1 = render(ServerSettingsSection, { config, inputClass: 'w-full', selectClass: 'w-full' });
	await expand(s1.container);
	const temp = s1.container.querySelector('#system-temp-dir') as HTMLInputElement;
	await fireEvent.input(temp, { target: { value: '/javinizer/temp' } });
	expect(config.system.temp_dir).toBe('/javinizer/temp');
	await fireEvent.input(temp, { target: { value: '/javinizer/../temp/' } });
	expect(config.system.temp_dir).toBe('/javinizer/temp/');
	await fireEvent.blur(temp);
	expect(config.system.temp_dir).toBe('/javinizer/temp');
	s1.unmount();

	const s2 = render(FileMatchingSettingsSection, {
		config,
		inputClass: 'w-full',
		selectClass: 'w-full',
	});
	await expand(s2.container);
	const ext = s2.container.querySelector('#file-extensions') as HTMLInputElement;
	await fireEvent.change(ext, { target: { value: '.mp4, , .mkv, ' } });
	expect(config.file_matching.extensions).toEqual(['.mp4', '.mkv']);
	await fireEvent.change(ext, { target: { value: '   ' } });
	expect(config.file_matching.extensions).toEqual([]);
});

it.each([['RevertConfirmationModal'], ['TokenDisplayModal']] as const)(
	'closes %s on Escape inside dialog',
	async (kind) => {
		const cb = vi.fn();
		const view =
			kind === 'RevertConfirmationModal'
				? render(RevertConfirmationModal, {
						open: true,
						mode: 'batch',
						targetId: 'job-1',
						fileCount: 2,
						onConfirm: async () => {},
						onCancel: cb,
					})
				: render(TokenDisplayModal, {
						tokenResponse: {
							id: 'tok-1',
							name: 'CI',
							token: 'jav_secret_token',
							created_at: '2026-01-01T00:00:00Z',
						},
						onClose: cb,
					});
		await fireEvent.keyDown(view.getByRole('dialog'), { key: 'Escape' });
		expect(cb).toHaveBeenCalledTimes(1);
	},
);
