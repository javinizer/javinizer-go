import type {
	ActressDatabaseConfig,
	ActressDatabaseOverride,
	Config,
	GenreReplacementConfig,
	GenreReplacementOverride,
	MatchingConfig,
	MatchingOverride,
	MetadataConfig,
	MetadataOverride,
	NFOConfig,
	NFOOverride,
	OutputConfig,
	OutputOverride,
	PriorityConfig,
	ProfileOverrides,
	ProfileSectionName,
	ScraperSettings,
	ScraperSettingsOverride,
	ScrapersConfig,
	ScrapersOverride,
	TagDatabaseConfig,
	TagDatabaseOverride,
	TranslationConfig,
	TranslationFieldsConfig,
	TranslationFieldsOverride,
	TranslationOverride,
	WordReplacementConfig,
	WordReplacementOverride,
} from '$lib/api/types';

export type ProfileSubsectionName =
	| ProfileSectionName
	| 'nfo'
	| 'translation'
	| 'priority'
	| 'genre_replacement'
	| 'word_replacement'
	| 'actress_database'
	| 'tag_database'
	| 'metadata_rules'
	| 'file_operations'
	| 'output_settings';

export type ResettableProfileSection = ProfileSubsectionName;

const PROFILE_SECTION_ORDER: readonly ProfileSectionName[] = [
	'file_matching',
	'metadata',
	'output',
	'scrapers',
];

const MATCHING_KEYS: readonly (keyof MatchingOverride)[] = [
	'extensions',
	'min_size_mb',
	'exclude_patterns',
	'regex_enabled',
	'regex_pattern',
];

const OUTPUT_KEYS: readonly (keyof OutputOverride)[] = [
	'folder_format',
	'file_format',
	'subfolder_format',
	'actress_delimiter',
	'actress_sort_order',
	'max_title_length',
	'max_path_length',
	'first_name_order',
	'actress_language_ja',
	'operation_mode',
	'rename_file',
	'allow_revert',
	'group_actress',
	'group_actress_min',
	'group_actress_name',
	'group_unknown_actress_name',
	'move_subtitles',
	'move_files',
	'subtitle_extensions',
	'poster_fallback_mode',
	'poster_format',
	'max_poster_height',
	'fanart_format',
	'trailer_format',
	'screenshot_format',
	'screenshot_folder',
	'screenshot_padding',
	'actress_folder',
	'actress_format',
	'download_cover',
	'download_poster',
	'download_extrafanart',
	'download_trailer',
	'download_actress',
	'download_timeout',
];

const FILE_OPERATION_OUTPUT_KEYS: readonly (keyof OutputOverride)[] = [
	'operation_mode',
	'rename_file',
	'allow_revert',
	'move_subtitles',
	'move_files',
	'subtitle_extensions',
];

const FILE_OPERATION_OUTPUT_KEY_SET = new Set<keyof OutputOverride>(FILE_OPERATION_OUTPUT_KEYS);

const OUTPUT_FORMATTING_KEYS: readonly (keyof OutputOverride)[] = OUTPUT_KEYS.filter(
	(key) => !FILE_OPERATION_OUTPUT_KEY_SET.has(key),
);

const NFO_KEYS: readonly (keyof NFOOverride)[] = [
	'enabled',
	'per_file',
	'include_fanart',
	'include_trailer',
	'include_stream_details',
	'include_originalpath',
	'actress_as_tag',
	'add_generic_role',
	'alt_name_role',
	'use_credited_name',
	'include_actress_images',
	'display_title',
	'filename_template',
	'first_name_order',
	'actress_language_ja',
	'rating_source',
	'tagline',
	'unknown_actress_mode',
	'unknown_actress_text',
	'tag',
	'credits',
];

const TRANSLATION_SCALAR_KEYS: readonly (keyof Omit<TranslationOverride, 'fields'>)[] = [
	'enabled',
	'provider',
	'source_language',
	'target_language',
	'apply_to_primary',
	'overwrite_existing_target',
];

const TRANSLATION_FIELD_KEYS: readonly (keyof TranslationFieldsOverride)[] = [
	'title',
	'original_title',
	'description',
	'director',
	'maker',
	'label',
	'series',
	'genres',
	'actresses',
];

