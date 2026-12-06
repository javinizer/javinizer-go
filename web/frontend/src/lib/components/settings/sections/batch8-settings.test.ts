import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, waitFor } from '@testing-library/svelte';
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
		getVersionStatus: vi.fn().mockResolvedValue({
			current: 'v1.0.0',
			update_available: false,
			source: 'disabled',
		}),
		checkVersion: vi.fn(),
	},
}));

vi.mock('svelte/transition', () => ({
	fade: () => ({ duration: 0 }),
	fly: () => ({ duration: 0 }),
	scale: () => ({ duration: 0 }),
	slide: () => ({ duration: 0 }),
}));

if (typeof Element !== 'undefined' && !Element.prototype.animate) {
	// eslint-disable-next-line @typescript-eslint/no-explicit-any
	(Element.prototype as any).animate = () => ({
		cancel() {},
		finish() {},
		onfinish: null,
	});
}

afterEach(cleanup);

function makeConfig(): SettingsConfig {
	return {
		server: { host: 'localhost', port: 8765 },
		system: {
			temp_dir: 'data/temp',
			version_check_enabled: false,
			version_check_interval_hours: 24,
			image_cache_enabled: true,
			image_cache_ttl_hours: 168,
			image_cache_max_size_mb: 512,
		},
		database: { type: 'sqlite', dsn: 'data/javinizer.db' },
		metadata: {
			ignore_genres: ['Sample'],
			required_fields: ['id'],
			actress_database: {
				enabled: true,
				auto_add: false,
				convert_alias: false,
				collision_policy: 'block',
			},
			tag_database: { enabled: false },
			nfo: { enabled: true, tag: ['<SET>'], credits: ['Director A'] },
		},
		output: {
			operation_mode: 'organize',
			subtitle_extensions: ['.srt'],
		},
		file_matching: {
			extensions: ['.mp4', '.mkv'],
			min_size_mb: 0,
			exclude_patterns: [],
			regex_enabled: false,
			regex_pattern: '',
		},
	} as unknown as SettingsConfig;
}

async function expand(container: HTMLElement) {
	const btn = container.querySelector('button[aria-expanded="false"]') as HTMLButtonElement | null;
	if (btn) {
		await fireEvent.click(btn);
		await waitFor(() => expect(btn.getAttribute('aria-expanded')).toBe('true'));
	}
}

describe('P1-52 comma-separated settings inputs preserve commas and spaces while typing', () => {
	it('preserves trailing commas and spaces in DatabaseSettingsSection', async () => {
		const config = makeConfig();
		const view = render(DatabaseSettingsSection, {
			config,
			inputClass: 'w-full',
			selectClass: 'w-full',
		});
		await expand(view.container);

		const ignoreInput = view.getByLabelText(
			m.settings_database_ignore_genres_label(),
		) as HTMLInputElement;
		await fireEvent.input(ignoreInput, { target: { value: 'Sample, Big ' } });
		expect(ignoreInput.value).toBe('Sample, Big ');
		expect(config.metadata.ignore_genres).toEqual(['Sample', 'Big']);

		await fireEvent.input(ignoreInput, { target: { value: 'Sample, Big Title,' } });
		expect(ignoreInput.value).toBe('Sample, Big Title,');
		expect(config.metadata.ignore_genres).toEqual(['Sample', 'Big Title']);

		await fireEvent.blur(ignoreInput);
		expect(ignoreInput.value).toBe('Sample, Big Title');
	});

	it('preserves trailing commas and spaces in FileOperationsSettingsSection', async () => {
		const config = makeConfig();
		const view = render(FileOperationsSettingsSection, { config });
		await expand(view.container);

		const input = view.getByLabelText(m.settings_file_ops_subtitle_ext_label()) as HTMLInputElement;
		await fireEvent.input(input, { target: { value: '.srt, ' } });
		expect(input.value).toBe('.srt, ');
		expect(config.output.subtitle_extensions).toEqual(['.srt']);
	});

	it('preserves trailing commas and spaces in NfoSettingsSection', async () => {
		const config = makeConfig();
		const view = render(NfoSettingsSection, { config });
		await expand(view.container);

		const tagInput = view.getByLabelText(m.settings_nfo_tag_template_label()) as HTMLInputElement;
		await fireEvent.input(tagInput, { target: { value: '<SET>, ' } });
		expect(tagInput.value).toBe('<SET>, ');
		expect(config.metadata.nfo?.tag).toEqual(['<SET>']);

		const creditsInput = view.getByLabelText(m.settings_nfo_credits_label()) as HTMLInputElement;
		await fireEvent.input(creditsInput, { target: { value: 'Director A, Writer ' } });
		expect(creditsInput.value).toBe('Director A, Writer ');
		expect(config.metadata.nfo?.credits).toEqual(['Director A', 'Writer']);
	});

	it('preserves trailing commas and spaces in ProfileMetadataRulesSection', async () => {
		const config = makeConfig();
		const view = render(ProfileMetadataRulesSection, {
			config,
			selectClass: 'w-full',
		});
		await expand(view.container);

		const reqInput = view.getByLabelText(
			m.settings_database_required_fields_label(),
		) as HTMLInputElement;
		await fireEvent.input(reqInput, { target: { value: 'id, title, ' } });
		expect(reqInput.value).toBe('id, title, ');
		expect(config.metadata.required_fields).toEqual(['id', 'title']);
	});
});

