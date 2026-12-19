// API Request/Response Types

export interface FileInfo {
	name: string;
	path: string;
	is_dir: boolean;
	size: number;
	mod_time: string;
	movie_id?: string;
	matched?: boolean;
}

export interface ScanRequest {
	path: string;
	recursive: boolean;
	filter?: string; // Filter folder/file names (case-insensitive substring match)
	profile_id?: string;
}

export interface ScanResponse {
	files: FileInfo[];
	count: number;
	skipped?: string[];
}

export interface BrowseRequest {
	path: string;
	scope?: 'operation' | 'configure';
}

export interface BrowseResponse {
	current_path: string;
	parent_path?: string;
	items: FileInfo[];
}

export interface PathAutocompleteRequest {
	path: string;
	offset?: number;
	limit?: number;
	scope?: 'operation' | 'configure';
}

export interface PathAutocompleteSuggestion {
	name: string;
	path: string;
	is_dir: boolean;
}

export interface PathAutocompleteResponse {
	input_path: string;
	base_path: string;
	suggestions: PathAutocompleteSuggestion[];
	total: number;
}

export interface ScrapeRequest {
	show_offline_evidence?: boolean;
	id: string;
	force?: boolean;
	selected_scrapers?: string[];
}

/**
 * Machine-readable classification of a metadata-translation failure or
 * degradation (translation-warning-display). Parallel to ScraperErrorKind:
 * `unavailable` means "no usable response" in both; `unknown` is the fallback.
 * The UI localizes known codes and falls back to the raw `translation_warning`.
 */
export type TranslationWarningCode =
	| 'rate_limited'
	| 'unauthorized'
	| 'forbidden'
	| 'request_error'
	| 'service_error'
	| 'unavailable'
	| 'degraded'
	| 'unknown';

/** POST /api/v1/scrape response (backend contracts.ScrapeResponse). */
export interface ScrapeResponse {
	offline_evidence?: OfflineEvidenceReport;
	cached?: boolean;
	movie: Movie;
	sources_used?: number;
	errors?: string[];
	translation_warning?: string;
	translation_warning_code?: TranslationWarningCode;
}

/** Return shape of scrapeMovie/rescrapeMovie (warning fields populated on partial/degraded translation). */
export interface ScrapeMovieResult {
	offline_evidence?: OfflineEvidenceReport;
	movie: Movie;
	translation_warning?: string;
	translation_warning_code?: TranslationWarningCode;
}

export type OperationMode =
	| 'organize'
	| 'in-place'
	| 'in-place-norenamefolder'
	| 'metadata-artwork'
	| 'preview';

export type VideoOperation =
	| 'organize'
	| 'rename-in-place'
	| 'rename-file'
	| 'leave-in-place'
	| 'metadata-artwork';
export type NFOOutputPolicy = 'write' | 'skip';
export type MediaPolicy = 'missing' | 'replace' | 'skip';
export type ScalarMergeStrategy =
	| 'prefer-nfo'
	| 'prefer-scraper'
	| 'preserve-existing'
	| 'fill-missing-only';
export type ArrayMergeStrategy = 'merge' | 'replace';
export type MergePreset = 'conservative' | 'gap-fill' | 'aggressive';

export type VideoCollisionPolicy = 'fail' | 'skip' | 'replace';
export interface VideoCollisionDecision {
	source: string;
	destination: string;
	policy: VideoCollisionPolicy;
	review_token: string;
}
export interface VideoCollision {
	selected_source?: string;
	source: string;
	destination: string;
	source_size: number;
	destination_size: number;
	kind: string;
	review_token?: string;
}
export interface VideoCollisionReport {
	items: VideoCollision[];
	new: number;
	replaced: number;
	skipped: number;
	unresolved: number;
	same_file: number;
}

export interface BatchApplyPlan {
	video_collision_policy?: VideoCollisionPolicy;
	version: 1;
	video_operation: VideoOperation;
	destination?: string;
	nfo_output: NFOOutputPolicy;
	media_policy: MediaPolicy;
	merge?: {
		scalar_strategy: ScalarMergeStrategy;
		array_strategy: ArrayMergeStrategy;
		source_preset?: MergePreset;
	};
}

export interface ReviewApplyOverrides {
	video_collision_policy?: VideoCollisionPolicy;
	video_collision_decisions?: Record<string, VideoCollisionDecision>;
	operation_mode?: OperationMode;
	destination?: string;
	skip_nfo?: boolean;
	skip_download?: boolean;
	overwrite_existing_media?: boolean;
	preset?: MergePreset;
	scalar_strategy?: ScalarMergeStrategy;
	array_strategy?: ArrayMergeStrategy;
	force_overwrite?: boolean;
	preserve_nfo?: boolean;
}

export interface EffectiveApplyPlan {
	plan: BatchApplyPlan;
	merge_override: 'none' | 'force-overwrite' | 'preserve-nfo';
}

export interface BatchScrapeRequest {
	show_offline_evidence?: boolean;
	files: string[];
	strict: boolean;
	force: boolean;
	destination?: string;
	update?: boolean;
	selected_scrapers?: string[];
	preset?: 'conservative' | 'gap-fill' | 'aggressive'; // Merge strategy preset (overrides scalar/array)
	scalar_strategy?:
		| 'prefer-nfo'
		| 'prefer-scraper'
		| 'preserve-existing'
		| 'fill-missing-only'
		| 'merge-arrays';
	array_strategy?: 'merge' | 'replace';
	operation_mode?: OperationMode; // Per-request override of config operation_mode
	manual_inputs?: Record<string, string>; // Per-file manual input override keyed by file path; an ID scrapes as that ID (bypasses matcher), a URL scrapes with URL-compatible scrapers
	apply_plan?: BatchApplyPlan;
	profile_id?: string;
}

export interface RescrapeRequest {
	show_offline_evidence?: boolean;
	selected_scrapers: string[];
	force?: boolean;
}

export interface PosterCropRequest {
	x: number;
	y: number;
	width: number;
	height: number;
	max_poster_height?: number;
	expected_poster_revision?: number;
	expected_poster_fingerprint?: string;
}

// Normalized manual poster crop geometry (0–1 fractions of the
// full-size source image), or null when no applyable crop is stored.
export interface CropBounds {
	x: number;
	y: number;
	width: number;
	height: number;
	source_aspect?: number;
	source_fingerprint?: string;
}

