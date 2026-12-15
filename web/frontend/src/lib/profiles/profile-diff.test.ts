import { describe, expect, it } from 'vitest';
import type { Config, ProfileOverrides, ScraperSettings } from '$lib/api/types';
import {
	computeProfileOverrides,
	getOverriddenSectionNames,
	isProfileSectionOverridden,
	isSubsectionOverridden,
	resetSectionToBase,
} from './profile-diff';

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
		webui: { default_review_view: 'grid', favorites: { genre: ['Drama'] } },
		scrapers: {
			user_agent: 'BaseUA/1.0',
			referer: 'https://www.dmm.co.jp/',
			timeout_seconds: 30,
			request_timeout_seconds: 180,
			priority: ['r18dev', 'dmm'],
			scrape_actress: true,
			flaresolverr: {
				enabled: false,
				url: 'http://localhost:8191',
				timeout: 30,
				max_retries: 3,
				session_ttl: 300,
			},
			browser: {
				enabled: false,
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
					main: { url: 'http://proxy.internal:8080', username: 'u', password: 'secret' },
				},
			},
			dmm: {
				enabled: true,
				language: 'en',
				timeout: 30,
				rate_limit: 500,
				retry_count: 3,
				user_agent: 'DMM-UA',
				base_url: 'https://www.dmm.co.jp',
				api_key: 'dmm-secret-key',
				cookies: { age_check_done: '1' },
				proxy: { enabled: true, profile: 'main' },
				download_proxy: { enabled: true, profile: 'main' },
				use_flaresolverr: false,
				use_browser: false,
				scrape_actress: true,
				respect_retry_after: false,
				placeholder_threshold: 10,
				extra_placeholder_hashes: ['hash-1'],
				scrape_bonus_screens: false,
			},
			javlibrary: {
				enabled: true,
				language: 'en',
				timeout: 30,
				rate_limit: 500,
				retry_count: 3,
				user_agent: 'JavLib-UA',
				use_flaresolverr: false,
				use_browser: false,
				actress_name_overrides: {
					abc123: { source_name: 'Alice Smith', first_name: 'Alice', last_name: 'Smith' },
				},
			},
		},
		metadata: {
			priority: {
				title: ['dmm', 'r18dev'],
				maker: ['r18dev'],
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
				deepl: { mode: 'free', base_url: '', api_key: 'deepl-secret' },
				google: { mode: 'free', base_url: '', api_key: 'google-secret' },
				openai_compatible: {
					base_url: 'http://localhost:11434/v1',
					api_key: 'local-secret',
					model: 'qwen2.5',
				},
				anthropic: {
					base_url: 'https://api.anthropic.com',
					api_key: 'ant-secret',
					model: 'claude-sonnet-4-20250514',
				},
			},
			actress_database: {
				enabled: true,
				auto_add: true,
				convert_alias: true,
				collision_policy: 'block',
			},
			genre_replacement: { enabled: true, auto_add: false },
			word_replacement: { enabled: false },
			tag_database: { enabled: false },
			r18dev_dump: { enabled: false, path: 'data/r18dev.db' },
			offline_scrape_evidence: {
				enabled: false,
				artifact_directory: 'data/evidence',
				max_age_hours: 24,
			},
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
			group_unknown_actress_name: '@Unknown',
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
			download_proxy: { enabled: true, profile: 'main' },
		},
	};
}

function cloneConfig(cfg: Config): Config {
	return JSON.parse(JSON.stringify(cfg)) as Config;
}

