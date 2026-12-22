import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { createTestQueryClient } from '$lib/test-setup';
import { makeBaseConfig, makeProfile as makeBaseProfile } from '$lib/test-fixtures';
import { cleanup, fireEvent, render, waitFor, within } from '@testing-library/svelte';
import type { QueryClient } from '@tanstack/svelte-query';
import QueryClientWrapper from '$lib/components/QueryClientWrapper.svelte';
import { apiClient } from '$lib/api/client';
import { toastStore } from '$lib/stores/toast';
import { confirmDialog } from '$lib/stores/dialog.svelte';
import { saveYamlFile } from '$lib/utils/download';
import * as m from '$lib/paraglide/messages';
import type { Config, ProfileResponse } from '$lib/api/types';
import SettingsPage from './+page.svelte';

vi.mock('$lib/api/client', () => ({
	apiClient: {
		getConfig: vi.fn(),
		getAvailableScrapers: vi.fn(),
		getVersionStatus: vi.fn(),
		listTokens: vi.fn(),
		r18dev: { getDumpStatus: vi.fn() },
		autocompletePath: vi.fn(),
		listProfiles: vi.fn(),
		getProfile: vi.fn(),
		createProfile: vi.fn(),
		updateProfile: vi.fn(),
		deleteProfile: vi.fn(),
		exportProfile: vi.fn(),
		importProfile: vi.fn(),
	},
}));
vi.mock('$lib/stores/toast', () => ({
	toastStore: { success: vi.fn(), error: vi.fn(), warning: vi.fn(), info: vi.fn() },
}));
vi.mock('$lib/stores/dialog.svelte', () => ({ confirmDialog: vi.fn() }));
vi.mock('$lib/utils/download', () => ({ saveYamlFile: vi.fn() }));
vi.mock('$app/stores', async () => {
	const { writable } = await import('svelte/store');
	return { page: writable({ url: { pathname: '/settings' } }) };
});
vi.mock('$app/navigation', () => ({
	goto: vi.fn(),
	invalidate: vi.fn(),
	invalidateAll: vi.fn(),
	replaceState: vi.fn(),
}));
vi.mock('svelte/transition', () => ({
	fly: () => ({ duration: 0 }),
	fade: () => ({ duration: 0 }),
	slide: () => ({ duration: 0 }),
	scale: () => ({ duration: 0 }),
}));

const pageStore = (await import('$app/stores')).page as unknown as {
	set: (value: {
		url: { pathname: string; searchParams?: URLSearchParams; toString?: () => string };
	}) => void;
};

const editorBaseConfig = (): Config =>
	makeBaseConfig({
		webui: { default_review_view: 'grid', favorites: { genre: [] } },
		scrapers: {
			flaresolverr: { enabled: true },
			browser: { enabled: true },
			proxy: {
				enabled: false,
				profiles: { main: { url: 'http://127.0.0.1:8080', username: '', password: '' } },
			},
			r18dev: {
				enabled: true,
				language: 'en',
				timeout: 30,
				rate_limit: 500,
				retry_count: 3,
				user_agent: 'R18-UA',
				use_flaresolverr: false,
				use_browser: false,
			},
		},
		metadata: {
			priority: { title: ['dmm', 'r18dev'] },
			actress_database: { convert_alias: false },
			translation: {
				deepl: { api_key: '' },
				google: { api_key: '' },
				openai_compatible: { api_key: '', model: '' },
				anthropic: { api_key: '', model: '' },
			},
		},
		output: { download_proxy: { enabled: false } },
	});

const makeProfile = (overrides: Partial<ProfileResponse> = {}): ProfileResponse =>
	makeBaseProfile({
		slug: 'anime-4k',
		description: 'High quality anime workflow',
		default_apply_plan: {
			version: 1,
			video_operation: 'organize',
			nfo_output: 'write',
			media_policy: 'missing',
		},
		selected_scrapers: ['dmm'],
		effective_config: editorBaseConfig(),
		...overrides,
	});