export interface PosterCropResponse {
	cropped_poster_url: string;
	poster_crop_bounds: CropBounds | null;
	poster_crop_source_full: boolean;
	should_crop_poster: boolean;
	original_poster_url?: string;
	original_cropped_poster_url?: string;
	original_should_crop_poster?: boolean | null;
	/** Fresh post-commit revision — clients advance their CAS baseline from it. */
	revision?: number;
	/** Per-part post-commit revisions keyed by result_id (multipart-safe). */
	revisions?: Record<string, number>;
	poster_revision?: number;
	poster_fingerprint?: string;
}

export interface PosterFromURLRequest {
	url: string;
}

export interface PosterFromURLResponse {
	cropped_poster_url: string;
	poster_url: string;
	/** Fresh post-commit revision (CAS baseline). */
	revision?: number;
	/** Per-part post-commit revisions keyed by result_id (multipart-safe). */
	revisions?: Record<string, number>;
	poster_revision?: number;
	poster_fingerprint?: string;
}

export interface ScraperRating {
	score?: number;
	votes?: number;
}

// ActressInfo is the scraper-side actress shape (raw, pre-aggregation). It is a
// subset of the persisted Actress model — no DB id/aliases.
export interface ActressInfo {
	dmm_id?: number;
	first_name?: string;
	last_name?: string;
	japanese_name?: string;
	thumb_url?: string;
}

// Source evidence stays separate from ActressInfo and canonical actress identities.
// The array on ScraperResult is aligned with actresses; an absent entry is not verification.
export interface CastNameProvenance {
	source: string;
	source_id: string;
	display_name: string;
	state: 'unknown_order' | 'user_corrected' | 'native_unsplit' | 'single_name';
}

export interface ActressNameOverride {
	source_name: string;
	first_name: string;
	last_name: string;
}

export interface ActressNameOverrideResponse {
	rule: ActressNameOverride | null;
}

export interface SaveActressNameOverrideRequest extends ActressNameOverride {
	// Explicit null means no existing correction. Omission is never a blind overwrite.
	expected_rule: ActressNameOverride | null;
}

// ScraperResult is the raw per-source result retained in-memory for the review
// source viewer. Mirrors backend models.ScraperResult JSON.
export interface ScraperResult {
	source?: string;
	source_url?: string;
	language?: string;
	id?: string;
	content_id?: string;
	title?: string;
	original_title?: string;
	description?: string;
	release_date?: string;
	runtime?: number;
	director?: string;
	maker?: string;
	label?: string;
	series?: string;
	rating?: ScraperRating;
	actresses?: ActressInfo[];
	cast_name_provenance?: (CastNameProvenance | null)[];
	genres?: string[];
	poster_url?: string;
	cover_url?: string;
	should_crop_poster?: boolean;
	screenshot_urls?: string[];
	trailer_url?: string;
	translations?: MovieTranslation[];
}

/** Historical read-only source assertions, never Movie fields or verified DMM identity. */
export interface OfflineEvidenceObservation {
	source: string;
	source_id?: string;
	outcome: string;
	japanese_name?: string;
	aliases?: string[];
	source_url?: string;
	observed_at?: string;
	dataset_sha256?: string;
	parser_revision?: string;
}

export interface OfflineEvidenceReport {
	outcome: string;
	snapshot_digest?: string;
	admitted_at: string;
	recovered?: boolean;
	observations?: OfflineEvidenceObservation[];
}

export interface SourceResultsResponse {
	offline_evidence?: OfflineEvidenceReport;
	results: ScraperResult[];
}

export interface FieldOverrideRequest {
	field: string;
	source: string;
}

export interface FieldOverrideResponse {
	movie?: Movie;
	field_sources?: Record<string, string>;
	actress_sources?: Record<string, string>;
	/** Fresh post-commit revision (CAS baseline). */
	revision?: number;
	/** Per-part post-commit revisions keyed by result_id (multipart-safe). */
	revisions?: Record<string, number>;
}

export interface BatchRescrapeRequest {
	show_offline_evidence?: boolean;
	force?: boolean;
	selected_scrapers?: string[];
	manual_search_input?: string;
	preset?: 'conservative' | 'gap-fill' | 'aggressive'; // Merge strategy preset (overrides scalar/array)
	scalar_strategy?:
		| 'prefer-nfo'
		| 'prefer-scraper'
		| 'preserve-existing'
		| 'fill-missing-only'
		| 'merge-arrays';
	array_strategy?: 'merge' | 'replace';
}

export interface BatchRescrapeResponse {
	offline_evidence?: OfflineEvidenceReport;
	movie: Movie;
	field_sources?: Record<string, string>;
	actress_sources?: Record<string, string>;
	/**
	 * Translation warning fields produced by THIS rescrape; omitted when the
	 * rescrape was translation-clean (this endpoint emits no progress
	 * broadcast, so absence means clear, not "unknown").
	 */
	translation_warning?: string;
	translation_warning_code?: TranslationWarningCode;
	/** Fresh post-commit result revision (CAS baseline). */
	revision?: number;
	revisions?: Record<string, number>;
}

export interface BulkRescrapeRequest {
	show_offline_evidence?: boolean;
	movie_ids: string[];
	selected_scrapers?: string[];
	force?: boolean;
	preset?: 'conservative' | 'gap-fill' | 'aggressive';
	scalar_strategy?:
		| 'prefer-nfo'
		| 'prefer-scraper'
		| 'preserve-existing'
		| 'fill-missing-only'
		| 'merge-arrays';
	array_strategy?: 'merge' | 'replace';
}

export interface BulkRescrapeMovieResult {
	movie_id: string;
	status: 'success' | 'failed';
	error?: string;
	movie?: Movie;
	/** Machine-readable translation warning classification (omitted when clean). */
	translation_warning_code?: TranslationWarningCode;
}

export interface BulkRescrapeResponse {
	results: BulkRescrapeMovieResult[];
	succeeded: number;
	failed: number;
	job: BatchJobResponse;
}

export interface DataSource {
	source: string; // "scraper" or "nfo"
	confidence: number; // 0.0-1.0
	last_updated?: string; // ISO 8601 timestamp
}

export interface MergeStatistics {
	total_fields: number;
	from_scraper: number;
	from_nfo: number;
	merged_arrays: number;
	conflicts_resolved: number;
	empty_fields: number;
}