describe('computeProfileOverrides', () => {
	it('returns empty overrides when edited config matches base config', () => {
		const base = makeBaseConfig();
		const edited = cloneConfig(base);

		const overrides = computeProfileOverrides(base, edited);

		expect(overrides).toEqual({});
		expect(getOverriddenSectionNames(overrides)).toEqual([]);
	});

	it('captures allowlisted diffs across all four sections', () => {
		const base = makeBaseConfig();
		const edited = cloneConfig(base);

		edited.file_matching!.min_size_mb = 0;
		edited.file_matching!.regex_enabled = true;
		edited.file_matching!.regex_pattern = '([A-Z]+-\\d+)';

		edited.output!.folder_format = '<ID> [4K]';
		edited.output!.operation_mode = 'in-place';
		edited.output!.move_files = true;
		edited.output!.group_unknown_actress_name = '@NoCast';
		edited.output!.actress_sort_order = 'alphabetical_asc';
		edited.output!.max_poster_height = 720;

		edited.metadata!.nfo!.include_originalpath = true;
		edited.metadata!.nfo!.unknown_actress_mode = 'fallback';
		edited.metadata!.ignore_genres = ['Sample', 'VR'];
		edited.metadata!.required_fields = ['id'];
		edited.metadata!.translation!.enabled = true;
		edited.metadata!.translation!.fields!.original_title = true;
		edited.metadata!.actress_database!.collision_policy = 'auto_keep';
		edited.metadata!.genre_replacement!.auto_add = true;
		edited.metadata!.word_replacement!.enabled = true;
		edited.metadata!.tag_database!.enabled = true;

		edited.scrapers!.priority = ['dmm', 'r18dev'];
		edited.scrapers!.scrape_actress = false;
		const editedDmm = edited.scrapers!.dmm as ScraperSettings;
		edited.scrapers!.dmm = {
			...editedDmm,
			enabled: false,
			language: 'ja',
			timeout: 0,
			rate_limit: 250,
			retry_count: 1,
			placeholder_threshold: 25,
			use_flaresolverr: true,
			use_browser: true,
			scrape_bonus_screens: true,
			fallback_only: true,
			actress_thumb_from_db: true,
			scrape_actress: null,
			respect_retry_after: true,
			extra_placeholder_hashes: ['hash-1', 'hash-2'],
		};
		const editedJavlib = edited.scrapers!.javlibrary as ScraperSettings;
		edited.scrapers!.javlibrary = {
			...editedJavlib,
			actress_name_overrides: {},
		};

		const overrides = computeProfileOverrides(base, edited);

		expect(overrides).toEqual({
			file_matching: {
				min_size_mb: 0,
				regex_enabled: true,
				regex_pattern: '([A-Z]+-\\d+)',
			},
			output: {
				folder_format: '<ID> [4K]',
				operation_mode: 'in-place',
				move_files: true,
				group_unknown_actress_name: '@NoCast',
				actress_sort_order: 'alphabetical_asc',
				max_poster_height: 720,
			},
			metadata: {
				nfo: {
					include_originalpath: true,
					unknown_actress_mode: 'fallback',
				},
				ignore_genres: ['Sample', 'VR'],
				required_fields: ['id'],
				translation: {
					enabled: true,
					fields: { original_title: true },
				},
				actress_database: { collision_policy: 'auto_keep' },
				genre_replacement: { auto_add: true },
				word_replacement: { enabled: true },
				tag_database: { enabled: true },
			},
			scrapers: {
				priority: ['dmm', 'r18dev'],
				scrape_actress: false,
				overrides: {
					dmm: {
						enabled: false,
						language: 'ja',
						extra: {
							timeout: 0,
							rate_limit: 250,
							retry_count: 1,
							placeholder_threshold: 25,
							use_flaresolverr: true,
							use_browser: true,
							scrape_bonus_screens: true,
							fallback_only: true,
							actress_thumb_from_db: true,
							scrape_actress: null,
							respect_retry_after: true,
							extra_placeholder_hashes: ['hash-1', 'hash-2'],
						},
					},
					javlibrary: {
						extra: {
							actress_name_overrides: {},
						},
					},
				},
			},
		});
		expect(getOverriddenSectionNames(overrides)).toEqual([
			'file_matching',
			'metadata',
			'output',
			'scrapers',
		]);
	});

	it('never emits secret, server, proxy, or forbidden fields even when mutated', () => {
		const base = makeBaseConfig();
		const edited = cloneConfig(base);

		edited.server!.port = 9999;
		edited.api!.security.max_files_per_scan = 50;
		edited.database!.dsn = '/other.db';
		edited.logging!.level = 'debug';
		edited.system!.temp_dir = '/tmp/other';
		edited.performance!.max_workers = 16;
		edited.mediainfo!.cli_enabled = true;
		edited.ui!.language = 'ja';
		edited.webui!.default_review_view = 'list';

		edited.output!.download_proxy = { enabled: false, profile: '' };
		edited.metadata!.translation!.timeout_seconds = 120;
		edited.metadata!.translation!.openai!.api_key = 'sk-new';
		edited.metadata!.translation!.deepl!.api_key = 'deepl-new';
		edited.metadata!.translation!.google!.api_key = 'google-new';
		edited.metadata!.translation!.openai_compatible!.api_key = 'local-new';
		edited.metadata!.translation!.anthropic!.api_key = 'ant-new';
		edited.metadata!.r18dev_dump!.enabled = true;
		edited.metadata!.offline_scrape_evidence!.enabled = true;
		(edited.metadata!.actress_database as Record<string, unknown>).trusted_collision_sources = [
			'dmm',
		];

		edited.scrapers!.user_agent = 'MutatedUA';
		edited.scrapers!.referer = 'https://other.example/';
		edited.scrapers!.timeout_seconds = 99;
		edited.scrapers!.request_timeout_seconds = 240;
		edited.scrapers!.proxy = { enabled: false };
		edited.scrapers!.flaresolverr!.enabled = true;
		edited.scrapers!.browser!.enabled = true;

		const dmm = edited.scrapers!.dmm as ScraperSettings;
		dmm.api_key = 'dmm-new-secret';
		dmm.base_url = 'https://evil.example';
		dmm.user_agent = 'DMM-New';
		dmm.cookies = { age_check_done: '0' };
		dmm.proxy = { enabled: false };
		dmm.download_proxy = { enabled: false };
		dmm.unknown_custom_field = 'blocked';

		const overrides = computeProfileOverrides(base, edited);

		expect(overrides).toEqual({});
		expect(getOverriddenSectionNames(overrides)).toEqual([]);
	});

	it('emits [] for metadata.priority keys deleted from baseConfig so Go inherits global', () => {
		const base = makeBaseConfig();
		const edited = cloneConfig(base);

		delete edited.metadata!.priority!.title;
		edited.metadata!.priority!.director = ['r18dev'];

		const overrides = computeProfileOverrides(base, edited);

		expect(overrides).toEqual({
			metadata: {
				priority: {
					title: [],
					director: ['r18dev'],
				},
			},
		});
		expect(getOverriddenSectionNames(overrides)).toEqual(['metadata']);
	});

	it('ignores legacy empty [] priority keys deleted from base without producing spurious overrides', () => {
		const base = makeBaseConfig();
		base.metadata!.priority = { title: [] };
		const edited = cloneConfig(base);
		delete edited.metadata!.priority!.title;

		const overrides = computeProfileOverrides(base, edited);

		expect(overrides).toEqual({});
	});

	it('deep-clones returned arrays and objects so caller mutations do not leak', () => {
		const base = makeBaseConfig();
		const edited = cloneConfig(base);
		edited.file_matching!.extensions = ['.mp4'];
		edited.output!.subfolder_format = ['<STUDIO>'];

		const overrides = computeProfileOverrides(base, edited);
		overrides.file_matching!.extensions!.push('.avi');
		overrides.output!.subfolder_format!.push('<YEAR>');

		expect(edited.file_matching!.extensions).toEqual(['.mp4']);
		expect(edited.output!.subfolder_format).toEqual(['<STUDIO>']);
	});
});

