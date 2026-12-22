import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { createTestQueryClient } from '$lib/test-setup';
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
	toastStore: {
		success: vi.fn(),
		error: vi.fn(),
		warning: vi.fn(),
		info: vi.fn(),
	},
}));

vi.mock('$lib/stores/dialog.svelte', () => ({
	confirmDialog: vi.fn(),
}));

vi.mock('$lib/utils/download', () => ({
	saveYamlFile: vi.fn(),
}));

vi.mock('$app/stores', async () => {
	const { writable } = await import('svelte/store');
	return {
		page: writable({ url: { pathname: '/settings' } }),
	};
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

function makeBaseConfig(): Config {
	return {
		config_version: 3,
		ui: { language: 'en' },
		server: { host: '127.0.0.1', port: 8765 },
		api: {
			security: {
				allowed_directories: ['/videos'],
				denied_directories: [],
				max_files_per_scan: 1000,
				scan_timeout_seconds: 30,
				allowed_origins: [],
				allow_unc: false,
				allowed_unc_servers: [],
				rate_limit: { requests_per_minute: 120 },
				trusted_proxies: [],
				force_secure_cookies: false,
			},
		},
		system: {
			umask: '022',
			version_check_enabled: true,
			version_check_interval_hours: 24,
			temp_dir: 'data/temp',
			image_cache_enabled: true,
			image_cache_ttl_hours: 168,
			image_cache_max_size_mb: 512,
		},
		database: { type: 'sqlite', dsn: 'data/javinizer.db', log_level: 'silent' },
		logging: { level: 'info', format: 'text', output: 'stdout' },
		performance: { max_workers: 5, worker_timeout: 300, buffer_size: 100, update_interval: 100 },
		mediainfo: { cli_enabled: false, cli_path: 'mediainfo', cli_timeout: 30 },
		webui: { default_review_view: 'grid', favorites: { genre: [] } },
		scrapers: {
			user_agent: 'BaseUA/1.0',
			referer: 'https://www.dmm.co.jp/',
			timeout_seconds: 30,
			request_timeout_seconds: 180,
			priority: ['r18dev', 'dmm'],
			scrape_actress: true,
			flaresolverr: {
				enabled: true,
				url: 'http://localhost:8191',
				timeout: 30,
				max_retries: 3,
				session_ttl: 300,
			},
			browser: {
				enabled: true,
				timeout: 30,
				max_retries: 2,
				headless: true,
				stealth_mode: true,
				window_width: 1280,
				window_height: 720,
				slow_mo: 0,
				block_images: false,
				block_css: false,
				debug_visible: false,
			},
			proxy: {
				enabled: true,
				default_profile: 'main',
				profiles: {
					main: { url: 'http://127.0.0.1:8080', username: '', password: '' },
				},
			},
			dmm: {
				enabled: true,
				language: 'en',
				timeout: 30,
				rate_limit: 500,
				retry_count: 3,
				user_agent: 'DMM-UA',
				api_key: 'dmm-secret',
				base_url: 'https://www.dmm.co.jp',
				use_flaresolverr: false,
				use_browser: false,
				scrape_actress: true,
				placeholder_threshold: 10,
				proxy: { enabled: true, profile: 'main' },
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
			priority: {
				title: ['dmm', 'r18dev'],
			},
			nfo: {
				enabled: true,
				per_file: false,
				include_fanart: true,
				include_trailer: true,
				include_stream_details: true,
				include_originalpath: false,
				actress_as_tag: false,
				add_generic_role: false,
				alt_name_role: false,
				use_credited_name: false,
				include_actress_images: true,
				display_title: '[<ID>] <TITLE>',
				filename_template: '<ID>',
				first_name_order: false,
				actress_language_ja: false,
				rating_source: 'r18dev',
				tagline: '',
				unknown_actress_mode: 'skip',
				unknown_actress_text: 'Unknown',
				tag: ['<SET>'],
				credits: [],
			},
			ignore_genres: ['Sample'],
			required_fields: ['id', 'title'],
			translation: {
				enabled: false,
				provider: 'openai',
				source_language: 'ja',
				target_language: 'en',
				timeout_seconds: 60,
				apply_to_primary: true,
				overwrite_existing_target: false,
				fields: {
					title: true,
					original_title: false,
					description: true,
					director: true,
					maker: true,
					label: true,
					series: true,
					genres: true,
					actresses: true,
				},
				openai: {
					base_url: 'https://api.openai.com/v1',
					api_key: 'sk-secret',
					model: 'gpt-4o-mini',
				},
				deepl: { mode: 'free', base_url: '', api_key: '' },
				google: { mode: 'free', base_url: '', api_key: '' },
				openai_compatible: { base_url: 'http://localhost:11434/v1', api_key: '', model: '' },
				anthropic: { base_url: 'https://api.anthropic.com', api_key: '', model: '' },
			},
			actress_database: {
				enabled: true,
				auto_add: true,
				convert_alias: false,
				collision_policy: 'block',
			},
			genre_replacement: { enabled: true, auto_add: false },
			word_replacement: { enabled: false },
			tag_database: { enabled: false },
		},
		file_matching: {
			extensions: ['.mp4', '.mkv'],
			min_size_mb: 100,
			exclude_patterns: ['*-trailer*'],
			regex_enabled: false,
			regex_pattern: '',
		},
		output: {
			folder_format: '<ID> - <TITLE>',
			file_format: '<ID>',
			subfolder_format: [],
			actress_delimiter: ', ',
			max_title_length: 100,
			max_path_length: 240,
			first_name_order: false,
			actress_language_ja: false,
			max_poster_height: 0,
			poster_fallback_mode: 'legacy',
			move_subtitles: false,
			move_files: false,
			subtitle_extensions: ['.srt'],
			operation_mode: 'organize',
			rename_file: true,
			allow_revert: false,
			group_actress: false,
			group_actress_min: 2,
			group_actress_name: '@Group',
			poster_format: '<ID>-poster.jpg',
			fanart_format: '<ID>-fanart.jpg',
			trailer_format: '<ID>-trailer.mp4',
			screenshot_format: 'fanart',
			screenshot_folder: 'extrafanart',
			screenshot_padding: 1,
			actress_folder: '.actors',
			actress_format: '<ACTORNAME>.jpg',
			download_cover: true,
			download_poster: true,
			download_extrafanart: true,
			download_trailer: false,
			download_actress: true,
			download_timeout: 120,
			download_proxy: { enabled: false },
		},
	};
}

function cloneConfig<T>(val: T): T {
	return JSON.parse(JSON.stringify(val)) as T;
}

function makeProfile(overrides: Partial<ProfileResponse> = {}): ProfileResponse {
	const base = makeBaseConfig();
	return {
		id: 'prof-1',
		slug: 'anime-4k',
		name: 'Anime 4K',
		description: 'High quality anime workflow',
		source_dir: '/incoming/anime',
		destination_dir: '/library/anime',
		default_apply_plan: {
			version: 1,
			video_operation: 'organize',
			nfo_output: 'write',
			media_policy: 'missing',
		},
		selected_scrapers: ['dmm'],
		overrides: {},
		overridden_sections: [],
		version: 1,
		created_at: '2026-10-01T00:00:00Z',
		updated_at: '2026-10-01T00:00:00Z',
		effective_config: base,
		...overrides,
	};
}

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
	Object.defineProperty(Element.prototype, 'animate', {
		configurable: true,
		value: () => ({ cancel: vi.fn(), finished: Promise.resolve(), onfinish: null }),
	});
	pageStore.set({ url: { pathname: '/settings' } });
	client = createTestQueryClient({
		defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
	});
	vi.mocked(apiClient.getConfig).mockResolvedValue(makeBaseConfig());
	vi.mocked(apiClient.getAvailableScrapers).mockResolvedValue(AVAILABLE_SCRAPERS);
	vi.mocked(apiClient.getVersionStatus).mockResolvedValue({
		current: 'v1.6.4',
		update_available: false,
		source: 'disabled',
	} as Awaited<ReturnType<typeof apiClient.getVersionStatus>>);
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

function renderPage() {
	return render(SettingsPage, {}, { wrapper: QueryClientWrapper, wrapperProps: { client } });
}

describe('Settings Profile Editor', () => {
	it('preserves Default mode with instance sections and hides custom profile actions', async () => {
		const p1 = makeProfile();
		vi.mocked(apiClient.listProfiles).mockResolvedValue({ profiles: [p1], total: 1 });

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
	});

	it('switches to custom profile mode, hides server/secret sections, and filters scraper/translation options', async () => {
		const effective = makeBaseConfig();
		effective.output!.folder_format = '<ID> [4K]';
		const p1 = makeProfile({
			overrides: { output: { folder_format: '<ID> [4K]' } },
			overridden_sections: ['output'],
			effective_config: effective,
		});
		vi.mocked(apiClient.listProfiles).mockResolvedValue({ profiles: [p1], total: 1 });
		vi.mocked(apiClient.getProfile).mockResolvedValue(p1);

		const view = renderPage();
		await view.findByRole('button', { name: new RegExp(m.settings_server_title()) });

		const profileSelect = view.getByLabelText(m.settings_profile_label()) as HTMLSelectElement;
		await fireEvent.change(profileSelect, { target: { value: 'prof-1' } });

		await view.findByText(m.settings_profile_basics_title());
		expect(apiClient.getProfile).toHaveBeenCalledWith('prof-1', true);
		expect(apiClient.getAvailableScrapers).toHaveBeenCalledWith('prof-1');

		expect(view.queryByRole('button', { name: new RegExp(m.settings_server_title()) })).toBeNull();
		expect(
			view.queryByRole('button', { name: new RegExp(m.settings_security_title()) }),
		).toBeNull();
		expect(view.queryByRole('button', { name: new RegExp(m.settings_proxy_title()) })).toBeNull();
		expect(
			view.queryByRole('button', { name: new RegExp(m.settings_database_title()) }),
		).toBeNull();
		expect(view.queryByRole('button', { name: new RegExp(m.settings_browser_title()) })).toBeNull();
		expect(
			view.queryByRole('button', { name: new RegExp(m.settings_performance_title()) }),
		).toBeNull();

		expect(view.getByRole('button', { name: m.settings_profile_export_yaml() })).toBeTruthy();
		expect(view.getByRole('button', { name: m.settings_profile_delete() })).toBeTruthy();

		const scraperSectionBtn = view.getByRole('button', {
			name: new RegExp(m.settings_scraper_title()),
		});
		await fireEvent.click(scraperSectionBtn);
		expect(view.getByText(m.settings_profile_scraper_defaults_note())).toBeTruthy();
		expect(view.queryByText(m.settings_scraper_proxy_note())).toBeNull();
		expect(view.getByLabelText(m.settings_scrape_actress_global_label())).toBeTruthy();

		const dmmRow = view.getByText('DMM/Fanza').closest('[role="button"]') as HTMLElement;
		await fireEvent.click(dmmRow);
		expect(view.getByLabelText('Use Browser')).toBeTruthy();
		expect(view.getByLabelText('Placeholder Threshold')).toBeTruthy();
		expect(view.queryByText(m.settings_scraper_proxy_routing())).toBeNull();
		expect(view.queryByLabelText('API Key')).toBeNull();
		expect(view.queryByLabelText('Base URL')).toBeNull();
		expect(view.queryByLabelText('Cookies')).toBeNull();

		const r18Row = view.getByText('R18.dev').closest('[role="button"]') as HTMLElement;
		await fireEvent.click(r18Row);
		expect(view.getByLabelText('Language')).toBeTruthy();
		expect(view.queryByLabelText('User-Agent')).toBeNull();

		const translationBtn = view.getByRole('button', {
			name: new RegExp(m.settings_translation_title()),
		});
		await fireEvent.click(translationBtn);
		expect(view.getByText(m.settings_profile_translation_inherited_note())).toBeTruthy();
		expect(view.getByLabelText(m.settings_translation_provider_label())).toBeTruthy();
		expect(view.getByLabelText(m.settings_translation_source_language_label())).toBeTruthy();
		expect(view.getByLabelText(m.settings_translation_target_language_label())).toBeTruthy();
		expect(view.queryByLabelText(m.settings_translation_api_key_label())).toBeNull();
		expect(view.queryByLabelText(m.settings_translation_base_url_label())).toBeNull();
		expect(view.queryByLabelText(m.settings_translation_timeout_label())).toBeNull();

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
		await waitFor(() => {
			expect(toastStore.error).toHaveBeenCalledWith(m.settings_profile_not_found(), 5000);
		});
		expect(missingView.getByText(m.settings_profile_not_found())).toBeTruthy();
		expect(
			(missingView.getByLabelText(m.settings_profile_label()) as HTMLSelectElement).value,
		).toBe('default');
	});

	it('shows Overridden badge and resets section back to base values cleanly', async () => {
		const effective = makeBaseConfig();
		effective.output!.folder_format = '<ID> [Custom]';
		const p1 = makeProfile({
			overrides: { output: { folder_format: '<ID> [Custom]' } },
			overridden_sections: ['output'],
			effective_config: effective,
		});
		vi.mocked(apiClient.listProfiles).mockResolvedValue({ profiles: [p1], total: 1 });
		vi.mocked(apiClient.getProfile).mockResolvedValue(p1);

		const view = renderPage();
		const profileSelect = (await view.findByLabelText(
			m.settings_profile_label(),
		)) as HTMLSelectElement;
		await fireEvent.change(profileSelect, { target: { value: 'prof-1' } });
		await view.findByText(m.settings_profile_basics_title());

		const outputSection = view
			.getByRole('button', { name: new RegExp(m.settings_output_title()) })
			.closest('section') as HTMLElement;
		expect(within(outputSection).getByText(m.profile_overridden_badge())).toBeTruthy();
		const resetBtn = within(outputSection).getByRole('button', {
			name: m.profile_reset_to_default(),
		});

		await fireEvent.click(
			view.getByRole('button', { name: new RegExp(m.settings_output_title()) }),
		);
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
	});

	it('saves profile with sparse computeProfileOverrides and supports reload and name validation', async () => {
		const p1 = makeProfile();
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
		const profileSelect = (await view.findByLabelText(
			m.settings_profile_label(),
		)) as HTMLSelectElement;
		await fireEvent.change(profileSelect, { target: { value: 'prof-1' } });
		await view.findByText(m.settings_profile_basics_title());

		const nameInput = view.getByLabelText(m.settings_profile_name_label()) as HTMLInputElement;
		await fireEvent.input(nameInput, { target: { value: '   ' } });
		await fireEvent.click(view.getByRole('button', { name: m.common_save_changes() }));
		expect(apiClient.updateProfile).not.toHaveBeenCalled();
		expect(toastStore.error).toHaveBeenCalledWith(m.settings_profile_name_required(), 5000);

		await fireEvent.input(nameInput, { target: { value: 'Anime 4K Updated' } });

		await fireEvent.click(
			view.getByRole('button', { name: new RegExp(m.settings_file_matching_title()) }),
		);
		const minSizeInput = view.getByLabelText(
			m.settings_file_matching_min_size_label(),
		) as HTMLInputElement;
		await fireEvent.input(minSizeInput, { target: { value: '250' } });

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
			default_apply_plan: {
				version: 1,
				video_operation: 'organize',
				nfo_output: 'write',
				media_policy: 'missing',
			},
			selected_scrapers: ['dmm'],
			overrides: {
				file_matching: { min_size_mb: 250 },
				metadata: {
					actress_database: { collision_policy: 'auto_keep' },
					tag_database: { enabled: true },
					ignore_genres: ['Sample', 'VR'],
				},
			},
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
		const createdProfile = makeProfile({
			id: 'prof-2',
			slug: 'hd-clean',
			name: 'HD Clean',
			description: 'Clean HD profile',
		});
		const duplicatedProfile = makeProfile({
			id: 'prof-3',
			slug: 'hd-clean-copy',
			name: 'HD Clean Copy',
		});
		const importedProfile = makeProfile({
			id: 'prof-4',
			slug: 'imported-yaml',
			name: 'Imported YAML',
		});

		vi.mocked(apiClient.listProfiles)
			.mockResolvedValueOnce({ profiles: [p1], total: 1 })
			.mockResolvedValueOnce({ profiles: [p1, createdProfile], total: 2 })
			.mockResolvedValueOnce({ profiles: [p1, createdProfile, duplicatedProfile], total: 3 })
			.mockResolvedValueOnce({
				profiles: [p1, createdProfile, duplicatedProfile, importedProfile],
				total: 4,
			})
			.mockResolvedValueOnce({ profiles: [p1, createdProfile, duplicatedProfile], total: 3 });

		vi.mocked(apiClient.getProfile).mockImplementation(async (id: string) => {
			if (id === 'prof-2') return createdProfile;
			if (id === 'prof-3') return duplicatedProfile;
			if (id === 'prof-4') return importedProfile;
			return p1;
		});
		vi.mocked(apiClient.createProfile)
			.mockResolvedValueOnce(createdProfile)
			.mockResolvedValueOnce(duplicatedProfile);
		vi.mocked(apiClient.importProfile).mockResolvedValueOnce(importedProfile);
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
		const fileInput = within(importDialog).getByLabelText(
			m.settings_profile_modal_import_file_label(),
		) as HTMLInputElement;
		await fireEvent.change(fileInput, { target: { files: [yamlFile] } });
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

	it('tracks scraper and translation overrides, hides non-overridable scrapers expanders, and resets scrapers cleanly', async () => {
		const scrapersWithOnlyForbidden = {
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
		};
		vi.mocked(apiClient.getAvailableScrapers).mockResolvedValue(scrapersWithOnlyForbidden);
		const base = makeBaseConfig();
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
		const p1 = makeProfile({ effective_config: cloneConfig(base) });
		vi.mocked(apiClient.listProfiles).mockResolvedValue({ profiles: [p1], total: 1 });
		vi.mocked(apiClient.getProfile).mockResolvedValue(p1);
		vi.mocked(apiClient.updateProfile).mockResolvedValue(p1);

		const view = renderPage();
		const profileSelect = (await view.findByLabelText(
			m.settings_profile_label(),
		)) as HTMLSelectElement;
		await fireEvent.change(profileSelect, { target: { value: 'prof-1' } });
		await view.findByText(m.settings_profile_basics_title());

		const scraperSection = view
			.getByRole('button', { name: new RegExp(m.settings_scraper_title()) })
			.closest('section') as HTMLElement;
		await fireEvent.click(
			view.getByRole('button', { name: new RegExp(m.settings_scraper_title()) }),
		);

		const fc2Checkbox = view
			.getByText('FC2')
			.closest('[role="button"]')
			?.querySelector('input[type="checkbox"]') as HTMLInputElement;
		await fireEvent.click(fc2Checkbox);
		const fc2Row = view.getByText('FC2').closest('[role="button"]') as HTMLElement;
		expect(within(fc2Row).queryByRole('button')).toBeNull();

		const scrapeActressToggle = view.getByLabelText(
			m.settings_scrape_actress_global_label(),
		) as HTMLInputElement;
		await fireEvent.click(scrapeActressToggle);
		expect(scrapeActressToggle.checked).toBe(false);

		const r18Row = view.getByText('R18.dev').closest('[role="button"]') as HTMLElement;
		await fireEvent.click(r18Row);
		await fireEvent.change(view.getByLabelText('Language'), { target: { value: 'ja' } });

		expect(within(scraperSection).getByText(m.profile_overridden_badge())).toBeTruthy();

		const translationSection = view
			.getByRole('button', { name: new RegExp(m.settings_translation_title()) })
			.closest('section') as HTMLElement;
		await fireEvent.click(
			view.getByRole('button', { name: new RegExp(m.settings_translation_title()) }),
		);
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
					metadata: {
						translation: {
							enabled: true,
							target_language: 'zh',
						},
					},
					scrapers: {
						scrape_actress: false,
						overrides: {
							fc2: { enabled: true },
							r18dev: { language: 'ja' },
						},
					},
				},
			}),
		);

		const scraperResetBtn = within(scraperSection).getByRole('button', {
			name: m.profile_reset_to_default(),
		});
		await fireEvent.click(scraperResetBtn);
		expect(scrapeActressToggle.checked).toBe(true);
		expect(fc2Checkbox.checked).toBe(false);
		expect((view.getByLabelText('Language') as HTMLSelectElement).value).toBe('en');
		expect(within(scraperSection).queryByText(m.profile_overridden_badge())).toBeNull();
	});

	it('validates create modal name and keeps empty overrides when only basics change', async () => {
		const p1 = makeProfile();
		vi.mocked(apiClient.listProfiles).mockResolvedValue({ profiles: [p1], total: 1 });
		vi.mocked(apiClient.getProfile).mockResolvedValue(p1);
		vi.mocked(apiClient.updateProfile).mockResolvedValue(p1);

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

		const profileSelect = view.getByLabelText(m.settings_profile_label()) as HTMLSelectElement;
		await fireEvent.change(profileSelect, { target: { value: 'prof-1' } });
		await view.findByText(m.settings_profile_basics_title());

		await fireEvent.input(view.getByLabelText(m.settings_profile_source_dir_label()), {
			target: { value: '/incoming/updated' },
		});
		await fireEvent.input(view.getByLabelText(m.settings_profile_destination_dir_label()), {
			target: { value: '/library/updated' },
		});
		await fireEvent.input(view.getByLabelText(m.settings_profile_slug_label()), {
			target: { value: 'anime-updated' },
		});

		await fireEvent.click(view.getByRole('button', { name: m.common_save_changes() }));
		await waitFor(() => expect(apiClient.updateProfile).toHaveBeenCalledTimes(1));
		expect(apiClient.updateProfile).toHaveBeenCalledWith('prof-1', {
			name: 'Anime 4K',
			slug: 'anime-updated',
			description: 'High quality anime workflow',
			source_dir: '/incoming/updated',
			destination_dir: '/library/updated',
			default_apply_plan: {
				version: 1,
				video_operation: 'organize',
				nfo_output: 'write',
				media_policy: 'missing',
			},
			selected_scrapers: ['dmm'],
			overrides: {},
		});
	});

	it('keeps profile active after slug change and skips export toast when cancelled (P1-57, P3-18)', async () => {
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

		const p1 = makeProfile({ id: 'prof-1', slug: 'old-slug', name: 'Old Slug Profile' });
		const renamed = makeProfile({ id: 'prof-1', slug: 'new-slug', name: 'Old Slug Profile' });
		vi.mocked(apiClient.listProfiles).mockResolvedValue({ profiles: [p1], total: 1 });
		vi.mocked(apiClient.getProfile).mockResolvedValue(p1);
		vi.mocked(apiClient.updateProfile).mockResolvedValue(renamed);
		vi.mocked(apiClient.exportProfile).mockResolvedValue('slug: new-slug\n');
		vi.mocked(saveYamlFile).mockResolvedValue({ saved: false });

		pageStore.set({
			url: {
				pathname: '/settings',
				searchParams: new URLSearchParams('profile=old-slug'),
				toString: () => 'http://localhost/settings?profile=old-slug',
			},
		});

		const view = renderPage();
		await view.findByText(m.settings_profile_basics_title());

		await fireEvent.input(view.getByLabelText(m.settings_profile_slug_label()), {
			target: { value: 'new-slug' },
		});
		await fireEvent.click(view.getByRole('button', { name: m.common_save_changes() }));

		await waitFor(() =>
			expect(toastStore.success).toHaveBeenCalledWith(m.settings_profile_saved_toast(), 4000),
		);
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