export interface FieldDifference {
	field: string;
	nfo_value?: string | number | boolean | null;
	scraped_value?: string | number | boolean | null;
	merged_value?: string | number | boolean | null;
	reason?: string;
}

export interface ExistingNFOResponse {
	existing_nfo?: Movie;
	nfo_differences?: FieldDifference[];
}

export interface NFOComparisonRequest {
	nfo_path?: string;
	preset?: 'conservative' | 'gap-fill' | 'aggressive';
	scalar_strategy?:
		| 'prefer-nfo'
		| 'prefer-scraper'
		| 'preserve-existing'
		| 'fill-missing-only'
		| 'merge-arrays';
	array_strategy?: 'merge' | 'replace';
	selected_scrapers?: string[];
}

export interface NFOComparisonResponse {
	movie_id: string;
	nfo_exists: boolean;
	nfo_path?: string;
	nfo_data?: Movie;
	scraped_data?: Movie;
	merged_data?: Movie;
	provenance?: Record<string, DataSource>;
	merge_stats?: MergeStatistics;
	differences?: FieldDifference[];
}

export interface BatchScrapeResponse {
	job_id: string;
}

export type ScraperErrorKind =
	| 'not_found'
	| 'unavailable'
	| 'rate_limited'
	| 'blocked'
	| 'no_metadata_source'
	| 'unknown';

export type FileResultErrorCode =
	| ScraperErrorKind
	| 'credit_conflict'
	| 'credit_status_unavailable';

export interface FileResult {
	offline_evidence?: OfflineEvidenceReport;
	recovery_warning?: string;
	video_collision?: { code: string; collision: VideoCollision };
	video_outcome?: 'installed' | 'replaced' | 'skipped' | 'same-file';
	result_id: string;
	file_path: string;
	movie_id: string;
	status: string;
	/** POSTER-WRITE-HARDENING D12: server CAS token for review saves. */
	revision?: number;
	error?: string;
	error_code?: FileResultErrorCode;
	error_scrapers?: string[];
	/**
	 * Translation warning fields (full results). Slim payloads carry the code
	 * only, so mid-run badges must key off `translation_warning_code` alone.
	 */
	translation_warning?: string;
	translation_warning_code?: TranslationWarningCode;
	field_sources?: Record<string, string>;
	actress_sources?: Record<string, string>;
	movie?: Movie;
	started_at: string;
	ended_at?: string;
	is_multi_part: boolean;
	part_number: number;
	part_suffix: string;
}

export interface BatchJobResponse {
	/** Unambiguous original source directory; validate availability when returning. */
	browse_source_path?: string;
	id: string;
	status: string;
	total_files: number;
	completed: number;
	failed: number;
	operation_count: number;
	reverted_count: number;
	// Terminal completed-noop rows (authorized duplicate skips; codex P2,
	// PR #241 F2) — non-revertible; revertible = operation_count − reverted_count − noop_count.
	noop_count: number;
	excluded: Record<string, boolean>;
	progress: number;
	destination: string;
	results: Record<string, FileResult>;
	files?: string[];
	started_at: string;
	completed_at?: string;
	apply_generation?: number;
	operation_mode_override?: string;
	update: boolean;
	persist_error?: string;
	apply_plan?: BatchApplyPlan;
	profile_id?: string;
	profile_name?: string;
	profile_missing?: boolean;
	actress_sort_order?: OutputConfig['actress_sort_order'];
}

export interface ProgressMessage {
	recovery_warning?: string;
	job_id: string;
	file_index: number;
	file_path: string;
	status: string;
	progress: number;
	message: string;
	error?: string;
	message_code?: string;
	message_args?: Record<string, unknown>;
	// Authoritative job-level counts stamped by the backend (see
	// batch.stampJobCounts) on every emitted message, so frontend consumers can
	// compute monotonic progress WITHOUT inferring totals from message counts
	// (the iter-6 MAJOR regression, revert 30e6e53f). Optional/omitted on the
	// wire before the job snapshot is available; consumers fall back to REST.
	total_files?: number;
	completed?: number;
	failed?: number;
	apply_generation?: number;
}

export interface Genre {
	id?: number;
	name: string;
}

export interface GenreReplacement {
	id: number;
	original: string;
	replacement: string;
	created_at: string;
	updated_at: string;
}

export interface GenreReplacementListResponse {
	replacements: GenreReplacement[];
	count: number;
	total: number;
	limit: number;
	offset: number;
}

export interface GenreReplacementCreateRequest {
	original: string;
	replacement: string;
}

export interface GenreReplacementUpdateRequest {
	original: string;
	replacement: string;
}

export interface IgnoredGenresResponse {
	ignored_genres: string[];
	count: number;
}

export interface FavoriteGenresResponse {
	favorites: string[];
	count: number;
}

export interface GenreListUpdateRequest {
	genres: string[];
}

export interface GenreAddRequest {
	genre: string;
}

export type WordMatchMode = 'literal' | 'wildcard';

export interface WordReplacement {
	id: number;
	original: string;
	replacement: string;
	match_mode?: WordMatchMode;
	created_at: string;
	updated_at: string;
}

export interface WordReplacementListResponse {
	replacements: WordReplacement[];
	count: number;
	total: number;
	limit: number;
	offset: number;
}

export interface WordReplacementCreateRequest {
	original: string;
	replacement: string;
	match_mode?: WordMatchMode;
}

export interface WordReplacementUpdateRequest {
	original: string;
	replacement: string;
	match_mode?: WordMatchMode;
}

export interface Movie {
	id: string;
	code?: string;
	content_id?: string;
	title: string;
	display_title?: string;
	original_title?: string;
	description?: string;
	release_date?: string;
	release_year?: number;
	runtime?: number;
	director?: string;
	maker?: string;
	label?: string;
	series?: string;
	rating_score?: number;
	rating_votes?: number;
	genres?: Genre[];
	actresses?: Actress[];
	credits?: MovieCredit[];
	cast_version?: string;
	actress_order?: 'manual' | 'reset';
	actress_order_version?: string;
	cover_url?: string;
	poster_url?: string;
	cropped_poster_url?: string;
	should_crop_poster?: boolean;
	poster_crop_bounds?: CropBounds | null;
	poster_crop_source_full?: boolean;
	original_poster_url?: string;
	original_cropped_poster_url?: string;
	original_should_crop_poster?: boolean | null;
	original_cover_url?: string;
	screenshot_urls?: string[];
	trailer_url?: string;
	original_filename?: string;
	source_name?: string;
	source_url?: string;
	translations?: MovieTranslation[];
	created_at?: string;
	updated_at?: string;
}