describe('resetSectionToBase', () => {
	it('resets one section back to baseConfig while preserving other sections and non-overridable fields', () => {
		const base = makeBaseConfig();
		const edited = cloneConfig(base);

		edited.file_matching!.min_size_mb = 500;
		edited.output!.folder_format = '<ID> [Edited]';
		edited.output!.download_proxy = { enabled: false, profile: '' };
		edited.metadata!.nfo!.display_title = '<TITLE>';
		edited.metadata!.translation!.openai!.api_key = 'edited-api-key';
		edited.scrapers!.priority = ['dmm'];
		const dmm = edited.scrapers!.dmm as ScraperSettings;
		dmm.language = 'ja';
		dmm.api_key = 'edited-dmm-key';
		edited.scrapers!.fc2 = {
			enabled: true,
			language: 'ja',
			timeout: 15,
			rate_limit: 0,
			retry_count: 1,
			user_agent: '',
			use_flaresolverr: false,
			use_browser: false,
		};

		const afterOutputReset = resetSectionToBase(base, edited, 'output');
		expect(afterOutputReset.output!.folder_format).toBe('<ID> - <TITLE>');
		expect(afterOutputReset.output!.download_proxy).toEqual({ enabled: false, profile: '' });
		expect(getOverriddenSectionNames(computeProfileOverrides(base, afterOutputReset))).toEqual([
			'file_matching',
			'metadata',
			'scrapers',
		]);

		const afterMetaReset = resetSectionToBase(base, afterOutputReset, 'metadata');
		expect(afterMetaReset.metadata!.nfo!.display_title).toBe('[<ID>] <TITLE>');
		expect(afterMetaReset.metadata!.translation!.openai!.api_key).toBe('edited-api-key');
		expect(getOverriddenSectionNames(computeProfileOverrides(base, afterMetaReset))).toEqual([
			'file_matching',
			'scrapers',
		]);

		const afterScrapersReset = resetSectionToBase(base, afterMetaReset, 'scrapers');
		expect(afterScrapersReset.scrapers!.priority).toEqual(['r18dev', 'dmm']);
		const resetDmm = afterScrapersReset.scrapers!.dmm as ScraperSettings;
		expect(resetDmm.language).toBe('en');
		expect(resetDmm.api_key).toBe('edited-dmm-key');
		expect(afterScrapersReset.scrapers!.fc2).toBeUndefined();
		expect(getOverriddenSectionNames(computeProfileOverrides(base, afterScrapersReset))).toEqual([
			'file_matching',
		]);

		const afterMatchingReset = resetSectionToBase(base, afterScrapersReset, 'file_matching');
		expect(computeProfileOverrides(base, afterMatchingReset)).toEqual({});
		expect(getOverriddenSectionNames(computeProfileOverrides(base, afterMatchingReset))).toEqual(
			[],
		);
	});

	it('does not mutate baseConfig or editedConfig', () => {
		const base = makeBaseConfig();
		const edited = cloneConfig(base);
		edited.output!.folder_format = '<ID> [Custom]';

		const reset = resetSectionToBase(base, edited, 'output');
		reset.output!.subfolder_format.push('<YEAR>');

		expect(edited.output!.folder_format).toBe('<ID> [Custom]');
		expect(base.output!.subfolder_format).toEqual([]);
	});

	it('handles Proxy-wrapped reactive config objects without throwing DataCloneError', () => {
		const wrapProxy = <T extends object>(obj: T): T =>
			new Proxy(obj, {
				get(target, prop, receiver) {
					const val = Reflect.get(target, prop, receiver);
					return val && typeof val === 'object' ? wrapProxy(val as object) : val;
				},
			});

		const base = makeBaseConfig();
		const edited = wrapProxy(cloneConfig(base));
		edited.output!.folder_format = '<ID> [Proxy]';

		const overrides = computeProfileOverrides(base, edited);
		expect(overrides).toEqual({ output: { folder_format: '<ID> [Proxy]' } });

		const reset = resetSectionToBase(base, edited, 'output');
		expect(computeProfileOverrides(base, reset)).toEqual({});
	});

	it('clears scraper extra_placeholder_hashes and nullable booleans back to base defaults', () => {
		const base = makeBaseConfig();
		(base.scrapers!.dmm as ScraperSettings).respect_retry_after = true;
		const edited = cloneConfig(base);
		const dmm = edited.scrapers!.dmm as ScraperSettings;
		dmm.extra_placeholder_hashes = [];
		delete dmm.respect_retry_after;

		const overrides = computeProfileOverrides(base, edited);
		expect(overrides).toEqual({
			scrapers: {
				overrides: {
					dmm: {
						extra: {
							extra_placeholder_hashes: [],
							respect_retry_after: null,
						},
					},
				},
			},
		});

		const reset = resetSectionToBase(base, edited, 'scrapers');
		expect(computeProfileOverrides(base, reset)).toEqual({});
	});

	it('resets sections added when baseConfig lacked those sections', () => {
		const base: Config = {};
		const edited: Config = {
			file_matching: {
				extensions: ['.mp4'],
				min_size_mb: 0,
				exclude_patterns: [],
				regex_enabled: false,
				regex_pattern: '',
			},
			metadata: { nfo: { enabled: true }, tag_database: { enabled: true } },
			output: {
				folder_format: '<ID>',
				file_format: '<ID>',
				subfolder_format: [],
				actress_delimiter: ', ',
				max_title_length: 100,
				max_path_length: 240,
				max_poster_height: 0,
				move_subtitles: false,
				subtitle_extensions: [],
				operation_mode: 'organize',
				rename_file: true,
				allow_revert: false,
				group_actress: false,
				group_actress_name: '@Group',
				poster_format: '',
				fanart_format: '',
				trailer_format: '',
				screenshot_format: '',
				screenshot_folder: '',
				screenshot_padding: 1,
				actress_folder: '',
				actress_format: '',
				download_cover: true,
				download_poster: true,
				download_extrafanart: false,
				download_trailer: false,
				download_actress: false,
				download_timeout: 120,
				download_proxy: { enabled: true, profile: 'main' },
			},
			scrapers: {
				priority: ['dmm'],
				dmm: {
					enabled: true,
					language: 'ja',
					timeout: 30,
					rate_limit: 0,
					retry_count: 0,
					user_agent: '',
					use_flaresolverr: false,
					use_browser: false,
				},
			},
		};

		const step1 = resetSectionToBase(base, edited, 'file_matching');
		expect(step1.file_matching).toBeUndefined();
		const step2 = resetSectionToBase(base, step1, 'metadata');
		expect(step2.metadata).toBeUndefined();
		const step3 = resetSectionToBase(base, step2, 'output');
		expect(step3.output?.download_proxy).toEqual({ enabled: true, profile: 'main' });
		const step4 = resetSectionToBase(base, step3, 'scrapers');
		expect(step4.scrapers).toBeUndefined();
		expect(computeProfileOverrides(base, step4)).toEqual({});
	});
});