const AVAILABLE_SCRAPERS = {
	scrapers: [
		{
			name: 'r18dev',
			display_title: 'R18.dev',
			enabled: true,
			options: [
				{
					key: 'language',
					label: 'Language',
					description: 'Metadata language',
					type: 'select',
					default: 'en',
					choices: [
						{ value: 'en', label: 'English' },
						{ value: 'ja', label: 'Japanese' },
					],
				},
				{ key: 'user_agent', label: 'User-Agent', description: 'UA override', type: 'string' },
				{ key: 'proxy.enabled', label: 'Proxy Enabled', description: 'Use proxy', type: 'boolean' },
				{ key: 'proxy.profile', label: 'Proxy Profile', description: 'Profile', type: 'select' },
				{
					key: 'download_proxy.enabled',
					label: 'DL Proxy',
					description: 'DL proxy',
					type: 'boolean',
				},
			],
		},
		{
			name: 'dmm',
			display_title: 'DMM/Fanza',
			enabled: true,
			options: [
				{ key: 'use_browser', label: 'Use Browser', description: 'Use browser', type: 'boolean' },
				{
					key: 'scrape_actress',
					label: 'Scrape Actress',
					description: 'Scrape actress',
					type: 'boolean',
				},
				{
					key: 'placeholder_threshold',
					label: 'Placeholder Threshold',
					description: 'KB threshold',
					type: 'number',
					default: 10,
				},
				{ key: 'api_key', label: 'API Key', description: 'Secret key', type: 'password' },
				{ key: 'base_url', label: 'Base URL', description: 'Endpoint', type: 'string' },
				{ key: 'cookies', label: 'Cookies', description: 'Session cookies', type: 'string' },
				{ key: 'proxy.enabled', label: 'Proxy Enabled', description: 'Use proxy', type: 'boolean' },
			],
		},
	],
};

let client: QueryClient;

beforeEach(() => {
	vi.resetAllMocks();
	pageStore.set({ url: { pathname: '/settings' } });
	client = createTestQueryClient({
		defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
	});
	vi.mocked(apiClient.getConfig).mockResolvedValue(editorBaseConfig());
	vi.mocked(apiClient.getAvailableScrapers).mockResolvedValue(AVAILABLE_SCRAPERS);
	vi.mocked(apiClient.getVersionStatus).mockResolvedValue({
		current: 'v1.6.4',
		update_available: false,
		source: 'disabled',
	} as never);
	vi.mocked(apiClient.listTokens).mockResolvedValue({ tokens: [], count: 0 });
	vi.mocked(apiClient.r18dev.getDumpStatus).mockResolvedValue({
		present: false,
		running: false,
		enabled: false,
		path: '',
	});
	vi.mocked(apiClient.autocompletePath).mockResolvedValue({
		total: 0,
		input_path: '',
		base_path: '',
		suggestions: [],
	});
	vi.mocked(apiClient.listProfiles).mockResolvedValue({ profiles: [], total: 0 });
	vi.mocked(confirmDialog).mockResolvedValue(true);
	vi.mocked(saveYamlFile).mockResolvedValue({ saved: true });
});

afterEach(() => {
	cleanup();
	client.clear();
});

const renderPage = () =>
	render(SettingsPage, {}, { wrapper: QueryClientWrapper, wrapperProps: { client } });

async function selectProfile(view: ReturnType<typeof renderPage>, id = 'prof-1') {
	const select = (await view.findByLabelText(m.settings_profile_label())) as HTMLSelectElement;
	await fireEvent.change(select, { target: { value: id } });
	await view.findByText(m.settings_profile_basics_title());
	return select;
}