const ACTRESS_DB_KEYS: readonly (keyof ActressDatabaseOverride)[] = [
	'enabled',
	'auto_add',
	'convert_alias',
	'collision_policy',
];

const GENRE_REPLACEMENT_KEYS: readonly (keyof GenreReplacementOverride)[] = ['enabled', 'auto_add'];

const WORD_REPLACEMENT_KEYS: readonly (keyof WordReplacementOverride)[] = ['enabled'];

const TAG_DATABASE_KEYS: readonly (keyof TagDatabaseOverride)[] = ['enabled'];

const SCRAPERS_GLOBAL_KEYS = new Set<string>([
	'user_agent',
	'referer',
	'timeout_seconds',
	'request_timeout_seconds',
	'priority',
	'flaresolverr',
	'scrape_actress',
	'browser',
	'proxy',
]);

const SCRAPER_EXTRA_KEYS = [
	'timeout',
	'rate_limit',
	'retry_count',
	'placeholder_threshold',
	'use_flaresolverr',
	'use_browser',
	'scrape_bonus_screens',
	'fallback_only',
	'actress_thumb_from_db',
	'scrape_actress',
	'respect_retry_after',
	'extra_placeholder_hashes',
	'actress_name_overrides',
] as const;

const ALLOWED_SCRAPER_EXTRA_KEY_SET = new Set<string>(SCRAPER_EXTRA_KEYS);

