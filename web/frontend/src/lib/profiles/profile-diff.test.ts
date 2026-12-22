import { describe, expect, it } from 'vitest';
import type { Config, ProfileOverrides, ScraperSettings } from '$lib/api/types';
import { makeBaseConfig } from '$lib/test-fixtures';
import {
	computeProfileOverrides,
	getOverriddenSectionNames,
	isProfileSectionOverridden,
	isSubsectionOverridden,
	resetSectionToBase,
} from './profile-diff';

const cloneConfig = (cfg: Config): Config => structuredClone(cfg);

describe('computeProfileOverrides', () => {
	it('returns empty overrides when edited matches base or only legacy empty priority keys are removed', () => {
		const base = makeBaseConfig();
		expect(computeProfileOverrides(base, cloneConfig(base))).toEqual({});
		expect(getOverriddenSectionNames({})).toEqual([]);

		base.metadata!.priority = { title: [] };
		const edited = cloneConfig(base);
		delete edited.metadata!.priority!.title;
		expect(computeProfileOverrides(base, edited)).toEqual({});
	});

	it('captures allowlisted diffs across all four sections', () => {
		const base = makeBaseConfig();
		const edited = cloneConfig(base);

		Object.assign(edited.file_matching!, {
			min_size_mb: 0,
			regex_enabled: true,
			regex_pattern: '([A-Z]+-\\d+)',
		});
		Object.assign(edited.output!, {
			folder_format: '<ID> [4K]',
			operation_mode: 'in-place',
			move_files: true,
			group_unknown_actress_name: '@NoCast',
			actress_sort_order: 'alphabetical_asc',
			max_poster_height: 720,
		});
		Object.assign(edited.metadata!.nfo!, {
			include_originalpath: true,
			unknown_actress_mode: 'fallback',
		});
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
		edited.scrapers!.dmm = {
			...(edited.scrapers!.dmm as ScraperSettings),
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
		edited.scrapers!.javlibrary = {
			...(edited.scrapers!.javlibrary as ScraperSettings),
			actress_name_overrides: {},
		};

		const overrides = computeProfileOverrides(base, edited);
		expect(overrides).toEqual({
			file_matching: { min_size_mb: 0, regex_enabled: true, regex_pattern: '([A-Z]+-\\d+)' },
			output: {
				folder_format: '<ID> [4K]',
				operation_mode: 'in-place',
				move_files: true,
				group_unknown_actress_name: '@NoCast',
				actress_sort_order: 'alphabetical_asc',
				max_poster_height: 720,
			},
			metadata: {
				nfo: { include_originalpath: true, unknown_actress_mode: 'fallback' },
				ignore_genres: ['Sample', 'VR'],
				required_fields: ['id'],
				translation: { enabled: true, fields: { original_title: true } },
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
					javlibrary: { extra: { actress_name_overrides: {} } },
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
		Object.assign(edited.scrapers!, {
			user_agent: 'MutatedUA',
			referer: 'https://other.example/',
			timeout_seconds: 99,
			request_timeout_seconds: 240,
			proxy: { enabled: false },
		});
		edited.scrapers!.flaresolverr!.enabled = true;
		edited.scrapers!.browser!.enabled = true;
		Object.assign(edited.scrapers!.dmm as ScraperSettings, {
			api_key: 'dmm-new-secret',
			base_url: 'https://evil.example',
			user_agent: 'DMM-New',
			cookies: { age_check_done: '0' },
			proxy: { enabled: false },
			download_proxy: { enabled: false },
			unknown_custom_field: 'blocked',
		});

		const overrides = computeProfileOverrides(base, edited);
		expect(overrides).toEqual({});
		expect(getOverriddenSectionNames(overrides)).toEqual([]);
	});

	it('emits [] for deleted priority keys and deep-clones returned arrays/objects', () => {
		const base = makeBaseConfig();
		const edited = cloneConfig(base);
		delete edited.metadata!.priority!.title;
		edited.metadata!.priority!.director = ['r18dev'];
		edited.file_matching!.extensions = ['.mp4'];
		edited.output!.subfolder_format = ['<STUDIO>'];

		const overrides = computeProfileOverrides(base, edited);
		expect(overrides.metadata).toEqual({ priority: { title: [], director: ['r18dev'] } });
		overrides.file_matching!.extensions!.push('.avi');
		overrides.output!.subfolder_format!.push('<YEAR>');
		expect(edited.file_matching!.extensions).toEqual(['.mp4']);
		expect(edited.output!.subfolder_format).toEqual(['<STUDIO>']);
	});
});

describe('resetSectionToBase', () => {
	it('resets one section at a time while preserving sibling sections and non-overridable fields', () => {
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

		const s1 = resetSectionToBase(base, edited, 'output');
		expect(s1.output!.folder_format).toBe('<ID> - <TITLE>');
		expect(s1.output!.download_proxy).toEqual({ enabled: false, profile: '' });
		expect(getOverriddenSectionNames(computeProfileOverrides(base, s1))).toEqual([
			'file_matching',
			'metadata',
			'scrapers',
		]);

		const s2 = resetSectionToBase(base, s1, 'metadata');
		expect(s2.metadata!.nfo!.display_title).toBe('[<ID>] <TITLE>');
		expect(s2.metadata!.translation!.openai!.api_key).toBe('edited-api-key');

		const s3 = resetSectionToBase(base, s2, 'scrapers');
		expect(s3.scrapers!.priority).toEqual(['r18dev', 'dmm']);
		expect((s3.scrapers!.dmm as ScraperSettings).language).toBe('en');
		expect((s3.scrapers!.dmm as ScraperSettings).api_key).toBe('edited-dmm-key');
		expect(s3.scrapers!.fc2).toBeUndefined();

		const s4 = resetSectionToBase(base, s3, 'file_matching');
		expect(computeProfileOverrides(base, s4)).toEqual({});
	});

	it('does not mutate inputs, supports Proxy-wrapped configs, clears nullable extras, and handles absent base sections', () => {
		const wrapProxy = <T extends object>(obj: T): T =>
			new Proxy(obj, {
				get(target, prop, receiver) {
					const val = Reflect.get(target, prop, receiver);
					return val && typeof val === 'object' ? wrapProxy(val as object) : val;
				},
			});

		const base = makeBaseConfig();
		(base.scrapers!.dmm as ScraperSettings).respect_retry_after = true;
		const edited = wrapProxy(cloneConfig(base));
		edited.output!.folder_format = '<ID> [Proxy]';
		const dmm = edited.scrapers!.dmm as ScraperSettings;
		dmm.extra_placeholder_hashes = [];
		delete dmm.respect_retry_after;

		expect(computeProfileOverrides(base, edited)).toEqual({
			output: { folder_format: '<ID> [Proxy]' },
			scrapers: {
				overrides: { dmm: { extra: { extra_placeholder_hashes: [], respect_retry_after: null } } },
			},
		});

		const resetOut = resetSectionToBase(base, edited, 'output');
		expect(computeProfileOverrides(base, resetSectionToBase(base, resetOut, 'scrapers'))).toEqual(
			{},
		);
		resetOut.output!.subfolder_format.push('<YEAR>');
		expect(edited.output!.folder_format).toBe('<ID> [Proxy]');
		expect(base.output!.subfolder_format).toEqual([]);

		const emptyBase: Config = {};
		const added: Config = {
			file_matching: makeBaseConfig().file_matching,
			metadata: { nfo: { enabled: true }, tag_database: { enabled: true } },
			output: makeBaseConfig().output,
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
		const r1 = resetSectionToBase(emptyBase, added, 'file_matching');
		expect(r1.file_matching).toBeUndefined();
		const r2 = resetSectionToBase(emptyBase, r1, 'metadata');
		expect(r2.metadata).toBeUndefined();
		const r3 = resetSectionToBase(emptyBase, r2, 'output');
		expect(r3.output?.download_proxy).toEqual({ enabled: true, profile: 'main' });
		const r4 = resetSectionToBase(emptyBase, r3, 'scrapers');
		expect(r4.scrapers).toBeUndefined();
		expect(computeProfileOverrides(emptyBase, r4)).toEqual({});
	});
});

describe('getOverriddenSectionNames, isProfileSectionOverridden, and isSubsectionOverridden', () => {
	it('treats empty/nullish override containers as not overridden and detects canonical sections', () => {
		const empty: ProfileOverrides = {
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
			scrapers: { overrides: { dmm: { extra: {} } } },
		};
		expect(getOverriddenSectionNames(empty)).toEqual([]);
		expect(getOverriddenSectionNames(null)).toEqual([]);
		expect(getOverriddenSectionNames(undefined)).toEqual([]);
		for (const sec of ['file_matching', 'metadata', 'output', 'scrapers'] as const) {
			expect(isProfileSectionOverridden(empty, sec)).toBe(false);
		}

		const full: ProfileOverrides = {
			scrapers: { overrides: { dmm: { extra: { timeout: 10 } } } },
			output: { move_files: true },
			metadata: { tag_database: { enabled: true } },
			file_matching: { min_size_mb: 0 },
		};
		expect(getOverriddenSectionNames(full)).toEqual([
			'file_matching',
			'metadata',
			'output',
			'scrapers',
		]);
		for (const sec of ['file_matching', 'metadata', 'output', 'scrapers'] as const) {
			expect(isProfileSectionOverridden(full, sec)).toBe(true);
		}
	});

	it('resets and detects fine-grained settings subsections independently without clobbering secrets', () => {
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

		const subsections = [
			'file_operations',
			'output_settings',
			'nfo',
			'translation',
			'priority',
			'genre_replacement',
			'word_replacement',
			'actress_database',
			'tag_database',
			'metadata_rules',
		] as const;

		let cur = edited;
		for (const sub of subsections) {
			expect(isSubsectionOverridden(computeProfileOverrides(base, cur), sub)).toBe(true);
		}
		for (const sub of subsections) {
			cur = resetSectionToBase(base, cur, sub);
			expect(isSubsectionOverridden(computeProfileOverrides(base, cur), sub)).toBe(false);
		}
		expect(cur.metadata!.translation!.openai!.api_key).toBe('keep-secret');
		expect(computeProfileOverrides(base, cur)).toEqual({});
	});
});