describe('getOverriddenSectionNames and isProfileSectionOverridden', () => {
	it('treats empty override containers as not overridden (matching Go OverriddenSections)', () => {
		const emptyContainers: ProfileOverrides = {
			file_matching: {},
			metadata: {
				priority: {},
				nfo: {},
				translation: { fields: {} },
				actress_database: {},
				genre_replacement: {},
				word_replacement: {},
				tag_database: {},
			},
			output: {},
			scrapers: {
				overrides: {
					dmm: { extra: {} },
				},
			},
		};

		expect(getOverriddenSectionNames(emptyContainers)).toEqual([]);
		expect(isProfileSectionOverridden(emptyContainers, 'file_matching')).toBe(false);
		expect(isProfileSectionOverridden(emptyContainers, 'metadata')).toBe(false);
		expect(isProfileSectionOverridden(emptyContainers, 'output')).toBe(false);
		expect(isProfileSectionOverridden(emptyContainers, 'scrapers')).toBe(false);
		expect(getOverriddenSectionNames(null)).toEqual([]);
		expect(getOverriddenSectionNames(undefined)).toEqual([]);
	});

	it('detects single-field overrides in each section in canonical order', () => {
		const overrides: ProfileOverrides = {
			scrapers: { overrides: { dmm: { extra: { timeout: 10 } } } },
			output: { move_files: true },
			metadata: { tag_database: { enabled: true } },
			file_matching: { min_size_mb: 0 },
		};

		expect(getOverriddenSectionNames(overrides)).toEqual([
			'file_matching',
			'metadata',
			'output',
			'scrapers',
		]);
		expect(isProfileSectionOverridden(overrides, 'file_matching')).toBe(true);
		expect(isProfileSectionOverridden(overrides, 'metadata')).toBe(true);
		expect(isProfileSectionOverridden(overrides, 'output')).toBe(true);
		expect(isProfileSectionOverridden(overrides, 'scrapers')).toBe(true);
	});

	it('resets and detects fine-grained settings subsections independently without clobbering siblings or secrets', () => {
		const base = makeBaseConfig();
		const edited = cloneConfig(base);

		edited.output!.operation_mode = 'in-place';
		edited.output!.folder_format = '<ID> [Alt]';
		edited.metadata!.nfo!.display_title = '<TITLE>';
		edited.metadata!.translation!.enabled = true;
		edited.metadata!.translation!.openai!.api_key = 'keep-secret';
		edited.metadata!.priority!.title = ['javlibrary'];
		edited.scrapers!.priority = ['dmm', 'r18dev'];
		edited.metadata!.genre_replacement!.auto_add = true;
		edited.metadata!.word_replacement!.enabled = true;
		edited.metadata!.actress_database!.collision_policy = 'auto_keep';
		edited.metadata!.tag_database!.enabled = true;
		edited.metadata!.ignore_genres = ['Sample', 'VR'];
		edited.metadata!.required_fields = ['id'];

		const ov0 = computeProfileOverrides(base, edited);
		expect(isSubsectionOverridden(ov0, 'file_operations')).toBe(true);
		expect(isSubsectionOverridden(ov0, 'output_settings')).toBe(true);
		expect(isSubsectionOverridden(ov0, 'nfo')).toBe(true);
		expect(isSubsectionOverridden(ov0, 'translation')).toBe(true);
		expect(isSubsectionOverridden(ov0, 'priority')).toBe(true);
		expect(isSubsectionOverridden(ov0, 'genre_replacement')).toBe(true);
		expect(isSubsectionOverridden(ov0, 'word_replacement')).toBe(true);
		expect(isSubsectionOverridden(ov0, 'actress_database')).toBe(true);
		expect(isSubsectionOverridden(ov0, 'tag_database')).toBe(true);
		expect(isSubsectionOverridden(ov0, 'metadata_rules')).toBe(true);

		const step1 = resetSectionToBase(base, edited, 'file_operations');
		expect(step1.output!.operation_mode).toBe('organize');
		expect(step1.output!.folder_format).toBe('<ID> [Alt]');
		expect(isSubsectionOverridden(computeProfileOverrides(base, step1), 'file_operations')).toBe(
			false,
		);
		expect(isSubsectionOverridden(computeProfileOverrides(base, step1), 'output_settings')).toBe(
			true,
		);

		const step2 = resetSectionToBase(base, step1, 'output_settings');
		expect(computeProfileOverrides(base, step2).output).toBeUndefined();

		const step3 = resetSectionToBase(base, step2, 'nfo');
		expect(step3.metadata!.nfo!.display_title).toBe('[<ID>] <TITLE>');
		expect(isSubsectionOverridden(computeProfileOverrides(base, step3), 'nfo')).toBe(false);

		const step4 = resetSectionToBase(base, step3, 'translation');
		expect(step4.metadata!.translation!.enabled).toBe(false);
		expect(step4.metadata!.translation!.openai!.api_key).toBe('keep-secret');
		expect(isSubsectionOverridden(computeProfileOverrides(base, step4), 'translation')).toBe(false);

		const step5 = resetSectionToBase(base, step4, 'priority');
		expect(step5.metadata!.priority!.title).toEqual(['dmm', 'r18dev']);
		expect(step5.scrapers!.priority).toEqual(['r18dev', 'dmm']);
		expect(isSubsectionOverridden(computeProfileOverrides(base, step5), 'priority')).toBe(false);

		const step6 = resetSectionToBase(base, step5, 'genre_replacement');
		const step7 = resetSectionToBase(base, step6, 'word_replacement');
		const step8 = resetSectionToBase(base, step7, 'actress_database');
		expect(step8.metadata!.actress_database!.collision_policy).toBe('block');
		expect(step8.metadata!.tag_database!.enabled).toBe(true);

		const step9 = resetSectionToBase(base, step8, 'tag_database');
		expect(step9.metadata!.tag_database!.enabled).toBe(false);
		expect(isSubsectionOverridden(computeProfileOverrides(base, step9), 'metadata_rules')).toBe(
			true,
		);

		const step10 = resetSectionToBase(base, step9, 'metadata_rules');
		expect(computeProfileOverrides(base, step10)).toEqual({});
		expect(isSubsectionOverridden(computeProfileOverrides(base, step10), 'metadata_rules')).toBe(
			false,
		);
	});
});