function isPlainRecord(value: unknown): value is Record<string, unknown> {
	return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function cloneValue<T>(value: T): T {
	if (Array.isArray(value)) {
		return value.map((item) => cloneValue(item)) as unknown as T;
	}
	if (isPlainRecord(value)) {
		const out: Record<string, unknown> = {};
		for (const [k, v] of Object.entries(value)) {
			if (v !== undefined) {
				out[k] = cloneValue(v);
			}
		}
		return out as T;
	}
	return value;
}

function deepEqual(a: unknown, b: unknown): boolean {
	if (Object.is(a, b)) return true;
	if (Array.isArray(a) || Array.isArray(b)) {
		if (!Array.isArray(a) || !Array.isArray(b) || a.length !== b.length) return false;
		for (let i = 0; i < a.length; i++) {
			if (!deepEqual(a[i], b[i])) return false;
		}
		return true;
	}
	if (isPlainRecord(a) && isPlainRecord(b)) {
		const keysA = Object.keys(a).filter((k) => a[k] !== undefined);
		const keysB = Object.keys(b).filter((k) => b[k] !== undefined);
		if (keysA.length !== keysB.length) return false;
		for (const key of keysA) {
			if (!Object.prototype.hasOwnProperty.call(b, key) || b[key] === undefined) return false;
			if (!deepEqual(a[key], b[key])) return false;
		}
		return true;
	}
	return false;
}

function pickDiffKeys<T extends object, B extends object>(
	baseObj: B | undefined,
	editedObj: B | undefined,
	keys: readonly (keyof T & keyof B)[],
): T | undefined {
	if (!editedObj) return undefined;
	const out: Partial<T> = {};
	let hasDiff = false;
	for (const key of keys) {
		const editedVal = editedObj[key];
		if (editedVal === undefined) continue;
		const baseVal = baseObj?.[key];
		if (!deepEqual(baseVal, editedVal)) {
			(out as Record<PropertyKey, unknown>)[key] = cloneValue(editedVal);
			hasDiff = true;
		}
	}
	return hasDiff ? (out as T) : undefined;
}

function diffPriority(
	basePriority: PriorityConfig | undefined,
	editedPriority: PriorityConfig | undefined,
): PriorityConfig | undefined {
	if (editedPriority === undefined) return undefined;
	const baseMap = basePriority ?? {};
	const result: PriorityConfig = {};

	for (const key of Object.keys(editedPriority)) {
		const editedVal = editedPriority[key];
		if (!Array.isArray(editedVal)) continue;
		const baseVal = baseMap[key];
		if (baseVal === undefined) {
			if (editedVal.length > 0) {
				result[key] = [...editedVal];
			}
			continue;
		}
		if (!deepEqual(baseVal, editedVal)) {
			result[key] = [...editedVal];
		}
	}

	for (const key of Object.keys(baseMap)) {
		const baseVal = baseMap[key];
		if (!Array.isArray(baseVal) || baseVal.length === 0) continue;
		if (
			!Object.prototype.hasOwnProperty.call(editedPriority, key) ||
			editedPriority[key] === undefined
		) {
			result[key] = [];
		}
	}

	return Object.keys(result).length > 0 ? result : undefined;
}

function diffTranslation(
	baseTranslation: TranslationConfig | undefined,
	editedTranslation: TranslationConfig | undefined,
): TranslationOverride | undefined {
	if (!editedTranslation) return undefined;
	const out: TranslationOverride =
		pickDiffKeys<Omit<TranslationOverride, 'fields'>, TranslationConfig>(
			baseTranslation,
			editedTranslation,
			TRANSLATION_SCALAR_KEYS,
		) ?? {};
	const fieldsDiff = pickDiffKeys<TranslationFieldsOverride, TranslationFieldsConfig>(
		baseTranslation?.fields,
		editedTranslation.fields,
		TRANSLATION_FIELD_KEYS,
	);
	if (fieldsDiff) {
		out.fields = fieldsDiff;
	}
	return Object.keys(out).length > 0 ? out : undefined;
}

function diffMetadata(
	baseMeta: MetadataConfig | undefined,
	editedMeta: MetadataConfig | undefined,
): MetadataOverride | undefined {
	if (!editedMeta) return undefined;
	const out: MetadataOverride = {};

	const priority = diffPriority(baseMeta?.priority, editedMeta.priority);
	if (priority) out.priority = priority;

	const nfo = pickDiffKeys<NFOOverride, NFOConfig>(baseMeta?.nfo, editedMeta.nfo, NFO_KEYS);
	if (nfo) out.nfo = nfo;

	if (
		editedMeta.ignore_genres !== undefined &&
		!deepEqual(baseMeta?.ignore_genres, editedMeta.ignore_genres)
	) {
		out.ignore_genres = cloneValue(editedMeta.ignore_genres);
	}
	if (
		editedMeta.required_fields !== undefined &&
		!deepEqual(baseMeta?.required_fields, editedMeta.required_fields)
	) {
		out.required_fields = cloneValue(editedMeta.required_fields);
	}

	const translation = diffTranslation(baseMeta?.translation, editedMeta.translation);
	if (translation) out.translation = translation;

	const actressDb = pickDiffKeys<ActressDatabaseOverride, ActressDatabaseConfig>(
		baseMeta?.actress_database,
		editedMeta.actress_database,
		ACTRESS_DB_KEYS,
	);
	if (actressDb) out.actress_database = actressDb;

	const genreReplacement = pickDiffKeys<GenreReplacementOverride, GenreReplacementConfig>(
		baseMeta?.genre_replacement,
		editedMeta.genre_replacement,
		GENRE_REPLACEMENT_KEYS,
	);
	if (genreReplacement) out.genre_replacement = genreReplacement;

	const wordReplacement = pickDiffKeys<WordReplacementOverride, WordReplacementConfig>(
		baseMeta?.word_replacement,
		editedMeta.word_replacement,
		WORD_REPLACEMENT_KEYS,
	);
	if (wordReplacement) out.word_replacement = wordReplacement;

	const tagDatabase = pickDiffKeys<TagDatabaseOverride, TagDatabaseConfig>(
		baseMeta?.tag_database,
		editedMeta.tag_database,
		TAG_DATABASE_KEYS,
	);
	if (tagDatabase) out.tag_database = tagDatabase;

	return Object.keys(out).length > 0 ? out : undefined;
}

function isScraperEntry(key: string, value: unknown): value is ScraperSettings {
	return !SCRAPERS_GLOBAL_KEYS.has(key) && isPlainRecord(value);
}

function diffScraperExtra(
	baseScraper: ScraperSettings | undefined,
	editedScraper: ScraperSettings,
): Record<string, unknown> | undefined {
	const extra: Record<string, unknown> = {};

	for (const key of SCRAPER_EXTRA_KEYS) {
		const baseVal = baseScraper?.[key];
		const editedVal = editedScraper[key];

		if (key === 'scrape_actress' || key === 'respect_retry_after') {
			const normBase = baseVal === undefined ? null : baseVal;
			const normEdited = editedVal === undefined ? null : editedVal;
			if (!deepEqual(normBase, normEdited)) {
				extra[key] = normEdited;
			}
			continue;
		}

		if (key === 'extra_placeholder_hashes') {
			const baseArr = Array.isArray(baseVal) ? baseVal : [];
			const editedArr = Array.isArray(editedVal) ? editedVal : [];
			if (!deepEqual(baseArr, editedArr)) {
				extra[key] = cloneValue(editedArr);
			}
			continue;
		}

		if (key === 'actress_name_overrides') {
			const baseObj = isPlainRecord(baseVal) ? baseVal : {};
			const editedObj = isPlainRecord(editedVal) ? editedVal : {};
			if (!deepEqual(baseObj, editedObj)) {
				extra[key] = cloneValue(editedObj);
			}
			continue;
		}

		if (
			key === 'scrape_bonus_screens' ||
			key === 'fallback_only' ||
			key === 'actress_thumb_from_db'
		) {
			if (editedVal !== undefined && Boolean(editedVal) !== Boolean(baseVal)) {
				extra[key] = Boolean(editedVal);
			}
			continue;
		}

		if (key === 'placeholder_threshold') {
			if (
				editedVal !== undefined &&
				!((baseVal ?? 0) === 0 && editedVal === 0) &&
				!deepEqual(baseVal, editedVal)
			) {
				extra[key] = cloneValue(editedVal);
			}
			continue;
		}

		if (editedVal !== undefined && !deepEqual(baseVal, editedVal)) {
			extra[key] = cloneValue(editedVal);
		}
	}

	return Object.keys(extra).length > 0 ? extra : undefined;
}

function diffScraperSettings(
	baseScraper: ScraperSettings | undefined,
	editedScraper: ScraperSettings,
): ScraperSettingsOverride | undefined {
	const out: ScraperSettingsOverride = {};

	if (editedScraper.enabled !== undefined && editedScraper.enabled !== baseScraper?.enabled) {
		out.enabled = editedScraper.enabled;
	}
	if (editedScraper.language !== undefined && editedScraper.language !== baseScraper?.language) {
		out.language = editedScraper.language;
	}

	const extra = diffScraperExtra(baseScraper, editedScraper);
	if (extra) {
		out.extra = extra;
	}

	return Object.keys(out).length > 0 ? out : undefined;
}

function diffScrapers(
	baseScrapers: ScrapersConfig | undefined,
	editedScrapers: ScrapersConfig | undefined,
): ScrapersOverride | undefined {
	if (!editedScrapers) return undefined;
	const out: ScrapersOverride = {};

	if (
		editedScrapers.priority !== undefined &&
		!deepEqual(baseScrapers?.priority, editedScrapers.priority)
	) {
		out.priority = cloneValue(editedScrapers.priority);
	}
	if (
		editedScrapers.scrape_actress !== undefined &&
		editedScrapers.scrape_actress !== baseScrapers?.scrape_actress
	) {
		out.scrape_actress = editedScrapers.scrape_actress;
	}

	const perScraper: Record<string, ScraperSettingsOverride> = {};
	for (const [key, value] of Object.entries(editedScrapers)) {
		if (!isScraperEntry(key, value)) continue;
		const baseEntry = baseScrapers?.[key];
		const baseSettings = isScraperEntry(key, baseEntry) ? baseEntry : undefined;
		const scraperDiff = diffScraperSettings(baseSettings, value);
		if (scraperDiff) {
			perScraper[key] = scraperDiff;
		}
	}

	if (Object.keys(perScraper).length > 0) {
		out.overrides = perScraper;
	}

	return Object.keys(out).length > 0 ? out : undefined;
}

export function computeProfileOverrides(
	baseConfig: Config,
	editedConfig: Config,
): ProfileOverrides {
	const result: ProfileOverrides = {};

	const matching = pickDiffKeys<MatchingOverride, MatchingConfig>(
		baseConfig.file_matching,
		editedConfig.file_matching,
		MATCHING_KEYS,
	);
	if (matching) result.file_matching = matching;

	const metadata = diffMetadata(baseConfig.metadata, editedConfig.metadata);
	if (metadata) result.metadata = metadata;

	const output = pickDiffKeys<OutputOverride, OutputConfig>(
		baseConfig.output,
		editedConfig.output,
		OUTPUT_KEYS,
	);
	if (output) result.output = output;

	const scrapers = diffScrapers(baseConfig.scrapers, editedConfig.scrapers);
	if (scrapers) result.scrapers = scrapers;

	return result;
}

function resetAllowlistedKeys<T extends Record<string, unknown>>(
	baseObj: T | undefined,
	targetObj: T,
	keys: readonly (keyof T)[],
): void {
	for (const key of keys) {
		const baseVal = baseObj?.[key];
		if (baseVal !== undefined) {
			targetObj[key] = cloneValue(baseVal);
		} else {
			delete targetObj[key];
		}
	}
}

function resetOptionalMetadataField<K extends keyof MetadataConfig>(
	baseMeta: MetadataConfig | undefined,
	targetMeta: MetadataConfig,
	key: K,
): void {
	const baseVal = baseMeta?.[key];
	if (baseVal !== undefined) {
		targetMeta[key] = cloneValue(baseVal);
	} else {
		delete targetMeta[key];
	}
}

function resetTranslationSubobject(
	baseMeta: MetadataConfig | undefined,
	targetMeta: MetadataConfig,
): void {
	if (!baseMeta?.translation && !targetMeta.translation) return;
	if (!targetMeta.translation) targetMeta.translation = {};
	resetAllowlistedKeys(
		baseMeta?.translation as Record<string, unknown> | undefined,
		targetMeta.translation as Record<string, unknown>,
		TRANSLATION_SCALAR_KEYS,
	);
	if (baseMeta?.translation?.fields || targetMeta.translation.fields) {
		if (!targetMeta.translation.fields) targetMeta.translation.fields = {};
		resetAllowlistedKeys(
			baseMeta?.translation?.fields as Record<string, unknown> | undefined,
			targetMeta.translation.fields as Record<string, unknown>,
			TRANSLATION_FIELD_KEYS,
		);
		if (!baseMeta?.translation?.fields && Object.keys(targetMeta.translation.fields).length === 0) {
			delete targetMeta.translation.fields;
		}
	}
	if (!baseMeta?.translation && Object.keys(targetMeta.translation).length === 0) {
		delete targetMeta.translation;
	}
}

function resetAllowlistedMetadataSubobject<K extends keyof MetadataConfig, O extends object>(
	baseMeta: MetadataConfig | undefined,
	targetMeta: MetadataConfig,
	key: K,
	keys: readonly (keyof O & string)[],
): void {
	const baseSub = baseMeta?.[key] as Record<string, unknown> | undefined;
	const targetSub = targetMeta[key] as Record<string, unknown> | undefined;
	if (!baseSub && !targetSub) return;
	const container = targetSub ?? {};
	targetMeta[key] = container as MetadataConfig[K];
	resetAllowlistedKeys(baseSub, container, keys);
	if (!baseSub && Object.keys(container).length === 0) {
		delete targetMeta[key];
	}
}

function cleanupEmptyMetadata(baseMeta: MetadataConfig | undefined, next: Config): void {
	if (!baseMeta && next.metadata && Object.keys(next.metadata).length === 0) {
		delete next.metadata;
	}
}

function ensureTargetMetadata(
	baseMeta: MetadataConfig | undefined,
	next: Config,
): MetadataConfig | null {
	if (!next.metadata && !baseMeta) return null;
	if (!next.metadata) next.metadata = {};
	return next.metadata;
}

function resetMetadataSection(baseConfig: Config, next: Config): void {
	const baseMeta = baseConfig.metadata;
	const targetMeta = ensureTargetMetadata(baseMeta, next);
	if (!targetMeta) return;

	resetOptionalMetadataField(baseMeta, targetMeta, 'priority');
	resetOptionalMetadataField(baseMeta, targetMeta, 'nfo');
	resetOptionalMetadataField(baseMeta, targetMeta, 'ignore_genres');
	resetOptionalMetadataField(baseMeta, targetMeta, 'required_fields');
	resetTranslationSubobject(baseMeta, targetMeta);
	resetAllowlistedMetadataSubobject(baseMeta, targetMeta, 'actress_database', ACTRESS_DB_KEYS);
	resetAllowlistedMetadataSubobject(
		baseMeta,
		targetMeta,
		'genre_replacement',
		GENRE_REPLACEMENT_KEYS,
	);
	resetAllowlistedMetadataSubobject(
		baseMeta,
		targetMeta,
		'word_replacement',
		WORD_REPLACEMENT_KEYS,
	);
	resetAllowlistedMetadataSubobject(baseMeta, targetMeta, 'tag_database', TAG_DATABASE_KEYS);
	cleanupEmptyMetadata(baseMeta, next);
}

function resetPrioritySubsection(baseConfig: Config, next: Config): void {
	const baseMeta = baseConfig.metadata;
	const targetMeta = ensureTargetMetadata(baseMeta, next);
	if (targetMeta) {
		resetOptionalMetadataField(baseMeta, targetMeta, 'priority');
		cleanupEmptyMetadata(baseMeta, next);
	}
	const baseScrapers = baseConfig.scrapers;
	if (next.scrapers || baseScrapers) {
		if (!next.scrapers) next.scrapers = {};
		if (baseScrapers?.priority !== undefined) {
			next.scrapers.priority = cloneValue(baseScrapers.priority);
		} else {
			delete next.scrapers.priority;
		}
		if (!baseScrapers && Object.keys(next.scrapers).length === 0) {
			delete next.scrapers;
		}
	}
}

function resetOutputSection(
	baseConfig: Config,
	next: Config,
	keys: readonly (keyof OutputOverride)[] = OUTPUT_KEYS,
): void {
	const baseOutput = baseConfig.output;
	if (!next.output && !baseOutput) return;
	if (!next.output) next.output = {} as OutputConfig;
	resetAllowlistedKeys(
		baseOutput as unknown as Record<string, unknown> | undefined,
		next.output as unknown as Record<string, unknown>,
		keys,
	);
	if (!baseOutput && Object.keys(next.output).length === 0) {
		delete next.output;
	}
}

function resetScrapersSection(baseConfig: Config, next: Config): void {
	const baseScrapers = baseConfig.scrapers;
	if (!next.scrapers && !baseScrapers) return;
	if (!next.scrapers) next.scrapers = {};
	const targetScrapers = next.scrapers;

	if (baseScrapers?.priority !== undefined) {
		targetScrapers.priority = cloneValue(baseScrapers.priority);
	} else {
		delete targetScrapers.priority;
	}

	if (baseScrapers?.scrape_actress !== undefined) {
		targetScrapers.scrape_actress = baseScrapers.scrape_actress;
	} else {
		delete targetScrapers.scrape_actress;
	}

	const scraperNames = new Set<string>();
	for (const [k, v] of Object.entries(targetScrapers)) {
		if (isScraperEntry(k, v)) scraperNames.add(k);
	}
	if (baseScrapers) {
		for (const [k, v] of Object.entries(baseScrapers)) {
			if (isScraperEntry(k, v)) scraperNames.add(k);
		}
	}

	const perScraperKeys: readonly string[] = ['enabled', 'language', ...SCRAPER_EXTRA_KEYS];

	for (const name of scraperNames) {
		const baseEntry = baseScrapers?.[name];
		if (!isScraperEntry(name, baseEntry)) {
			delete targetScrapers[name];
			continue;
		}
		const targetEntry = targetScrapers[name];
		if (!isScraperEntry(name, targetEntry)) {
			targetScrapers[name] = cloneValue(baseEntry);
			continue;
		}
		resetAllowlistedKeys(
			baseEntry as unknown as Record<string, unknown>,
			targetEntry as unknown as Record<string, unknown>,
			perScraperKeys,
		);
	}

	if (!baseScrapers && Object.keys(targetScrapers).length === 0) {
		delete next.scrapers;
	}
}

export function resetSectionToBase(
	baseConfig: Config,
	editedConfig: Config,
	section: ResettableProfileSection,
): Config {
	const next = cloneValue(editedConfig);

	switch (section) {
		case 'file_matching':
			if (baseConfig.file_matching !== undefined) {
				next.file_matching = cloneValue(baseConfig.file_matching);
			} else {
				delete next.file_matching;
			}
			break;
		case 'metadata':
			resetMetadataSection(baseConfig, next);
			break;
		case 'output':
			resetOutputSection(baseConfig, next, OUTPUT_KEYS);
			break;
		case 'file_operations':
			resetOutputSection(baseConfig, next, FILE_OPERATION_OUTPUT_KEYS);
			break;
		case 'output_settings':
			resetOutputSection(baseConfig, next, OUTPUT_FORMATTING_KEYS);
			break;
		case 'scrapers':
			resetScrapersSection(baseConfig, next);
			break;
		case 'nfo': {
			const baseMeta = baseConfig.metadata;
			const targetMeta = ensureTargetMetadata(baseMeta, next);
			if (targetMeta) {
				resetOptionalMetadataField(baseMeta, targetMeta, 'nfo');
				cleanupEmptyMetadata(baseMeta, next);
			}
			break;
		}
		case 'translation': {
			const baseMeta = baseConfig.metadata;
			const targetMeta = ensureTargetMetadata(baseMeta, next);
			if (targetMeta) {
				resetTranslationSubobject(baseMeta, targetMeta);
				cleanupEmptyMetadata(baseMeta, next);
			}
			break;
		}
		case 'priority':
			resetPrioritySubsection(baseConfig, next);
			break;
		case 'genre_replacement': {
			const baseMeta = baseConfig.metadata;
			const targetMeta = ensureTargetMetadata(baseMeta, next);
			if (targetMeta) {
				resetAllowlistedMetadataSubobject(
					baseMeta,
					targetMeta,
					'genre_replacement',
					GENRE_REPLACEMENT_KEYS,
				);
				cleanupEmptyMetadata(baseMeta, next);
			}
			break;
		}
		case 'word_replacement': {
			const baseMeta = baseConfig.metadata;
			const targetMeta = ensureTargetMetadata(baseMeta, next);
			if (targetMeta) {
				resetAllowlistedMetadataSubobject(
					baseMeta,
					targetMeta,
					'word_replacement',
					WORD_REPLACEMENT_KEYS,
				);
				cleanupEmptyMetadata(baseMeta, next);
			}
			break;
		}
		case 'actress_database': {
			const baseMeta = baseConfig.metadata;
			const targetMeta = ensureTargetMetadata(baseMeta, next);
			if (targetMeta) {
				resetAllowlistedMetadataSubobject(
					baseMeta,
					targetMeta,
					'actress_database',
					ACTRESS_DB_KEYS,
				);
				cleanupEmptyMetadata(baseMeta, next);
			}
			break;
		}
		case 'tag_database': {
			const baseMeta = baseConfig.metadata;
			const targetMeta = ensureTargetMetadata(baseMeta, next);
			if (targetMeta) {
				resetAllowlistedMetadataSubobject(baseMeta, targetMeta, 'tag_database', TAG_DATABASE_KEYS);
				cleanupEmptyMetadata(baseMeta, next);
			}
			break;
		}
		case 'metadata_rules': {
			const baseMeta = baseConfig.metadata;
			const targetMeta = ensureTargetMetadata(baseMeta, next);
			if (targetMeta) {
				resetAllowlistedMetadataSubobject(
					baseMeta,
					targetMeta,
					'actress_database',
					ACTRESS_DB_KEYS,
				);
				resetAllowlistedMetadataSubobject(baseMeta, targetMeta, 'tag_database', TAG_DATABASE_KEYS);
				resetOptionalMetadataField(baseMeta, targetMeta, 'ignore_genres');
				resetOptionalMetadataField(baseMeta, targetMeta, 'required_fields');
				cleanupEmptyMetadata(baseMeta, next);
			}
			break;
		}
	}

	return next;
}

function hasAnyDefinedKey<T extends object>(
	obj: T | undefined | null,
	keys: readonly (keyof T)[],
): boolean {
	if (!obj) return false;
	return keys.some((key) => obj[key] !== undefined);
}

function hasMatchingOverrides(matching: MatchingOverride | undefined): boolean {
	return hasAnyDefinedKey(matching, MATCHING_KEYS);
}

function hasPriorityOverrides(overrides: ProfileOverrides): boolean {
	if (overrides.scrapers?.priority !== undefined) return true;
	const priority = overrides.metadata?.priority;
	return Boolean(priority && Object.values(priority).some((v) => v !== undefined));
}

function hasTranslationOverrides(translation: TranslationOverride | undefined): boolean {
	if (!translation) return false;
	return (
		hasAnyDefinedKey(translation, TRANSLATION_SCALAR_KEYS) ||
		hasAnyDefinedKey(translation.fields, TRANSLATION_FIELD_KEYS)
	);
}

function hasMetadataRulesOverrides(metadata: MetadataOverride | undefined): boolean {
	if (!metadata) return false;
	return (
		metadata.ignore_genres !== undefined ||
		metadata.required_fields !== undefined ||
		hasAnyDefinedKey(metadata.actress_database, ACTRESS_DB_KEYS) ||
		hasAnyDefinedKey(metadata.tag_database, TAG_DATABASE_KEYS)
	);
}

function hasMetadataOverrides(metadata: MetadataOverride | undefined): boolean {
	if (!metadata) return false;
	if (metadata.priority && Object.values(metadata.priority).some((v) => v !== undefined)) {
		return true;
	}
	if (hasAnyDefinedKey(metadata.nfo, NFO_KEYS)) return true;
	if (hasTranslationOverrides(metadata.translation)) return true;
	if (hasAnyDefinedKey(metadata.genre_replacement, GENRE_REPLACEMENT_KEYS)) return true;
	if (hasAnyDefinedKey(metadata.word_replacement, WORD_REPLACEMENT_KEYS)) return true;
	if (hasMetadataRulesOverrides(metadata)) return true;
	return false;
}

function hasOutputOverrides(output: OutputOverride | undefined): boolean {
	return hasAnyDefinedKey(output, OUTPUT_KEYS);
}

function hasScraperOverrides(scrapers: ScrapersOverride | undefined): boolean {
	if (!scrapers) return false;
	if (scrapers.priority !== undefined || scrapers.scrape_actress !== undefined) return true;
	if (!scrapers.overrides) return false;
	return Object.values(scrapers.overrides).some((ov) => {
		if (!ov) return false;
		if (ov.enabled !== undefined || ov.language !== undefined) return true;
		if (!ov.extra) return false;
		return Object.entries(ov.extra).some(
			([key, value]) => ALLOWED_SCRAPER_EXTRA_KEY_SET.has(key) && value !== undefined,
		);
	});
}

export function isProfileSectionOverridden(
	overrides: ProfileOverrides | null | undefined,
	section: ProfileSectionName,
): boolean {
	if (!overrides) return false;
	switch (section) {
		case 'file_matching':
			return hasMatchingOverrides(overrides.file_matching);
		case 'metadata':
			return hasMetadataOverrides(overrides.metadata);
		case 'output':
			return hasOutputOverrides(overrides.output);
		case 'scrapers':
			return hasScraperOverrides(overrides.scrapers);
	}
}

export function isSubsectionOverridden(
	overrides: ProfileOverrides | null | undefined,
	section: ProfileSubsectionName,
): boolean {
	if (!overrides) return false;
	switch (section) {
		case 'file_matching':
		case 'metadata':
		case 'output':
		case 'scrapers':
			return isProfileSectionOverridden(overrides, section);
		case 'file_operations':
			return hasAnyDefinedKey(overrides.output, FILE_OPERATION_OUTPUT_KEYS);
		case 'output_settings':
			return hasAnyDefinedKey(overrides.output, OUTPUT_FORMATTING_KEYS);
		case 'nfo':
			return hasAnyDefinedKey(overrides.metadata?.nfo, NFO_KEYS);
		case 'translation':
			return hasTranslationOverrides(overrides.metadata?.translation);
		case 'priority':
			return hasPriorityOverrides(overrides);
		case 'genre_replacement':
			return hasAnyDefinedKey(overrides.metadata?.genre_replacement, GENRE_REPLACEMENT_KEYS);
		case 'word_replacement':
			return hasAnyDefinedKey(overrides.metadata?.word_replacement, WORD_REPLACEMENT_KEYS);
		case 'actress_database':
			return hasAnyDefinedKey(overrides.metadata?.actress_database, ACTRESS_DB_KEYS);
		case 'tag_database':
			return hasAnyDefinedKey(overrides.metadata?.tag_database, TAG_DATABASE_KEYS);
		case 'metadata_rules':
			return hasMetadataRulesOverrides(overrides.metadata);
	}
}

export function getOverriddenSectionNames(
	overrides: ProfileOverrides | null | undefined,
): ProfileSectionName[] {
	if (!overrides) return [];
	return PROFILE_SECTION_ORDER.filter((section) => isProfileSectionOverridden(overrides, section));
}
