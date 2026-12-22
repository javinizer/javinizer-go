import { act, fireEvent, waitFor } from '@testing-library/svelte';
import { tick } from 'svelte';
import { expect } from 'vitest';
import type {
	Actress,
	BatchJobResponse,
	BrowseResponse,
	Config,
	FileInfo,
	FileResult,
	Movie,
	ProfileResponse,
} from '$lib/api/types';

export type DeepPartial<T> = {
	[K in keyof T]?: NonNullable<T[K]> extends Array<infer U>
		? Array<U>
		: NonNullable<T[K]> extends object
			? DeepPartial<NonNullable<T[K]>>
			: T[K];
};

function mergeDeep<T>(target: T, patch?: DeepPartial<T>): T {
	if (!patch) return target;
	const out = { ...(target as Record<string, unknown>) };
	for (const [k, v] of Object.entries(patch as Record<string, unknown>)) {
		if (v === undefined) continue;
		const cur = out[k];
		if (
			v !== null &&
			typeof v === 'object' &&
			!Array.isArray(v) &&
			cur !== null &&
			typeof cur === 'object' &&
			!Array.isArray(cur)
		) {
			out[k] = mergeDeep(cur, v);
		} else {
			out[k] = v;
		}
	}
	return out as T;
}

export function makeBaseConfig(overrides?: DeepPartial<Config>): Config {
	const base: Config = {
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
			priority: { title: ['dmm', 'r18dev'], maker: ['r18dev'] },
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
	return mergeDeep(base, overrides);
}

export function makeProfile(overrides: Partial<ProfileResponse> = {}): ProfileResponse {
	return {
		id: 'prof-1',
		slug: 'anime',
		name: 'Anime 4K',
		description: '',
		source_dir: '/incoming/anime',
		destination_dir: '/library/anime',
		default_apply_plan: null,
		selected_scrapers: [],
		overrides: {},
		overridden_sections: [],
		version: 1,
		created_at: '2026-01-01T00:00:00Z',
		updated_at: '2026-01-01T00:00:00Z',
		...overrides,
	};
}

export function makeMovie(overrides: Partial<Movie> = {}): Movie {
	return {
		id: 'TEST-001',
		title: 'Test Movie',
		...overrides,
	};
}

export function makeActress(overrides: Partial<Actress> = {}): Actress {
	return {
		id: 1,
		first_name: 'Yui',
		last_name: 'Hatano',
		...overrides,
	};
}

export function makeFileResult(overrides: Partial<FileResult> = {}): FileResult {
	const movieId = overrides.movie_id ?? overrides.movie?.id ?? 'ABC-001';
	const filePath = overrides.file_path ?? `/videos/${movieId}.mp4`;
	return {
		result_id: `${movieId}-res`,
		file_path: filePath,
		movie_id: movieId,
		status: 'completed',
		started_at: '2026-01-01T00:00:00Z',
		ended_at: '2026-01-01T00:00:05Z',
		is_multi_part: false,
		part_number: 0,
		part_suffix: '',
		movie: makeMovie({ id: movieId, title: `${movieId} Title` }),
		...overrides,
	};
}

export function makeBatchJob(overrides: Partial<BatchJobResponse> = {}): BatchJobResponse {
	const results = overrides.results ?? {};
	const count = Object.keys(results).length;
	return {
		id: 'job-1',
		status: 'completed',
		total_files: count,
		completed: count,
		failed: 0,
		operation_count: 0,
		reverted_count: 0,
		noop_count: 0,
		excluded: {},
		progress: 100,
		destination: '/output',
		results,
		started_at: '2026-01-01T00:00:00Z',
		completed_at: '2026-01-01T00:00:05Z',
		update: false,
		...overrides,
	};
}

export function makeBrowseEntry(
	path: string,
	isDir = false,
	extra: Partial<FileInfo> = {},
): FileInfo {
	return {
		name: path.split(/[\\/]/).pop() ?? path,
		path,
		is_dir: isDir,
		size: isDir ? 0 : 2048,
		mod_time: '2024-01-01T00:00:00Z',
		...extra,
	};
}

export function makeBrowseResponse(
	currentPath: string,
	items: FileInfo[] = [
		makeBrowseEntry(`${currentPath}/a.mp4`),
		makeBrowseEntry(`${currentPath}/b.mp4`),
	],
	parentPath = '',
): BrowseResponse {
	return { current_path: currentPath, parent_path: parentPath, items };
}

export function deferred<T>() {
	let resolve!: (value: T) => void;
	let reject!: (reason?: unknown) => void;
	const promise = new Promise<T>((res, rej) => {
		resolve = res;
		reject = rej;
	});
	return { promise, resolve, reject };
}

export async function settle() {
	await act(async () => {
		await Promise.resolve();
		await tick();
		await Promise.resolve();
	});
}

export const BROWSER_PATH_PLACEHOLDER = 'Enter path (e.g., /path/to/videos)';

export function expectBrowserPath(view: { container: HTMLElement }, path: string) {
	expect(
		view.container.querySelector('[data-current-path]')?.getAttribute('data-current-path'),
	).toBe(path);
}

export async function openPathInput(view: {
	queryByTitle: (title: string) => HTMLElement | null;
	getByPlaceholderText: (text: string) => HTMLElement;
}): Promise<HTMLInputElement> {
	await waitFor(() => {
		if (!view.queryByTitle('Edit path')) view.getByPlaceholderText(BROWSER_PATH_PLACEHOLDER);
	});
	const edit = view.queryByTitle('Edit path');
	if (edit) await fireEvent.click(edit);
	return view.getByPlaceholderText(BROWSER_PATH_PLACEHOLDER) as HTMLInputElement;
}
