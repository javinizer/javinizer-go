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

type Dict = Record<string, unknown>;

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

const FILE_OPERATION_OUTPUT_KEYS: readonly (keyof OutputOverride)[] = [
	'operation_mode',
	'rename_file',
	'allow_revert',
	'move_subtitles',
	'move_files',
	'subtitle_extensions',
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
	...FILE_OPERATION_OUTPUT_KEYS,
	'group_actress',
	'group_actress_min',
	'group_actress_name',
	'group_unknown_actress_name',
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

const FILE_OP_KEY_SET = new Set<keyof OutputOverride>(FILE_OPERATION_OUTPUT_KEYS);
const OUTPUT_FORMATTING_KEYS = OUTPUT_KEYS.filter((key) => !FILE_OP_KEY_SET.has(key));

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

const METADATA_SIMPLE_KEYS = ['ignore_genres', 'required_fields'] as const;

const METADATA_ALLOWLISTED = {
	actress_database: ['enabled', 'auto_add', 'convert_alias', 'collision_policy'],
	genre_replacement: ['enabled', 'auto_add'],
	word_replacement: ['enabled'],
	tag_database: ['enabled'],
} as const;

type AllowlistedMetadataKey = keyof typeof METADATA_ALLOWLISTED;
const ALLOWLISTED_METADATA_KEYS = Object.keys(METADATA_ALLOWLISTED) as AllowlistedMetadataKey[];

const SCRAPERS_GLOBAL_KEYS = new Set([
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
const NULLABLE_EXTRA_KEYS = new Set(['scrape_actress', 'respect_retry_after']);
const BOOLEAN_EXTRA_KEYS = new Set([
	'scrape_bonus_screens',
	'fallback_only',
	'actress_thumb_from_db',
]);

const isPlainRecord = (v: unknown): v is Dict =>
	typeof v === 'object' && v !== null && !Array.isArray(v);

function cloneValue<T>(value: T): T {
	if (Array.isArray(value)) return value.map(cloneValue) as unknown as T;
	if (!isPlainRecord(value)) return value;
	const out: Dict = {};
	for (const [k, v] of Object.entries(value)) if (v !== undefined) out[k] = cloneValue(v);
	return out as T;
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
	if (!isPlainRecord(a) || !isPlainRecord(b)) return false;
	const keysA = Object.keys(a).filter((k) => a[k] !== undefined);
	const keysB = Object.keys(b).filter((k) => b[k] !== undefined);
	return (
		keysA.length === keysB.length &&
		keysA.every((k) => Object.hasOwn(b, k) && b[k] !== undefined && deepEqual(a[k], b[k]))
	);
}

const hasEntries = (obj: object): boolean => Object.keys(obj).length > 0;

function pickDiffKeys<T extends object, B extends object>(
	baseObj: B | undefined,
	editedObj: B | undefined,
	keys: readonly (keyof T & keyof B)[],
): T | undefined {
	if (!editedObj) return undefined;
	const out: Partial<T> = {};
	for (const key of keys) {
		const val = editedObj[key];
		if (val !== undefined && !deepEqual(baseObj?.[key], val)) {
			(out as Record<PropertyKey, unknown>)[key] = cloneValue(val);
		}
	}
	return hasEntries(out) ? (out as T) : undefined;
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
			(!Object.hasOwn(editedPriority, key) || editedPriority[key] === undefined)
		) {
			result[key] = [];
		}
	}
	return hasEntries(result) ? result : undefined;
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
	return hasEntries(out) ? out : undefined;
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
	Object.assign(out, pickDiffKeys(baseMeta, editedMeta, METADATA_SIMPLE_KEYS));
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
	return hasEntries(out) ? out : undefined;
}

const isScraperEntry = (key: string, value: unknown): value is ScraperSettings =>
	!SCRAPERS_GLOBAL_KEYS.has(key) && isPlainRecord(value);

function diffScraperExtra(
	baseScraper: ScraperSettings | undefined,
	editedScraper: ScraperSettings,
): Dict | undefined {
	const extra: Dict = {};
	for (const key of SCRAPER_EXTRA_KEYS) {
		const baseVal = baseScraper?.[key];
		const editedVal = editedScraper[key];
		if (NULLABLE_EXTRA_KEYS.has(key)) {
			const normEdited = editedVal ?? null;
			if (!deepEqual(baseVal ?? null, normEdited)) extra[key] = normEdited;
		} else if (key === 'extra_placeholder_hashes') {
			const editedArr = Array.isArray(editedVal) ? editedVal : [];
			if (!deepEqual(Array.isArray(baseVal) ? baseVal : [], editedArr))
				extra[key] = cloneValue(editedArr);
		} else if (key === 'actress_name_overrides') {
			const editedObj = isPlainRecord(editedVal) ? editedVal : {};
			if (!deepEqual(isPlainRecord(baseVal) ? baseVal : {}, editedObj))
				extra[key] = cloneValue(editedObj);
		} else if (BOOLEAN_EXTRA_KEYS.has(key)) {
			if (editedVal !== undefined && Boolean(editedVal) !== Boolean(baseVal))
				extra[key] = Boolean(editedVal);
		} else if (key === 'placeholder_threshold') {
			if (
				editedVal !== undefined &&
				!((baseVal ?? 0) === 0 && editedVal === 0) &&
				!deepEqual(baseVal, editedVal)
			)
				extra[key] = cloneValue(editedVal);
		} else if (editedVal !== undefined && !deepEqual(baseVal, editedVal)) {
			extra[key] = cloneValue(editedVal);
		}
	}
	return hasEntries(extra) ? extra : undefined;
}

function diffScrapers(
	baseScrapers: ScrapersConfig | undefined,
	editedScrapers: ScrapersConfig | undefined,
): ScrapersOverride | undefined {
	if (!editedScrapers) return undefined;
	const out: ScrapersOverride =
		pickDiffKeys<ScrapersOverride, ScrapersConfig>(baseScrapers, editedScrapers, [
			'priority',
			'scrape_actress',
		]) ?? {};
	const perScraper: Record<string, ScraperSettingsOverride> = {};
	for (const [key, value] of Object.entries(editedScrapers)) {
		if (!isScraperEntry(key, value)) continue;
		const baseEntry = baseScrapers?.[key];
		const baseSettings = isScraperEntry(key, baseEntry) ? baseEntry : undefined;
		const diff: ScraperSettingsOverride =
			pickDiffKeys(baseSettings, value, ['enabled', 'language']) ?? {};
		const extra = diffScraperExtra(baseSettings, value);
		if (extra) diff.extra = extra;
		if (hasEntries(diff)) perScraper[key] = diff;
	}
	if (hasEntries(perScraper)) out.overrides = perScraper;
	return hasEntries(out) ? out : undefined;
}

export function computeProfileOverrides(
	baseConfig: Config,
	editedConfig: Config,
): ProfileOverrides {
	const result: ProfileOverrides = {};
	const file_matching = pickDiffKeys<MatchingOverride, MatchingConfig>(
		baseConfig.file_matching,
		editedConfig.file_matching,
		MATCHING_KEYS,
	);
	const metadata = diffMetadata(baseConfig.metadata, editedConfig.metadata);
	const output = pickDiffKeys<OutputOverride, OutputConfig>(
		baseConfig.output,
		editedConfig.output,
		OUTPUT_KEYS,
	);
	const scrapers = diffScrapers(baseConfig.scrapers, editedConfig.scrapers);
	if (file_matching) result.file_matching = file_matching;
	if (metadata) result.metadata = metadata;
	if (output) result.output = output;
	if (scrapers) result.scrapers = scrapers;
	return result;
}

function resetKeys(baseObj: Dict | undefined, targetObj: Dict, keys: readonly string[]): void {
	for (const key of keys) {
		const baseVal = baseObj?.[key];
		if (baseVal !== undefined) targetObj[key] = cloneValue(baseVal);
		else delete targetObj[key];
	}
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
	const container = (targetParent[key] = targetSub ?? {});
	resetKeys(baseSub, container, keys);
	if (!baseSub && !hasEntries(container)) delete targetParent[key];
}

function resetSectionContainer<T extends object>(
	baseParent: Dict,
	nextParent: Dict,
	key: string,
	fn: (baseSub: T | undefined, targetSub: T) => void,
): void {
	const baseSub = baseParent[key] as T | undefined;
	if (!nextParent[key] && !baseSub) return;
	const targetSub = (nextParent[key] ??= {}) as T;
	fn(baseSub, targetSub);
	if (!baseSub && !hasEntries(targetSub)) delete nextParent[key];
}

function resetTranslationSubobject(
	baseMeta: MetadataConfig | undefined,
	targetMeta: MetadataConfig,
): void {
	resetSectionContainer<Dict>(
		(baseMeta ?? {}) as Dict,
		targetMeta as Dict,
		'translation',
		(baseSub, targetSub) => {
			resetKeys(baseSub, targetSub, TRANSLATION_SCALAR_KEYS);
			resetSubobject(baseSub, targetSub, 'fields', TRANSLATION_FIELD_KEYS);
		},
	);
}

function resetScrapersSection(
	baseScrapers: ScrapersConfig | undefined,
	targetScrapers: ScrapersConfig,
): void {
	resetKeys(baseScrapers as Dict | undefined, targetScrapers as Dict, [
		'priority',
		'scrape_actress',
	]);
	const scraperNames = new Set<string>();
	for (const obj of [targetScrapers, baseScrapers]) {
		if (!obj) continue;
		for (const [k, v] of Object.entries(obj)) if (isScraperEntry(k, v)) scraperNames.add(k);
	}
	const perScraperKeys: readonly string[] = ['enabled', 'language', ...SCRAPER_EXTRA_KEYS];
	for (const name of scraperNames) {
		const baseEntry = baseScrapers?.[name];
		if (!isScraperEntry(name, baseEntry)) delete targetScrapers[name];
		else if (!isScraperEntry(name, targetScrapers[name]))
			targetScrapers[name] = cloneValue(baseEntry);
		else resetKeys(baseEntry as Dict, targetScrapers[name] as Dict, perScraperKeys);
	}
}

export function resetSectionToBase(
	baseConfig: Config,
	editedConfig: Config,
	section: ResettableProfileSection,
): Config {
	const next = cloneValue(editedConfig);
	const baseDict = baseConfig as Dict;
	const nextDict = next as Dict;
	const withMeta = (
		fn: (baseMeta: MetadataConfig | undefined, targetMeta: MetadataConfig) => void,
	) => resetSectionContainer<MetadataConfig>(baseDict, nextDict, 'metadata', fn);

	switch (section) {
		case 'file_matching':
			resetKeys(baseDict, nextDict, ['file_matching']);
			break;
		case 'output':
			resetSubobject(baseDict, nextDict, 'output', OUTPUT_KEYS);
			break;
		case 'file_operations':
			resetSubobject(baseDict, nextDict, 'output', FILE_OPERATION_OUTPUT_KEYS);
			break;
		case 'output_settings':
			resetSubobject(baseDict, nextDict, 'output', OUTPUT_FORMATTING_KEYS);
			break;
		case 'scrapers':
			resetSectionContainer<ScrapersConfig>(baseDict, nextDict, 'scrapers', resetScrapersSection);
			break;
		case 'metadata':
			withMeta((baseMeta, targetMeta) => {
				resetKeys(baseMeta as Dict | undefined, targetMeta as Dict, [
					'priority',
					'nfo',
					...METADATA_SIMPLE_KEYS,
				]);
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
			withMeta((baseMeta, targetMeta) =>
				resetKeys(baseMeta as Dict | undefined, targetMeta as Dict, ['nfo']),
			);
			break;
		case 'translation':
			withMeta(resetTranslationSubobject);
			break;
		case 'priority':
			withMeta((baseMeta, targetMeta) =>
				resetKeys(baseMeta as Dict | undefined, targetMeta as Dict, ['priority']),
			);
			resetSectionContainer<ScrapersConfig>(baseDict, nextDict, 'scrapers', (baseSc, targetSc) =>
				resetKeys(baseSc as Dict | undefined, targetSc as Dict, ['priority']),
			);
			break;
		case 'genre_replacement':
		case 'word_replacement':
		case 'actress_database':
		case 'tag_database':
			withMeta((baseMeta, targetMeta) =>
				resetSubobject(
					baseMeta as Dict | undefined,
					targetMeta as Dict,
					section,
					METADATA_ALLOWLISTED[section],
				),
			);
			break;
		case 'metadata_rules':
			withMeta((baseMeta, targetMeta) => {
				for (const key of ['actress_database', 'tag_database'] as const) {
					resetSubobject(
						baseMeta as Dict | undefined,
						targetMeta as Dict,
						key,
						METADATA_ALLOWLISTED[key],
					);
				}
				resetKeys(baseMeta as Dict | undefined, targetMeta as Dict, METADATA_SIMPLE_KEYS);
			});
			break;
	}
	return next;
}

const hasAnyDefinedKey = (obj: object | undefined | null, keys: readonly string[]): boolean =>
	Boolean(obj && keys.some((key) => (obj as Dict)[key] !== undefined));

const hasPriorityValues = (priority: PriorityConfig | undefined): boolean =>
	Boolean(priority && Object.values(priority).some((v) => v !== undefined));

const hasTranslationOverrides = (translation: TranslationOverride | undefined): boolean =>
	Boolean(
		translation &&
		(hasAnyDefinedKey(translation, TRANSLATION_SCALAR_KEYS) ||
			hasAnyDefinedKey(translation.fields, TRANSLATION_FIELD_KEYS)),
	);

const hasMetadataRulesOverrides = (m: MetadataOverride | undefined): boolean =>
	Boolean(
		m &&
		(hasAnyDefinedKey(m, METADATA_SIMPLE_KEYS) ||
			hasAnyDefinedKey(m.actress_database, METADATA_ALLOWLISTED.actress_database) ||
			hasAnyDefinedKey(m.tag_database, METADATA_ALLOWLISTED.tag_database)),
	);

function hasScraperOverrides(scrapers: ScrapersOverride | undefined): boolean {
	if (!scrapers) return false;
	if (scrapers.priority !== undefined || scrapers.scrape_actress !== undefined) return true;
	return Boolean(
		scrapers.overrides &&
		Object.values(scrapers.overrides).some(
			(ov) =>
				ov &&
				(hasAnyDefinedKey(ov, ['enabled', 'language']) ||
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
	return overrides
		? PROFILE_SECTION_ORDER.filter((s) => isProfileSectionOverridden(overrides, s))
		: [];
}