export interface MovieTranslation {
	id?: number;
	movie_id?: string;
	language?: string;
	title?: string;
	original_title?: string;
	description?: string;
	director?: string;
	maker?: string;
	label?: string;
	series?: string;
	source_name?: string;
	created_at?: string;
	updated_at?: string;
}

export interface Actress {
	id?: number;
	dmm_id?: number;
	first_name?: string;
	last_name?: string;
	japanese_name?: string;
	thumb_url?: string;
	aliases?: string;
	verified?: boolean;
	origin?: string;
	name_key?: string;
	// ThumbEdited marks an explicit user edit of thumb_url for this save; it is
	// never persisted and never returned authoritatively by the API.
	thumb_edited?: boolean;
}

export type CreditOrigin = 'scrape' | 'user';

export interface MovieCredit {
	id?: number;
	movie_content_id?: string;
	actress_id?: number;
	credited_name?: string;
	credited_japanese_name?: string;
	reported_thumb_url?: string;
	source?: string;
	origin?: string;
	order_index?: number;
	manual_order?: number;
	order_pinned?: boolean;
	override_name?: string;
	user_override?: boolean;
	suppressed?: boolean;
	legacy_inferred?: boolean;
	display_force_canonical?: boolean;
	render_visible?: boolean;
	actress?: Actress;
	created_at?: string;
	updated_at?: string;
}

export type CollisionField = 'credited_name' | 'reported_thumb_url' | 'identity_link';

export type CollisionResolution = 'keep_identity' | 'adopt_canonical' | 'adopt_alias' | 'reassign';

export interface CreditCollision {
	id: number;
	credit_id: number;
	movie_content_id: string;
	field: CollisionField;
	reported_value: string;
	canonical_value: string;
	status: 'open' | 'resolved';
	resolution?: string;
	occurrences: number;
	current_actress_id: number;
	// Current catalog context, not the historical scrape or competing matches.
	current_actress?: Pick<
		Actress,
		'id' | 'dmm_id' | 'first_name' | 'last_name' | 'japanese_name' | 'verified'
	> | null;
	sources_seen?: string;
	user_pinned?: boolean;
	last_seen_at?: string;
	created_at?: string;
	updated_at?: string;
	allowed_resolutions: CollisionResolution[];
}

export interface CandidateListResponse {
	candidates: Actress[];
	total: number;
}

export interface CollisionResolveRequest {
	resolution: CollisionResolution;
	target_actress_id?: number;
}

export type CollisionPolicy = 'block' | 'auto_keep' | 'auto_alias';

export type ActressFilter =
	| 'missing_dmm'
	| 'has_dmm'
	| 'missing_thumbnail'
	| 'missing_japanese_name'
	| 'japanese_name_only'
	| 'missing_metadata';

export interface ActressListParams {
	filter?: ActressFilter;
	limit?: number;
	offset?: number;
	q?: string;
	sort_by?: 'name' | 'japanese_name' | 'id' | 'dmm_id' | 'updated_at' | 'created_at';
	sort_order?: 'asc' | 'desc';
}

export interface ActressListResponse {
	actresses: Actress[];
	count: number;
	total: number;
	limit: number;
	offset: number;
}

export interface ActressUpsertRequest {
	dmm_id?: number;
	first_name?: string;
	last_name?: string;
	japanese_name?: string;
	thumb_url?: string;
	aliases?: string;
}

export interface CandidatePromotionRequest {
	first_name?: string;
	last_name?: string;
	japanese_name?: string;
	thumb_url?: string;
}

export type ActressMergeResolution = 'target' | 'source';
export type ActressMergePolicy = 'fill_empty' | 'preserve_target';

export interface ActressAliasGroup {
	canonical: string;
	names: string[];
}

export interface ActressMergePreviewRequest {
	target_id: number;
	source_id: number;
	policy?: ActressMergePolicy;
	resolutions?: Record<string, ActressMergeResolution>;
}

export interface ActressMergeConflict {
	field: 'dmm_id' | 'first_name' | 'last_name' | 'japanese_name' | 'thumb_url';
	target_value?: string | number | boolean | null;
	source_value?: string | number | boolean | null;
	default_resolution: ActressMergeResolution;
}

export interface ActressMergeField extends ActressMergeConflict {
	result_value: string | number | boolean | null;
}

export interface ActressMergePreviewResponse {
	policy: ActressMergePolicy;
	fields: ActressMergeField[];
	target: Actress;
	source: Actress;
	proposed_merged: Actress;
	conflicts: ActressMergeConflict[];
	default_resolutions: Record<string, ActressMergeResolution>;
}

export interface ActressMergeRequest {
	target_id: number;
	source_id: number;
	policy?: ActressMergePolicy;
	resolutions?: Record<string, ActressMergeResolution>;
}

export interface ActressMergeResponse {
	merged_actress: Actress;
	merged_from_id: number;
	updated_movies: number;
	conflicts_resolved: number;
	aliases_added: number;
}

export interface ErrorResponse {
	error: string;
	code?: string;
	params?: Record<string, unknown> | null;
	errors?: string[];
}

export interface AuthStatusResponse {
	initialized: boolean;
	authenticated: boolean;
	username?: string;
	session_id?: string;
}

export interface AuthCredentialsRequest {
	username: string;
	password: string;
	remember_me?: boolean;
}

export interface HealthResponse {
	status: string;
	scrapers: string[];
	version?: string;
	commit?: string;
	build_date?: string;
}

export interface UpdateRequest {
	expected_apply_generation?: number;
	overrides?: ReviewApplyOverrides;
	force_overwrite?: boolean;
	overwrite_existing_media?: boolean;
	preserve_nfo?: boolean;
	preset?: 'conservative' | 'gap-fill' | 'aggressive';
	scalar_strategy?:
		| 'prefer-nfo'
		| 'prefer-scraper'
		| 'preserve-existing'
		| 'fill-missing-only'
		| 'merge-arrays';
	array_strategy?: 'merge' | 'replace';
	skip_nfo?: boolean;
	skip_download?: boolean;
	retry_file_paths?: string[];
}