describe('P2-86 ServerSettingsSection temp_dir preserves absolute paths', () => {
	it('keeps leading slash for absolute temp_dir paths like /javinizer/temp', async () => {
		const config = makeConfig();
		const view = render(ServerSettingsSection, {
			config,
			inputClass: 'w-full',
			selectClass: 'w-full',
		});
		await expand(view.container);

		const input = view.container.querySelector('#system-temp-dir') as HTMLInputElement;
		await fireEvent.input(input, { target: { value: '/javinizer/temp' } });
		expect(config.system.temp_dir).toBe('/javinizer/temp');

		await fireEvent.input(input, { target: { value: '/javinizer/../temp/' } });
		expect(config.system.temp_dir).toBe('/javinizer/temp/');
		await fireEvent.blur(input);
		expect(config.system.temp_dir).toBe('/javinizer/temp');
	});
});

describe('P3-17 FileMatchingSettingsSection filters empty extensions', () => {
	it('drops empty segments from comma-separated extensions', async () => {
		const config = makeConfig();
		const view = render(FileMatchingSettingsSection, {
			config,
			inputClass: 'w-full',
			selectClass: 'w-full',
		});
		await expand(view.container);

		const input = view.container.querySelector('#file-extensions') as HTMLInputElement;
		await fireEvent.change(input, { target: { value: '.mp4, , .mkv, ' } });
		expect(config.file_matching.extensions).toEqual(['.mp4', '.mkv']);

		await fireEvent.change(input, { target: { value: '   ' } });
		expect(config.file_matching.extensions).toEqual([]);
	});
});

describe('P3-19 modals close on Escape even when focus is inside the dialog', () => {
	it('closes RevertConfirmationModal on Escape pressed inside dialog', async () => {
		const onCancel = vi.fn();
		const view = render(RevertConfirmationModal, {
			open: true,
			mode: 'batch',
			targetId: 'job-1',
			fileCount: 2,
			onConfirm: async () => {},
			onCancel,
		});
		const dialog = view.getByRole('dialog');
		await fireEvent.keyDown(dialog, { key: 'Escape' });
		expect(onCancel).toHaveBeenCalledTimes(1);
	});

	it('closes TokenDisplayModal on Escape pressed inside dialog', async () => {
		const onClose = vi.fn();
		const view = render(TokenDisplayModal, {
			tokenResponse: {
				id: 'tok-1',
				name: 'CI',
				token: 'jav_secret_token',
				created_at: '2026-01-01T00:00:00Z',
			},
			onClose,
		});
		const dialog = view.getByRole('dialog');
		await fireEvent.keyDown(dialog, { key: 'Escape' });
		expect(onClose).toHaveBeenCalledTimes(1);
	});
});
