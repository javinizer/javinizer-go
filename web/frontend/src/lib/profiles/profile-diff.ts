import type {
	Config,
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
	TranslationConfig,
	TranslationFieldsConfig,
	TranslationFieldsOverride,
	TranslationOverride,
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

const METADATA_ALLOWLISTED = {
	actress_database: ['enabled', 'auto_add', 'convert_alias', 'collision_policy'],
	genre_replacement: ['enabled', 'auto_add'],
	word_replacement: ['enabled'],
	tag_database: ['enabled'],
} as const;

type AllowlistedMetadataKey = keyof typeof METADATA_ALLOWLISTED;
const ALLOWLISTED_METADATA_KEYS = Object.keys(METADATA_ALLOWLISTED) as AllowlistedMetadataKey[];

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
const NULLABLE_EXTRA_KEYS = new Set<string>(['scrape_actress', 'respect_retry_after']);
const BOOLEAN_EXTRA_KEYS = new Set<string>([
	'scrape_bonus_screens',
	'fallback_only',
	'actress_thumb_from_db',
]);

type Dict = Record<string, unknown>;

function isPlainRecord(value: unknown): value is Dict {
	return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function cloneValue<T>(value: T): T {
	if (Array.isArray(value)) return value.map((item) => cloneValue(item)) as unknown as T;
	if (isPlainRecord(value)) {
		const out: Dict = {};
		for (const [k, v] of Object.entries(value)) {
			if (v !== undefined) out[k] = cloneValue(v);
		}
		return out as T;
	}
	return value;
}

function deepEqual(a: unknown, b: unknown): boolean {
	if (Object.is(a, b)) return true;
	if (Array.isArray(a) || Array.isArray(b)) {
		return (
			Array.isArray(a) &&
			Array.isArray(b) &&
			a.length === b.length &&
			a.every((v, i) => deepEqual(v, b[i]))
		);
	}
	if (isPlainRecord(a) && isPlainRecord(b)) {
		const keysA = Object.keys(a).filter((k) => a[k] !== undefined);
		const keysB = Object.keys(b).filter((k) => b[k] !== undefined);
		return (
			keysA.length === keysB.length &&
			keysA.every(
				(k) =>
					Object.prototype.hasOwnProperty.call(b, k) && b[k] !== undefined && deepEqual(a[k], b[k]),
			)
		);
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
		if (editedVal !== undefined && !deepEqual(baseObj?.[key], editedVal)) {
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

	for (const [key, editedVal] of Object.entries(editedPriority)) {
		if (!Array.isArray(editedVal)) continue;
		const baseVal = baseMap[key];
		if (baseVal === undefined ? editedVal.length > 0 : !deepEqual(baseVal, editedVal)) {
			result[key] = [...editedVal];
		}
	}
	for (const [key, baseVal] of Object.entries(baseMap)) {
		if (
			Array.isArray(baseVal) &&
			baseVal.length > 0 &&
			(!Object.prototype.hasOwnProperty.call(editedPriority, key) ||
				editedPriority[key] === undefined)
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
	if (fieldsDiff) out.fields = fieldsDiff;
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

	for (const key of ['ignore_genres', 'required_fields'] as const) {
		if (editedMeta[key] !== undefined && !deepEqual(baseMeta?.[key], editedMeta[key])) {
			out[key] = cloneValue(editedMeta[key]);
		}
	}

	const translation = diffTranslation(baseMeta?.translation, editedMeta.translation);
	if (translation) out.translation = translation;

	for (const key of ALLOWLISTED_METADATA_KEYS) {
		const diff = pickDiffKeys(
			baseMeta?.[key] as Dict | undefined,
			editedMeta[key] as Dict | undefined,
			METADATA_ALLOWLISTED[key] as readonly string[],
		);
		if (diff) (out as Dict)[key] = diff;
	}

	return Object.keys(out).length > 0 ? out : undefined;
}

function isScraperEntry(key: string, value: unknown): value is ScraperSettings {
	return !SCRAPERS_GLOBAL_KEYS.has(key) && isPlainRecord(value);
}

function diffScraperExtra(
	baseScraper: ScraperSettings | undefined,
	editedScraper: ScraperSettings,
): Dict | undefined {
	const extra: Dict = {};

	for (const key of SCRAPER_EXTRA_KEYS) {
		const baseVal = baseScraper?.[key];
		const editedVal = editedScraper[key];

		if (NULLABLE_EXTRA_KEYS.has(key)) {
			const normBase = baseVal ?? null;
			const normEdited = editedVal ?? null;
			if (!deepEqual(normBase, normEdited)) extra[key] = normEdited;
		} else if (key === 'extra_placeholder_hashes') {
			const baseArr = Array.isArray(baseVal) ? baseVal : [];
			const editedArr = Array.isArray(editedVal) ? editedVal : [];
			if (!deepEqual(baseArr, editedArr)) extra[key] = cloneValue(editedArr);
		} else if (key === 'actress_name_overrides') {
			const baseObj = isPlainRecord(baseVal) ? baseVal : {};
			const editedObj = isPlainRecord(editedVal) ? editedVal : {};
			if (!deepEqual(baseObj, editedObj)) extra[key] = cloneValue(editedObj);
		} else if (BOOLEAN_EXTRA_KEYS.has(key)) {
			if (editedVal !== undefined && Boolean(editedVal) !== Boolean(baseVal)) {
				extra[key] = Boolean(editedVal);
			}
		} else if (key === 'placeholder_threshold') {
			if (
				editedVal !== undefined &&
				!((baseVal ?? 0) === 0 && editedVal === 0) &&
				!deepEqual(baseVal, editedVal)
			) {
				extra[key] = cloneValue(editedVal);
			}
		} else if (editedVal !== undefined && !deepEqual(baseVal, editedVal)) {
			extra[key] = cloneValue(editedVal);
		}
	}

	return Object.keys(extra).length > 0 ? extra : undefined;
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
		const diff: ScraperSettingsOverride = {};
		if (value.enabled !== undefined && value.enabled !== baseSettings?.enabled)
			diff.enabled = value.enabled;
		if (value.language !== undefined && value.language !== baseSettings?.language)
			diff.language = value.language;
		const extra = diffScraperExtra(baseSettings, value);
		if (extra) diff.extra = extra;
		if (Object.keys(diff).length > 0) perScraper[key] = diff;
	}

	if (Object.keys(perScraper).length > 0) out.overrides = perScraper;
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

function resetAllowlistedKeys(
	baseObj: Dict | undefined,
	targetObj: Dict,
	keys: readonly string[],
): void {
	for (const key of keys) {
		const baseVal = baseObj?.[key];
		if (baseVal !== undefined) targetObj[key] = cloneValue(baseVal);
		else delete targetObj[key];
	}
}

function resetOptionalKey<T extends object, K extends keyof T>(
	baseObj: T | undefined,
	targetObj: T,
	key: K,
): void {
	const baseVal = baseObj?.[key];
	if (baseVal !== undefined) targetObj[key] = cloneValue(baseVal);
	else delete targetObj[key];
}

function resetSubobject(
	baseParent: Dict | undefined,
	targetParent: Dict,
	key: string,
	keys: readonly string[],
): void {
	const baseSub = baseParent?.[key] as Dict | undefined;
	const targetSub = targetParent[key] as Dict | undefined;
	if (!baseSub && !targetSub) return;
	const container = targetSub ?? {};
	targetParent[key] = container;
	resetAllowlistedKeys(baseSub, container, keys);
	if (!baseSub && Object.keys(container).length === 0) delete targetParent[key];
}

function resetTranslationSubobject(
	baseMeta: MetadataConfig | undefined,
	targetMeta: MetadataConfig,
): void {
	if (!baseMeta?.translation && !targetMeta.translation) return;
	if (!targetMeta.translation) targetMeta.translation = {};
	resetAllowlistedKeys(
		baseMeta?.translation as Dict | undefined,
		targetMeta.translation as Dict,
		TRANSLATION_SCALAR_KEYS,
	);
	resetSubobject(
		baseMeta?.translation as Dict | undefined,
		targetMeta.translation as Dict,
		'fields',
		TRANSLATION_FIELD_KEYS,
	);
	if (!baseMeta?.translation && Object.keys(targetMeta.translation).length === 0)
		delete targetMeta.translation;
}

function withMetadata(
	baseConfig: Config,
	next: Config,
	fn: (baseMeta: MetadataConfig | undefined, targetMeta: MetadataConfig) => void,
): void {
	const baseMeta = baseConfig.metadata;
	if (!next.metadata && !baseMeta) return;
	if (!next.metadata) next.metadata = {};
	fn(baseMeta, next.metadata);
	if (!baseMeta && Object.keys(next.metadata).length === 0) delete next.metadata;
}

function resetOutputSection(
	baseConfig: Config,
	next: Config,
	keys: readonly (keyof OutputOverride)[] = OUTPUT_KEYS,
): void {
	resetSubobject(baseConfig as unknown as Dict, next as unknown as Dict, 'output', keys);
}

function resetScrapersSection(baseConfig: Config, next: Config): void {
	const baseScrapers = baseConfig.scrapers;
	if (!next.scrapers && !baseScrapers) return;
	if (!next.scrapers) next.scrapers = {};
	const targetScrapers = next.scrapers;

	resetOptionalKey(baseScrapers, targetScrapers, 'priority');
	resetOptionalKey(baseScrapers, targetScrapers, 'scrape_actress');

	const scraperNames = new Set<string>();
	for (const obj of [targetScrapers, baseScrapers]) {
		if (!obj) continue;
		for (const [k, v] of Object.entries(obj)) {
			if (isScraperEntry(k, v)) scraperNames.add(k);
		}
	}

	const perScraperKeys: readonly string[] = ['enabled', 'language', ...SCRAPER_EXTRA_KEYS];
	for (const name of scraperNames) {
		const baseEntry = baseScrapers?.[name];
		if (!isScraperEntry(name, baseEntry)) {
			delete targetScrapers[name];
		} else if (!isScraperEntry(name, targetScrapers[name])) {
			targetScrapers[name] = cloneValue(baseEntry);
		} else {
			resetAllowlistedKeys(
				baseEntry as unknown as Dict,
				targetScrapers[name] as unknown as Dict,
				perScraperKeys,
			);
		}
	}

	if (!baseScrapers && Object.keys(targetScrapers).length === 0) delete next.scrapers;
}

export function resetSectionToBase(
	baseConfig: Config,
	editedConfig: Config,
	section: ResettableProfileSection,
): Config {
	const next = cloneValue(editedConfig);

	switch (section) {
		case 'file_matching':
			resetOptionalKey(baseConfig, next, 'file_matching');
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
		case 'metadata':
			withMetadata(baseConfig, next, (baseMeta, targetMeta) => {
				for (const key of ['priority', 'nfo', 'ignore_genres', 'required_fields'] as const) {
					resetOptionalKey(baseMeta, targetMeta, key);
				}
				resetTranslationSubobject(baseMeta, targetMeta);
				for (const key of ALLOWLISTED_METADATA_KEYS) {
					resetSubobject(
						baseMeta as Dict | undefined,
						targetMeta as Dict,
						key,
						METADATA_ALLOWLISTED[key],
					);
				}
			});
			break;
		case 'nfo':
			withMetadata(baseConfig, next, (baseMeta, targetMeta) =>
				resetOptionalKey(baseMeta, targetMeta, 'nfo'),
			);
			break;
		case 'translation':
			withMetadata(baseConfig, next, resetTranslationSubobject);
			break;
		case 'priority':
			withMetadata(baseConfig, next, (baseMeta, targetMeta) =>
				resetOptionalKey(baseMeta, targetMeta, 'priority'),
			);
			if (next.scrapers || baseConfig.scrapers) {
				if (!next.scrapers) next.scrapers = {};
				resetOptionalKey(baseConfig.scrapers, next.scrapers, 'priority');
				if (!baseConfig.scrapers && Object.keys(next.scrapers).length === 0) delete next.scrapers;
			}
			break;
		case 'genre_replacement':
		case 'word_replacement':
		case 'actress_database':
		case 'tag_database':
			withMetadata(baseConfig, next, (baseMeta, targetMeta) =>
				resetSubobject(
					baseMeta as Dict | undefined,
					targetMeta as Dict,
					section,
					METADATA_ALLOWLISTED[section],
				),
			);
			break;
		case 'metadata_rules':
			withMetadata(baseConfig, next, (baseMeta, targetMeta) => {
				resetSubobject(
					baseMeta as Dict | undefined,
					targetMeta as Dict,
					'actress_database',
					METADATA_ALLOWLISTED.actress_database,
				);
				resetSubobject(
					baseMeta as Dict | undefined,
					targetMeta as Dict,
					'tag_database',
					METADATA_ALLOWLISTED.tag_database,
				);
				resetOptionalKey(baseMeta, targetMeta, 'ignore_genres');
				resetOptionalKey(baseMeta, targetMeta, 'required_fields');
			});
			break;
	}

	return next;
}

function hasAnyDefinedKey(obj: object | undefined | null, keys: readonly string[]): boolean {
	if (!obj) return false;
	const rec = obj as Dict;
	return keys.some((key) => rec[key] !== undefined);
}

function hasPriorityValues(priority: PriorityConfig | undefined): boolean {
	return Boolean(priority && Object.values(priority).some((v) => v !== undefined));
}

function hasTranslationOverrides(translation: TranslationOverride | undefined): boolean {
	return Boolean(
		translation &&
		(hasAnyDefinedKey(translation, TRANSLATION_SCALAR_KEYS) ||
			hasAnyDefinedKey(translation.fields, TRANSLATION_FIELD_KEYS)),
	);
}

function hasMetadataRulesOverrides(metadata: MetadataOverride | undefined): boolean {
	return Boolean(
		metadata &&
		(metadata.ignore_genres !== undefined ||
			metadata.required_fields !== undefined ||
			hasAnyDefinedKey(metadata.actress_database, METADATA_ALLOWLISTED.actress_database) ||
			hasAnyDefinedKey(metadata.tag_database, METADATA_ALLOWLISTED.tag_database)),
	);
}

function hasScraperOverrides(scrapers: ScrapersOverride | undefined): boolean {
	if (!scrapers) return false;
	if (scrapers.priority !== undefined || scrapers.scrape_actress !== undefined) return true;
	return Boolean(
		scrapers.overrides &&
		Object.values(scrapers.overrides).some(
			(ov) =>
				ov &&
				(ov.enabled !== undefined ||
					ov.language !== undefined ||
					(ov.extra &&
						Object.entries(ov.extra).some(
							([k, v]) => ALLOWED_SCRAPER_EXTRA_KEY_SET.has(k) && v !== undefined,
						))),
		),
	);
}

export function isProfileSectionOverridden(
	overrides: ProfileOverrides | null | undefined,
	section: ProfileSectionName,
): boolean {
	if (!overrides) return false;
	switch (section) {
		case 'file_matching':
			return hasAnyDefinedKey(overrides.file_matching, MATCHING_KEYS);
		case 'output':
			return hasAnyDefinedKey(overrides.output, OUTPUT_KEYS);
		case 'scrapers':
			return hasScraperOverrides(overrides.scrapers);
		case 'metadata': {
			const m = overrides.metadata;
			return Boolean(
				m &&
				(hasPriorityValues(m.priority) ||
					hasAnyDefinedKey(m.nfo, NFO_KEYS) ||
					hasTranslationOverrides(m.translation) ||
					hasAnyDefinedKey(m.genre_replacement, METADATA_ALLOWLISTED.genre_replacement) ||
					hasAnyDefinedKey(m.word_replacement, METADATA_ALLOWLISTED.word_replacement) ||
					hasMetadataRulesOverrides(m)),
			);
		}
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
			return (
				overrides.scrapers?.priority !== undefined ||
				hasPriorityValues(overrides.metadata?.priority)
			);
		case 'genre_replacement':
		case 'word_replacement':
		case 'actress_database':
		case 'tag_database':
			return hasAnyDefinedKey(overrides.metadata?.[section], METADATA_ALLOWLISTED[section]);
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