export interface OrganizeRequest {
	video_collision_policy?: VideoCollisionPolicy;
	video_collision_decisions?: Record<string, VideoCollisionDecision>;
	expected_apply_generation?: number;
	overrides?: ReviewApplyOverrides;
	destination: string;
	copy_only?: boolean;
	link_mode?: 'hard' | 'soft';
	operation_mode?: OperationMode;
	skip_nfo?: boolean;
	skip_download?: boolean;
	retry_file_paths?: string[];
}

export interface OrganizeResponse {
	message: string;
	apply_generation?: number;
}

export interface OrganizePreviewRequest {
	overrides?: ReviewApplyOverrides;
	destination: string;
	copy_only?: boolean;
	link_mode?: 'hard' | 'soft';
	operation_mode?: OperationMode;
	skip_nfo?: boolean;
	skip_download?: boolean;
	movie?: Movie;
}

export interface OrganizePreviewResponse {
	video_collisions?: VideoCollision[];
	folder_name: string;
	file_name: string;
	subfolder_path?: string; // Subfolder hierarchy relative to destination (e.g. "Studio/2025")
	full_path: string;
	video_files?: string[]; // For multi-part files: all video file paths
	nfo_path?: string; // Single NFO (backward compatibility) - empty if NFO disabled
	nfo_paths?: string[]; // For per_file=true multi-part: all NFO file paths
	poster_path?: string; // Empty if cover/poster download disabled
	fanart_path?: string; // Empty if fanart download disabled
	extrafanart_path?: string; // Empty if extrafanart download disabled
	screenshots?: string[]; // Empty if extrafanart download disabled
	trailer_path?: string; // Empty if trailer download disabled or no trailer URL
	source_path?: string; // Original file path (for in-place modes)
	operation_mode?: string;
	effective_apply?: EffectiveApplyPlan;
}

export interface DisplayTitlePreviewRequest {
	movie: Movie;
}

export interface DisplayTitlePreviewResponse {
	display_title: string;
}

export interface ScraperOption {
	key: string;
	label: string;
	description: string;
	type: string; // 'boolean', 'string', 'number', etc.
	default?: string | number | boolean;
	min?: number; // For number type
	max?: number; // For number type
	unit?: string; // For number type (e.g., 'seconds', 'MB')
	choices?: { value: string; label: string }[]; // For select type
}

export interface ScraperInfo {
	name: string;
	display_title: string;
	enabled: boolean;
	options?: ScraperOption[];
}

export interface Scraper {
	name: string;
	display_title: string;
	enabled: boolean;
	options?: Record<string, string | number | boolean>;
}

export interface AvailableScrapersResponse {
	scrapers: ScraperInfo[];
}

export interface ProxyTestRequest {
	mode: 'direct' | 'flaresolverr';
	proxy: ProxyConfig;
	flaresolverr?: FlareSolverrConfig;
	target_url?: string;
}

export interface ProxyTestResponse {
	success: boolean;
	mode: 'direct' | 'flaresolverr';
	target_url: string;
	status_code?: number;
	duration_ms: number;
	message: string;
	proxy_url?: string;
	flaresolverr_url?: string;
	verification_token?: string;
	token_expires_at?: number;
}

export interface TranslationModelsRequest {
	provider: 'openai' | 'openai-compatible' | 'anthropic';
	base_url: string;
	api_key: string;
}

export interface TranslationModelsResponse {
	models: string[];
}

export interface OpenAICompatibleTranslationConfig {
	base_url: string;
	api_key: string;
	model: string;
	enable_thinking?: boolean | null;
}

export interface AnthropicTranslationConfig {
	base_url: string;
	api_key: string;
	model: string;
}

export interface DeepLUsageRequest {
	mode: string;
	base_url: string;
	api_key: string;
}

export interface DeepLUsageResponse {
	character_count: number;
	character_limit: number;
	start_time?: string;
	end_time?: string;
	api_key_character_count?: number;
	api_key_character_limit?: number;
}

export interface TestResult {
	success: boolean;
	timestamp: number;
	message?: string;
	configSnapshot?: string;
	verificationToken?: string;
	tokenExpiresAt?: number;
}

export interface BrowserConfig {
	enabled: boolean;
	binary_path?: string;
	timeout: number;
	max_retries: number;
	headless: boolean;
	stealth_mode: boolean;
	window_width: number;
	window_height: number;
	slow_mo: number;
	block_images: boolean;
	block_css: boolean;
	user_agent?: string;
	debug_visible: boolean;
}

export interface ServerConfig {
	host: string;
	port: number;
}

export interface RateLimitConfig {
	requests_per_minute: number;
}

export interface SecurityConfig {
	allowed_directories: string[];
	denied_directories: string[];
	max_files_per_scan: number;
	scan_timeout_seconds: number;
	allowed_origins: string[];
	allow_unc: boolean;
	allowed_unc_servers: string[];
	rate_limit: RateLimitConfig;
	trusted_proxies: string[];
	force_secure_cookies: boolean;
}

export interface SecurityUpdateRequest {
	allowed_directories: string[];
	denied_directories: string[];
	allow_unc: boolean;
	allowed_unc_servers: string[];
}

export interface SecurityUpdateResponse {
	security: SecurityConfig;
}

export interface APIConfig {
	security: SecurityConfig;
}

export interface SystemConfig {
	umask: string;
	version_check_enabled: boolean;
	version_check_interval_hours: number;
	temp_dir: string;
	image_cache_enabled: boolean;
	image_cache_ttl_hours: number;
	image_cache_max_size_mb: number;
}

export interface ProxyProfile {
	url: string;
	username: string;
	password: string;
}

export interface ProxyConfig {
	enabled: boolean;
	profile?: string;
	default_profile?: string;
	profiles?: Record<string, ProxyProfile>;
}

export interface FlareSolverrConfig {
	enabled: boolean;
	url: string;
	timeout: number;
	max_retries: number;
	session_ttl: number;
}