describe('Settings Profile Editor', () => {
	it('preserves Default mode, switches to custom profile mode, filters secret/server options, and returns to Default', async () => {
		const effective = editorBaseConfig();
		effective.output!.folder_format = '<ID> [4K]';
		const p1 = makeProfile({
			overrides: { output: { folder_format: '<ID> [4K]' } },
			overridden_sections: ['output'],
			effective_config: effective,
		});
		vi.mocked(apiClient.listProfiles).mockResolvedValue({ profiles: [p1], total: 1 });
		vi.mocked(apiClient.getProfile).mockResolvedValue(p1);

		const view = renderPage();
		const profileSelect = (await view.findByLabelText(
			m.settings_profile_label(),
		)) as HTMLSelectElement;
		expect(profileSelect.value).toBe('default');
		await view.findByRole('button', { name: new RegExp(m.settings_server_title()) });
		expect(
			view.getByRole('button', { name: new RegExp(m.settings_security_title()) }),
		).toBeTruthy();
		expect(view.getByRole('button', { name: new RegExp(m.settings_proxy_title()) })).toBeTruthy();
		expect(view.queryByText(m.settings_profile_basics_title())).toBeNull();
		expect(view.queryByRole('button', { name: m.settings_profile_export_yaml() })).toBeNull();
		expect(view.queryByRole('button', { name: m.settings_profile_delete() })).toBeNull();

		await selectProfile(view);
		expect(apiClient.getProfile).toHaveBeenCalledWith('prof-1', true);
		expect(apiClient.getAvailableScrapers).toHaveBeenCalledWith('prof-1');
		for (const hidden of [
			m.settings_server_title(),
			m.settings_security_title(),
			m.settings_proxy_title(),
			m.settings_database_title(),
			m.settings_browser_title(),
			m.settings_performance_title(),
		]) {
			expect(view.queryByRole('button', { name: new RegExp(hidden) })).toBeNull();
		}
		expect(view.getByRole('button', { name: m.settings_profile_export_yaml() })).toBeTruthy();
		expect(view.getByRole('button', { name: m.settings_profile_delete() })).toBeTruthy();

		await fireEvent.click(
			view.getByRole('button', { name: new RegExp(m.settings_scraper_title()) }),
		);
		expect(view.getByText(m.settings_profile_scraper_defaults_note())).toBeTruthy();
		expect(view.queryByText(m.settings_scraper_proxy_note())).toBeNull();
		expect(view.getByLabelText(m.settings_scrape_actress_global_label())).toBeTruthy();

		await fireEvent.click(view.getByText('DMM/Fanza').closest('[role="button"]')!);
		expect(view.getByLabelText('Use Browser')).toBeTruthy();
		expect(view.getByLabelText('Placeholder Threshold')).toBeTruthy();
		expect(view.queryByText(m.settings_scraper_proxy_routing())).toBeNull();
		for (const secret of ['API Key', 'Base URL', 'Cookies']) {
			expect(view.queryByLabelText(secret)).toBeNull();
		}

		await fireEvent.click(view.getByText('R18.dev').closest('[role="button"]')!);
		expect(view.getByLabelText('Language')).toBeTruthy();
		expect(view.queryByLabelText('User-Agent')).toBeNull();

		await fireEvent.click(
			view.getByRole('button', { name: new RegExp(m.settings_translation_title()) }),
		);
		expect(view.getByText(m.settings_profile_translation_inherited_note())).toBeTruthy();
		expect(view.getByLabelText(m.settings_translation_provider_label())).toBeTruthy();
		expect(view.getByLabelText(m.settings_translation_source_language_label())).toBeTruthy();
		expect(view.getByLabelText(m.settings_translation_target_language_label())).toBeTruthy();
		for (const hidden of [
			m.settings_translation_api_key_label(),
			m.settings_translation_base_url_label(),
			m.settings_translation_timeout_label(),
		]) {
			expect(view.queryByLabelText(hidden)).toBeNull();
		}

		await fireEvent.change(profileSelect, { target: { value: 'default' } });
		await view.findByRole('button', { name: new RegExp(m.settings_server_title()) });
		expect(view.queryByText(m.settings_profile_basics_title())).toBeNull();
	});

	it('resolves ?profile= slug query param and handles missing ?profile= cleanly', async () => {
		const p1 = makeProfile();
		vi.mocked(apiClient.listProfiles).mockResolvedValue({ profiles: [p1], total: 1 });
		vi.mocked(apiClient.getProfile).mockResolvedValue(p1);
		pageStore.set({
			url: {
				pathname: '/settings',
				searchParams: new URLSearchParams('profile=anime-4k'),
				toString: () => 'http://localhost/settings?profile=anime-4k',
			},
		});

		const view = renderPage();
		await view.findByText(m.settings_profile_basics_title());
		expect(apiClient.getProfile).toHaveBeenCalledWith('prof-1', true);
		expect((view.getByLabelText(m.settings_profile_label()) as HTMLSelectElement).value).toBe(
			'prof-1',
		);

		cleanup();
		client.clear();
		client = createTestQueryClient({
			defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
		});
		vi.mocked(toastStore.error).mockClear();
		pageStore.set({
			url: {
				pathname: '/settings',
				searchParams: new URLSearchParams('profile=does-not-exist'),
				toString: () => 'http://localhost/settings?profile=does-not-exist',
			},
		});

		const missingView = renderPage();
		await waitFor(() =>
			expect(toastStore.error).toHaveBeenCalledWith(m.settings_profile_not_found(), 5000),
		);
		expect(missingView.getByText(m.settings_profile_not_found())).toBeTruthy();
		expect(
			(missingView.getByLabelText(m.settings_profile_label()) as HTMLSelectElement).value,
		).toBe('default');
	});

	it('shows Overridden badge, resets section to base, validates name, saves sparse overrides, and reloads', async () => {
		const effective = editorBaseConfig();
		effective.output!.folder_format = '<ID> [Custom]';
		const p1 = makeProfile({
			overrides: { output: { folder_format: '<ID> [Custom]' } },
			overridden_sections: ['output'],
			effective_config: effective,
		});
		const updatedProfile = makeProfile({
			name: 'Anime 4K Updated',
			overrides: {
				file_matching: { min_size_mb: 250 },
				metadata: {
					actress_database: { collision_policy: 'auto_keep' },
					tag_database: { enabled: true },
					ignore_genres: ['Sample', 'VR'],
				},
			},
			overridden_sections: ['file_matching', 'metadata'],
		});
		vi.mocked(apiClient.listProfiles).mockResolvedValue({ profiles: [p1], total: 1 });
		vi.mocked(apiClient.getProfile).mockResolvedValue(p1);
		vi.mocked(apiClient.updateProfile).mockResolvedValue(updatedProfile);

		const view = renderPage();
		await selectProfile(view);

		const outputBtn = view.getByRole('button', { name: new RegExp(m.settings_output_title()) });
		const outputSection = outputBtn.closest('section')!;
		expect(within(outputSection).getByText(m.profile_overridden_badge())).toBeTruthy();
		const resetBtn = within(outputSection).getByRole('button', {
			name: m.profile_reset_to_default(),
		});
		await fireEvent.click(outputBtn);
		const folderInput = view.getByLabelText(
			m.settings_output_folder_template_label(),
		) as HTMLInputElement;
		expect(folderInput.value).toBe('<ID> [Custom]');
		await fireEvent.click(resetBtn);
		expect(folderInput.value).toBe('<ID> - <TITLE>');
		expect(within(outputSection).queryByText(m.profile_overridden_badge())).toBeNull();
		expect(
			within(outputSection).queryByRole('button', { name: m.profile_reset_to_default() }),
		).toBeNull();
		expect(view.getByText(m.settings_profile_no_overrides_yet())).toBeTruthy();

		const nameInput = view.getByLabelText(m.settings_profile_name_label()) as HTMLInputElement;
		await fireEvent.input(nameInput, { target: { value: '   ' } });
		await fireEvent.click(view.getByRole('button', { name: m.common_save_changes() }));
		expect(apiClient.updateProfile).not.toHaveBeenCalled();
		expect(toastStore.error).toHaveBeenCalledWith(m.settings_profile_name_required(), 5000);

		await fireEvent.input(nameInput, { target: { value: 'Anime 4K Updated' } });
		await fireEvent.click(
			view.getByRole('button', { name: new RegExp(m.settings_file_matching_title()) }),
		);
		await fireEvent.input(view.getByLabelText(m.settings_file_matching_min_size_label()), {
			target: { value: '250' },
		});
		await fireEvent.click(
			view.getByRole('button', { name: new RegExp(m.settings_profile_metadata_rules_title()) }),
		);
		await fireEvent.change(view.getByLabelText(m.settings_profile_collision_policy_label()), {
			target: { value: 'auto_keep' },
		});
		await fireEvent.click(view.getByLabelText(m.settings_database_tag_enable_label()));
		await fireEvent.input(view.getByLabelText(m.settings_database_ignore_genres_label()), {
			target: { value: 'Sample, VR' },
		});

		await fireEvent.click(view.getByRole('button', { name: m.common_save_changes() }));
		await waitFor(() => expect(apiClient.updateProfile).toHaveBeenCalledTimes(1));
		expect(apiClient.updateProfile).toHaveBeenCalledWith('prof-1', {
			name: 'Anime 4K Updated',
			slug: 'anime-4k',
			description: 'High quality anime workflow',
			source_dir: '/incoming/anime',
			destination_dir: '/library/anime',
			default_apply_plan: p1.default_apply_plan,
			selected_scrapers: ['dmm'],
			overrides: updatedProfile.overrides,
		});
		expect(toastStore.success).toHaveBeenCalledWith(m.settings_profile_saved_toast(), 4000);

		await fireEvent.input(nameInput, { target: { value: 'Unsaved Name' } });
		vi.mocked(apiClient.getProfile).mockResolvedValueOnce(updatedProfile);
		await fireEvent.click(view.getByRole('button', { name: m.settings_page_reload() }));
		await waitFor(() =>
			expect(toastStore.success).toHaveBeenCalledWith(m.settings_profile_reloaded_toast(), 4000),
		);
		expect(nameInput.value).toBe('Anime 4K Updated');
	});

	it('supports Create, Duplicate, Import YAML, Export YAML, and Delete profile flows', async () => {
		const p1 = makeProfile();
		const p2 = makeProfile({
			id: 'prof-2',
			slug: 'hd-clean',
			name: 'HD Clean',
			description: 'Clean HD profile',
		});
		const p3 = makeProfile({ id: 'prof-3', slug: 'hd-clean-copy', name: 'HD Clean Copy' });
		const p4 = makeProfile({ id: 'prof-4', slug: 'imported-yaml', name: 'Imported YAML' });
		const byId = new Map([p1, p2, p3, p4].map((p) => [p.id, p]));

		vi.mocked(apiClient.listProfiles)
			.mockResolvedValueOnce({ profiles: [p1], total: 1 })
			.mockResolvedValueOnce({ profiles: [p1, p2], total: 2 })
			.mockResolvedValueOnce({ profiles: [p1, p2, p3], total: 3 })
			.mockResolvedValueOnce({ profiles: [p1, p2, p3, p4], total: 4 })
			.mockResolvedValueOnce({ profiles: [p1, p2, p3], total: 3 });
		vi.mocked(apiClient.getProfile).mockImplementation(async (id) => byId.get(id) ?? p1);
		vi.mocked(apiClient.createProfile).mockResolvedValueOnce(p2).mockResolvedValueOnce(p3);
		vi.mocked(apiClient.importProfile).mockResolvedValueOnce(p4);
		vi.mocked(apiClient.exportProfile).mockResolvedValueOnce(
			'slug: imported-yaml\nname: Imported YAML\n',
		);
		vi.mocked(apiClient.deleteProfile).mockResolvedValueOnce(undefined);

		const view = renderPage();
		await view.findByLabelText(m.settings_profile_label());

		await fireEvent.click(view.getByRole('button', { name: m.settings_profile_new() }));
		const createDialog = view.getByRole('dialog');
		await fireEvent.input(within(createDialog).getByLabelText(m.settings_profile_name_label()), {
			target: { value: 'HD Clean' },
		});
		await fireEvent.input(within(createDialog).getByLabelText(m.settings_profile_slug_label()), {
			target: { value: 'hd-clean' },
		});
		await fireEvent.input(
			within(createDialog).getByLabelText(m.settings_profile_description_label()),
			{
				target: { value: 'Clean HD profile' },
			},
		);
		await fireEvent.click(
			within(createDialog).getByRole('button', { name: m.settings_profile_modal_create_submit() }),
		);
		await waitFor(() =>
			expect(apiClient.createProfile).toHaveBeenCalledWith({
				name: 'HD Clean',
				slug: 'hd-clean',
				description: 'Clean HD profile',
			}),
		);
		await waitFor(() =>
			expect((view.getByLabelText(m.settings_profile_name_label()) as HTMLInputElement).value).toBe(
				'HD Clean',
			),
		);
		expect(toastStore.success).toHaveBeenCalledWith(m.settings_profile_created_toast(), 4000);

		await fireEvent.click(view.getByRole('button', { name: m.settings_profile_duplicate() }));
		const dupDialog = view.getByRole('dialog');
		expect(
			(
				within(dupDialog).getByLabelText(
					m.settings_profile_modal_clone_from_label(),
				) as HTMLSelectElement
			).value,
		).toBe('prof-2');
		await fireEvent.click(
			within(dupDialog).getByRole('button', { name: m.settings_profile_modal_create_submit() }),
		);
		await waitFor(() =>
			expect(apiClient.createProfile).toHaveBeenLastCalledWith({
				name: 'HD Clean Copy',
				description: 'Clean HD profile',
				clone_from: 'prof-2',
			}),
		);
		await waitFor(() =>
			expect((view.getByLabelText(m.settings_profile_name_label()) as HTMLInputElement).value).toBe(
				'HD Clean Copy',
			),
		);

		await fireEvent.click(view.getByRole('button', { name: m.settings_profile_import_yaml() }));
		const importDialog = view.getByRole('dialog');
		const yamlFile = new File(['slug: imported-yaml\nname: Imported YAML\n'], 'profile.yaml', {
			type: 'application/x-yaml',
		});
		await fireEvent.change(
			within(importDialog).getByLabelText(m.settings_profile_modal_import_file_label()),
			{ target: { files: [yamlFile] } },
		);
		await waitFor(() =>
			expect(
				(
					within(importDialog).getByLabelText(
						m.settings_profile_modal_import_yaml_label(),
					) as HTMLTextAreaElement
				).value,
			).toContain('imported-yaml'),
		);
		await fireEvent.click(
			within(importDialog).getByRole('button', { name: m.settings_profile_modal_import_submit() }),
		);
		await waitFor(() =>
			expect(apiClient.importProfile).toHaveBeenCalledWith(
				'slug: imported-yaml\nname: Imported YAML\n',
			),
		);
		await waitFor(() =>
			expect((view.getByLabelText(m.settings_profile_name_label()) as HTMLInputElement).value).toBe(
				'Imported YAML',
			),
		);
		expect(toastStore.success).toHaveBeenCalledWith(m.settings_profile_imported_toast(), 4000);

		await fireEvent.click(view.getByRole('button', { name: m.settings_profile_export_yaml() }));
		await waitFor(() => expect(apiClient.exportProfile).toHaveBeenCalledWith('prof-4'));
		expect(saveYamlFile).toHaveBeenCalledWith(
			'imported-yaml.yaml',
			'slug: imported-yaml\nname: Imported YAML\n',
		);
		expect(toastStore.success).toHaveBeenCalledWith(m.settings_profile_exported_toast(), 4000);

		vi.mocked(confirmDialog).mockResolvedValueOnce(false);
		await fireEvent.click(view.getByRole('button', { name: m.settings_profile_delete() }));
		await waitFor(() => expect(confirmDialog).toHaveBeenCalledTimes(1));
		expect(apiClient.deleteProfile).not.toHaveBeenCalled();

		vi.mocked(confirmDialog).mockResolvedValueOnce(true);
		await fireEvent.click(view.getByRole('button', { name: m.settings_profile_delete() }));
		await waitFor(() => expect(apiClient.deleteProfile).toHaveBeenCalledWith('prof-4'));
		await view.findByRole('button', { name: new RegExp(m.settings_server_title()) });
		expect((view.getByLabelText(m.settings_profile_label()) as HTMLSelectElement).value).toBe(
			'default',
		);
		expect(toastStore.success).toHaveBeenCalledWith(m.settings_profile_deleted_toast(), 4000);
	});

	it('tracks scraper/translation overrides, hides non-overridable expanders, and resets scrapers cleanly', async () => {
		vi.mocked(apiClient.getAvailableScrapers).mockResolvedValue({
			scrapers: [
				...AVAILABLE_SCRAPERS.scrapers,
				{
					name: 'fc2',
					display_title: 'FC2',
					enabled: false,
					options: [
						{ key: 'user_agent', label: 'User-Agent', description: 'UA', type: 'string' },
						{ key: 'proxy.enabled', label: 'Proxy', description: 'Proxy', type: 'boolean' },
					],
				},
			],
		});
		const base = editorBaseConfig();
		base.scrapers!.fc2 = {
			enabled: false,
			language: 'ja',
			timeout: 30,
			rate_limit: 0,
			retry_count: 0,
			user_agent: '',
			use_flaresolverr: false,
			use_browser: false,
		};
		vi.mocked(apiClient.getConfig).mockResolvedValue(base);
		const p1 = makeProfile({ effective_config: structuredClone(base) });
		vi.mocked(apiClient.listProfiles).mockResolvedValue({ profiles: [p1], total: 1 });
		vi.mocked(apiClient.getProfile).mockResolvedValue(p1);
		vi.mocked(apiClient.updateProfile).mockResolvedValue(p1);

		const view = renderPage();
		await selectProfile(view);

		const scraperBtn = view.getByRole('button', { name: new RegExp(m.settings_scraper_title()) });
		const scraperSection = scraperBtn.closest('section')!;
		await fireEvent.click(scraperBtn);

		const fc2Row = view.getByText('FC2').closest('[role="button"]')!;
		const fc2Checkbox = fc2Row.querySelector('input[type="checkbox"]') as HTMLInputElement;
		await fireEvent.click(fc2Checkbox);
		expect(within(fc2Row as HTMLElement).queryByRole('button')).toBeNull();

		const scrapeActressToggle = view.getByLabelText(
			m.settings_scrape_actress_global_label(),
		) as HTMLInputElement;
		await fireEvent.click(scrapeActressToggle);
		expect(scrapeActressToggle.checked).toBe(false);

		await fireEvent.click(view.getByText('R18.dev').closest('[role="button"]')!);
		await fireEvent.change(view.getByLabelText('Language'), { target: { value: 'ja' } });
		expect(within(scraperSection).getByText(m.profile_overridden_badge())).toBeTruthy();

		const translationBtn = view.getByRole('button', {
			name: new RegExp(m.settings_translation_title()),
		});
		const translationSection = translationBtn.closest('section')!;
		await fireEvent.click(translationBtn);
		await fireEvent.click(view.getByLabelText(m.settings_translation_enable_label()));
		await fireEvent.input(view.getByLabelText(m.settings_translation_target_language_label()), {
			target: { value: 'zh' },
		});
		expect(within(translationSection).getByText(m.profile_overridden_badge())).toBeTruthy();

		await fireEvent.click(view.getByRole('button', { name: m.common_save_changes() }));
		await waitFor(() => expect(apiClient.updateProfile).toHaveBeenCalledTimes(1));
		expect(apiClient.updateProfile).toHaveBeenCalledWith(
			'prof-1',
			expect.objectContaining({
				overrides: {
					metadata: { translation: { enabled: true, target_language: 'zh' } },
					scrapers: {
						scrape_actress: false,
						overrides: { fc2: { enabled: true }, r18dev: { language: 'ja' } },
					},
				},
			}),
		);

		await fireEvent.click(
			within(scraperSection).getByRole('button', { name: m.profile_reset_to_default() }),
		);
		expect(scrapeActressToggle.checked).toBe(true);
		expect(fc2Checkbox.checked).toBe(false);
		expect((view.getByLabelText('Language') as HTMLSelectElement).value).toBe('en');
		expect(within(scraperSection).queryByText(m.profile_overridden_badge())).toBeNull();
	});

	it('validates create modal, keeps empty overrides on basics-only save, preserves slug change, and skips cancelled export toast', async () => {
		const { goto } = await import('$app/navigation');
		vi.mocked(goto).mockImplementation(async (url: string | URL) => {
			const parsed = url instanceof URL ? url : new URL(String(url), 'http://localhost');
			pageStore.set({
				url: {
					pathname: parsed.pathname,
					searchParams: parsed.searchParams,
					toString: () => parsed.toString(),
				},
			});
		});

		const p1 = makeProfile({ slug: 'old-slug', name: 'Old Slug Profile' });
		const renamed = makeProfile({ slug: 'new-slug', name: 'Old Slug Profile' });
		vi.mocked(apiClient.listProfiles).mockResolvedValue({ profiles: [p1], total: 1 });
		vi.mocked(apiClient.getProfile).mockResolvedValue(p1);
		vi.mocked(apiClient.updateProfile).mockResolvedValue(renamed);
		vi.mocked(apiClient.exportProfile).mockResolvedValue('slug: new-slug\n');
		vi.mocked(saveYamlFile).mockResolvedValue({ saved: false });

		const view = renderPage();
		await view.findByLabelText(m.settings_profile_label());

		await fireEvent.click(view.getByRole('button', { name: m.settings_profile_new() }));
		const dialog = view.getByRole('dialog');
		await fireEvent.click(
			within(dialog).getByRole('button', { name: m.settings_profile_modal_create_submit() }),
		);
		expect(within(dialog).getByText(m.settings_profile_name_required())).toBeTruthy();
		expect(apiClient.createProfile).not.toHaveBeenCalled();
		await fireEvent.click(within(dialog).getByRole('button', { name: m.common_cancel() }));
		await waitFor(() => expect(view.queryByRole('dialog')).toBeNull());

		await selectProfile(view);
		await fireEvent.input(view.getByLabelText(m.settings_profile_source_dir_label()), {
			target: { value: '/incoming/updated' },
		});
		await fireEvent.input(view.getByLabelText(m.settings_profile_destination_dir_label()), {
			target: { value: '/library/updated' },
		});
		await fireEvent.input(view.getByLabelText(m.settings_profile_slug_label()), {
			target: { value: 'new-slug' },
		});
		await fireEvent.click(view.getByRole('button', { name: m.common_save_changes() }));
		await waitFor(() => expect(apiClient.updateProfile).toHaveBeenCalledTimes(1));
		expect(apiClient.updateProfile).toHaveBeenCalledWith('prof-1', {
			name: 'Old Slug Profile',
			slug: 'new-slug',
			description: 'High quality anime workflow',
			source_dir: '/incoming/updated',
			destination_dir: '/library/updated',
			default_apply_plan: p1.default_apply_plan,
			selected_scrapers: ['dmm'],
			overrides: {},
		});
		expect(toastStore.error).not.toHaveBeenCalled();
		expect((view.getByLabelText(m.settings_profile_label()) as HTMLSelectElement).value).toBe(
			'prof-1',
		);

		vi.mocked(toastStore.success).mockClear();
		await fireEvent.click(view.getByRole('button', { name: m.settings_profile_export_yaml() }));
		await waitFor(() => expect(saveYamlFile).toHaveBeenCalled());
		expect(toastStore.success).not.toHaveBeenCalled();
	});
});