export interface ScraperSettings {
	enabled: boolean;
	language: string;
	timeout: number;
	rate_limit: number;
	retry_count: number;
	user_agent: string;
	proxy?: ProxyConfig;
	download_proxy?: ProxyConfig;
	base_url?: string;
	use_flaresolverr: boolean;
	use_browser: boolean;
	scrape_actress?: boolean | null;
	cookies?: Record<string, string>;
	[key: string]: unknown | null;
}

export interface NFOConfig {
	enabled?: boolean;
	display_title?: string;
	filename_template?: string;
	first_name_order?: boolean;
	actress_language_ja?: boolean;
	per_file?: boolean;
	unknown_actress_mode?: string;
	unknown_actress_text?: string;
	actress_as_tag?: boolean;
	add_generic_role?: boolean;
	alt_name_role?: boolean;
	use_credited_name?: boolean;
	include_originalpath?: boolean;
	include_stream_details?: boolean;
	include_fanart?: boolean;
	include_trailer?: boolean;
	include_actress_images?: boolean;
	rating_source?: string;
	tag?: string[];
	tagline?: string;
	credits?: string[];
}

export interface TranslationFieldsConfig {
	title?: boolean;
	original_title?: boolean;
	description?: boolean;
	director?: boolean;
	maker?: boolean;
	label?: boolean;
	series?: boolean;
	genres?: boolean;
	actresses?: boolean;
	[key: string]: boolean | undefined;
}

export interface OpenAITranslationConfig {
	base_url?: string;
	api_key?: string;
	model?: string;
}

export interface DeepLTranslationConfig {
	mode?: string;
	base_url?: string;
	api_key?: string;
}

export interface GoogleTranslationConfig {
	mode?: string;
	base_url?: string;
	api_key?: string;
}

export interface TranslationConfig {
	enabled?: boolean;
	provider?: string;
	source_language?: string;
	target_language?: string;
	timeout_seconds?: number;
	apply_to_primary?: boolean;
	overwrite_existing_target?: boolean;
	fields?: TranslationFieldsConfig;
	openai?: OpenAITranslationConfig;
	deepl?: DeepLTranslationConfig;
	google?: GoogleTranslationConfig;
	openai_compatible?: OpenAICompatibleTranslationConfig;
	anthropic?: AnthropicTranslationConfig;
}

export interface ActressDatabaseConfig {
	enabled?: boolean;
	auto_add?: boolean;
	convert_alias?: boolean;
	collision_policy?: string;
}

export interface GenreReplacementConfig {
	enabled?: boolean;
	auto_add?: boolean;
}

export interface TagDatabaseConfig {
	enabled?: boolean;
}

export interface WordReplacementConfig {
	enabled?: boolean;
}

export interface CompletenessTierDefinition {
	weight: number;
	fields: string[];
}

export interface CompletenessTierConfig {
	essential: CompletenessTierDefinition;
	important: CompletenessTierDefinition;
	nice_to_have: CompletenessTierDefinition;
}

export interface CompletenessConfig {
	enabled: boolean;
	tiers: CompletenessTierConfig;
}

export interface MetadataConfig {
	offline_scrape_evidence?: {
		enabled: boolean;
		artifact_directory: string;
		max_age_hours: number;
	};
	priority?: Record<string, string[]>;
	actress_database?: ActressDatabaseConfig;
	genre_replacement?: GenreReplacementConfig;
	word_replacement?: WordReplacementConfig;
	tag_database?: TagDatabaseConfig;
	translation?: TranslationConfig;
	ignore_genres?: string[];
	required_fields?: string[];
	nfo?: NFOConfig;
	completeness?: CompletenessConfig;
	r18dev_dump?: R18DevDumpConfig;
}

export interface R18DevDumpConfig {
	enabled: boolean;
	path: string;
	lookup_strategy?: 'balanced' | 'legacy' | '';
	max_age_days?: number;
}

export interface MatchingConfig {
	extensions: string[];
	min_size_mb: number;
	exclude_patterns: string[];
	regex_enabled: boolean;
	regex_pattern: string;
}

export interface OutputConfig {
	folder_format: string;
	file_format: string;
	subfolder_format: string[];
	actress_delimiter: string;
	actress_sort_order?: 'original' | 'alphabetical_asc' | 'alphabetical_desc';
	max_title_length: number;
	max_path_length: number;
	first_name_order?: boolean;
	actress_language_ja?: boolean;
	max_poster_height: number;
	max_image_width?: number;
	max_image_height?: number;
	max_image_size_kb?: number;
	image_quality?: number;
	poster_fallback_mode?: '' | 'legacy' | 'center' | 'fit';
	move_subtitles: boolean;
	move_files?: boolean;
	subtitle_extensions: string[];
	operation_mode: OperationMode;
	rename_file: boolean;
	allow_revert: boolean;
	group_actress: boolean;
	group_actress_min?: number;
	group_actress_name: string;
	group_unknown_actress_name?: string;
	poster_format: string;
	fanart_format: string;
	trailer_format: string;
	screenshot_format: string;
	screenshot_folder: string;
	screenshot_padding: number;
	actress_folder: string;
	actress_format: string;
	download_cover: boolean;
	download_poster: boolean;
	download_extrafanart: boolean;
	download_trailer: boolean;
	download_actress: boolean;
	download_timeout: number;
	download_proxy: ProxyConfig;
}

export interface DatabaseConfig {
	type: string;
	dsn: string;
	log_level: string;
}

export interface MediaInfoConfig {
	cli_enabled: boolean;
	cli_path: string;
	cli_timeout: number;
}

export interface FavoritesConfig {
	genre?: string[];
}

// Interface locale preference shared by the Web UI and TUI.
export interface UIConfig {
	// "auto" resolves per environment (browser/OS); otherwise a BCP 47 tag.
	language: string;
}

export interface WebUIConfig {
	default_review_view?: string;
	favorites?: FavoritesConfig;
}

export interface ScrapersConfig {
	user_agent?: string;
	referer?: string;
	timeout_seconds?: number;
	request_timeout_seconds?: number;
	priority?: string[];
	flaresolverr?: FlareSolverrConfig;
	scrape_actress?: boolean;
	browser?: BrowserConfig;
	proxy?: ProxyConfig;
	trusted_media_cidrs?: string[];
	[key: string]:
		| ScraperSettings
		| string
		| number
		| boolean
		| null
		| string[]
		| FlareSolverrConfig
		| BrowserConfig
		| ProxyConfig
		| undefined;
}

// Config types
export interface PerformanceConfig {
	max_workers: number;
	worker_timeout: number;
	buffer_size: number;
	update_interval: number;
}

export interface LoggingConfig {
	level?: string;
	format?: string;
	output?: string;
	max_size_mb?: number;
	max_backups?: number;
	max_age_days?: number;
	compress?: boolean;
}

export interface ConfigWarning {
	field: string;
	scrapers: string[];
	message: string;
}

export interface Config {
	config_version?: number;
	ui?: UIConfig;
	server?: ServerConfig;
	api?: APIConfig;
	system?: SystemConfig;
	scrapers?: ScrapersConfig;
	metadata?: MetadataConfig;
	file_matching?: MatchingConfig;
	output?: OutputConfig;
	database?: DatabaseConfig;
	logging?: LoggingConfig;
	performance?: PerformanceConfig;
	mediainfo?: MediaInfoConfig;
	webui?: WebUIConfig;
	warnings?: ConfigWarning[];
}

export interface SettingsConfig {
	config_version?: number;
	ui: UIConfig;
	server: ServerConfig;
	api: APIConfig;
	system: SystemConfig;
	scrapers: ScrapersConfig;
	metadata: MetadataConfig;
	file_matching: MatchingConfig;
	output: OutputConfig;
	database: DatabaseConfig;
	logging: LoggingConfig;
	performance: PerformanceConfig;
	mediainfo: MediaInfoConfig;
	webui: WebUIConfig;
	warnings?: ConfigWarning[];
}

// History types
export interface HistoryRecord {
	id: number;
	movie_id: string;
	batch_job_id?: string;
	operation: 'scrape' | 'organize' | 'download' | 'nfo';
	original_path: string;
	new_path: string;
	status: 'success' | 'failed' | 'reverted' | 'skipped';
	error_message: string;
	metadata: string;
	dry_run: boolean;
	created_at: string;
}

export interface HistoryStats {
	total: number;
	success: number;
	failed: number;
	reverted: number;
	by_operation: {
		scrape: number;
		organize: number;
		download: number;
		nfo: number;
	};
}

export interface HistoryListResponse {
	records: HistoryRecord[];
	total: number;
	limit: number;
	offset: number;
}

export interface HistoryListParams {
	limit?: number;
	offset?: number;
	operation?: string;
	status?: string;
	movie_id?: string;
}

export interface DeleteHistoryBulkParams {
	older_than_days?: number;
	movie_id?: string;
}

export interface DeleteHistoryBulkResponse {
	deleted: number;
}

// Batch job types (History & Revert — Phase 5)
export interface JobListItem {
	id: string;
	status: string;
	total_files: number;
	completed: number;
	failed: number;
	operation_count: number;
	reverted_count: number;
	// Omitted when zero (server-side omitempty). Terminal + non-revertible —
	// see BatchJobResponse.noop_count.
	noop_count?: number;
	progress: number;
	destination: string;
	started_at: string;
	completed_at?: string;
	organized_at?: string;
	reverted_at?: string;
	// Lifecycle phase marker from the persisted results envelope ("" for
	// legacy/idle jobs). "scrape" | "apply" while running — lets consumers
	// tell an in-flight scrape apart from an organize/apply job, which shares
	// the "running" status (codex P2, PR #253).
	current_phase?: string;
}

export interface JobListResponse {
	jobs: JobListItem[];
}

export interface OperationItem {
	id: number;
	movie_id: string;
	original_path: string;
	new_path: string;
	operation_type: string;
	revert_status: string;
	reverted_at?: string;
	in_place_renamed: boolean;
	created_at: string;
}

export interface OperationListResponse {
	job_id: string;
	job_status: string;
	operations: OperationItem[];
	total: number;
}

export interface RevertResultResponse {
	job_id: string;
	status: string;
	total: number;
	succeeded: number;
	failed: number;
	skipped: number;
	errors?: RevertFileError[];
}

export interface RevertFileError {
	operation_id: number;
	movie_id: string;
	original_path: string;
	new_path: string;
	error: string;
	outcome?: string;
	reason?: string;
}

// Event types (Logs page)
export interface EventItem {
	id: number;
	event_type: string;
	severity: string;
	message: string;
	context: string;
	source: string;
	created_at: string;
}

export interface EventListResponse {
	events: EventItem[];
	total: number;
}

export interface EventStatsResponse {
	total: number;
	by_type: Record<string, number>;
	by_severity: Record<string, number>;
	by_source: Record<string, number>;
}

export interface EventListParams {
	type?: string;
	severity?: string;
	source?: string;
	start?: string;
	end?: string;
	limit?: number;
	offset?: number;
}

export interface DeleteEventsParams {
	older_than_days: number;
}

export interface DeleteEventsResponse {
	deleted: number;
	message: string;
}

// One copy-pasteable upgrade command plus a stable semantic key the UI maps
// to a localized label (mirrors internal/system.UpgradeCommand).
export interface UpgradeCommand {
	key: string;
	command: string;
}

export interface VersionStatusResponse {
	current: string;
	latest: string;
	update_available: boolean;
	prerelease: boolean;
	checked_at: string;
	source: string;
	install_environment: 'docker' | 'desktop' | 'cli';
	upgrade_instructions?: string;
	upgrade_commands?: UpgradeCommand[];
	error?: string;
}

// Desktop self-upgrade (desktop builds only). POST /api/v1/desktop/upgrade
// triggers a bundle download → verify → stage → relaunch cycle. On 200 the old
// app window closes and a new one opens at a fresh server port (the redirector
// self-heals the webview), so the client just holds its spinner — no polling.
export interface DesktopUpgradeRequest {
	force?: boolean;
}

export interface DesktopUpgradeResponse {
	status: 'up-to-date' | 'relaunching';
	version?: string;
}

export type DesktopUpgradeState =
	| 'idle'
	| 'downloading'
	| 'verifying'
	| 'staging'
	| 'swapping'
	| 'relaunching'
	| 'failed';

export interface DesktopUpgradeStatus {
	state: DesktopUpgradeState;
	version?: string;
	error?: string;
}

// Import/Export types
export interface ImportResponse {
	imported: number;
	skipped: number;
	errors: number;
}

export interface GenreReplacementsImportRequest {
	replacements: { original: string; replacement: string }[];
}

export interface WordReplacementsImportRequest {
	replacements: { original: string; replacement: string; match_mode?: WordMatchMode }[];
	includeDefaults?: boolean;
}

export interface ActressesImportRequest {
	actresses: ActressUpsertRequest[];
}

export interface BatchExcludeRequest {
	result_ids: string[];
}

export interface BatchExcludeFailed {
	result_id: string;
	error: string;
}

export interface BatchExcludeResponse {
	excluded: string[];
	failed: BatchExcludeFailed[];
	job: BatchJobResponse;
}

export interface DumpStatus {
	present: boolean;
	running: boolean;
	last_error?: string;
	last_error_kind?: string;
	row_count?: number;
	source_url?: string;
	source_date?: string;
	imported_at?: string;
	path: string;
	size_bytes?: number;
	enabled: boolean;
}

export interface DumpSearchMatch {
	content_id: string;
	dvd_id?: string;
	release_date?: string;
	service_code?: string;
}

export interface DumpSearchResult {
	query: string;
	content_id: string | null;
	dvd_id: string | null;
	state?: 'mapped' | 'no_dvd_id';
	matches?: DumpSearchMatch[];
}

export interface ScraperSettingsOverride {
	enabled?: boolean;
	language?: string;
	extra?: Record<string, unknown>;
}

export interface ScrapersOverride {
	priority?: string[];
	scrape_actress?: boolean;
	overrides?: Record<string, ScraperSettingsOverride>;
}

export interface NFOOverride {
	enabled?: boolean;
	per_file?: boolean;
	include_fanart?: boolean;
	include_trailer?: boolean;
	include_stream_details?: boolean;
	include_originalpath?: boolean;
	actress_as_tag?: boolean;
	add_generic_role?: boolean;
	alt_name_role?: boolean;
	use_credited_name?: boolean;
	include_actress_images?: boolean;
	display_title?: string;
	filename_template?: string;
	first_name_order?: boolean;
	actress_language_ja?: boolean;
	rating_source?: string;
	tagline?: string;
	unknown_actress_mode?: string;
	unknown_actress_text?: string;
	tag?: string[];
	credits?: string[];
}

export interface TranslationFieldsOverride {
	title?: boolean;
	original_title?: boolean;
	description?: boolean;
	director?: boolean;
	maker?: boolean;
	label?: boolean;
	series?: boolean;
	genres?: boolean;
	actresses?: boolean;
}

export interface TranslationOverride {
	enabled?: boolean;
	provider?: string;
	source_language?: string;
	target_language?: string;
	apply_to_primary?: boolean;
	overwrite_existing_target?: boolean;
	fields?: TranslationFieldsOverride;
}

export interface ActressDatabaseOverride {
	enabled?: boolean;
	auto_add?: boolean;
	convert_alias?: boolean;
	collision_policy?: string;
}

export interface GenreReplacementOverride {
	enabled?: boolean;
	auto_add?: boolean;
}

export interface WordReplacementOverride {
	enabled?: boolean;
}

export interface TagDatabaseOverride {
	enabled?: boolean;
}

export type PriorityConfig = Record<string, string[]>;

export interface MetadataOverride {
	priority?: PriorityConfig;
	nfo?: NFOOverride;
	ignore_genres?: string[];
	required_fields?: string[];
	translation?: TranslationOverride;
	actress_database?: ActressDatabaseOverride;
	genre_replacement?: GenreReplacementOverride;
	word_replacement?: WordReplacementOverride;
	tag_database?: TagDatabaseOverride;
}

export interface MatchingOverride {
	extensions?: string[];
	min_size_mb?: number;
	exclude_patterns?: string[];
	regex_enabled?: boolean;
	regex_pattern?: string;
}

export interface OutputOverride {
	folder_format?: string;
	file_format?: string;
	subfolder_format?: string[];
	actress_delimiter?: string;
	actress_sort_order?: 'original' | 'alphabetical_asc' | 'alphabetical_desc';
	max_title_length?: number;
	max_path_length?: number;
	first_name_order?: boolean;
	actress_language_ja?: boolean;
	operation_mode?: OperationMode;
	rename_file?: boolean;
	allow_revert?: boolean;
	group_actress?: boolean;
	group_actress_min?: number;
	group_actress_name?: string;
	group_unknown_actress_name?: string;
	move_subtitles?: boolean;
	move_files?: boolean;
	subtitle_extensions?: string[];
	poster_fallback_mode?: string;
	poster_format?: string;
	max_poster_height?: number;
	fanart_format?: string;
	trailer_format?: string;
	screenshot_format?: string;
	screenshot_folder?: string;
	screenshot_padding?: number;
	actress_folder?: string;
	actress_format?: string;
	download_cover?: boolean;
	download_poster?: boolean;
	download_extrafanart?: boolean;
	download_trailer?: boolean;
	download_actress?: boolean;
	download_timeout?: number;
}

export type ProfileSectionName = 'file_matching' | 'metadata' | 'output' | 'scrapers';

export interface ProfileOverrides {
	scrapers?: ScrapersOverride;
	metadata?: MetadataOverride;
	file_matching?: MatchingOverride;
	output?: OutputOverride;
}

export interface ProfileResponse {
	id: string;
	slug: string;
	name: string;
	description: string;
	source_dir: string;
	destination_dir: string;
	default_apply_plan?: BatchApplyPlan | null;
	selected_scrapers: string[];
	overrides: ProfileOverrides;
	overridden_sections: ProfileSectionName[];
	version: number;
	created_at: string;
	updated_at: string;
	effective_config?: Config;
}

export interface ListProfilesResponse {
	profiles: ProfileResponse[];
	total: number;
}

export interface CreateProfileRequest {
	name?: string;
	slug?: string;
	description?: string;
	source_dir?: string;
	destination_dir?: string;
	default_apply_plan?: BatchApplyPlan | null;
	selected_scrapers?: string[];
	overrides?: ProfileOverrides;
	clone_from?: string;
}

export interface UpdateProfileRequest {
	name: string;
	slug: string;
	description: string;
	source_dir: string;
	destination_dir: string;
	default_apply_plan?: BatchApplyPlan | null;
	selected_scrapers: string[];
	overrides: ProfileOverrides;
}

export interface UpdateJobProfileResponse {
	job_id: string;
	profile_id: string;
	profile_name: string;
	destination_dir: string;
}
