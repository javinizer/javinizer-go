export interface BatchJobResponse {
	id: string;
	status: JobStatus;
	total_files: number;
	completed: number;
	failed: number;
	excluded: Record<string, boolean>;
	progress: number;
	destination: string;
	files?: string[];
	results: Record<string, FileResult>;
	started_at: string;
	completed_at?: string;
	update: boolean;
}

export type JobStatus =
	| 'pending'
	| 'running'
	| 'completed'
	| 'failed'
	| 'cancelled'
	| 'organized'
	| 'reverted';

export interface FileResult {
	result_id: string;
	file_path: string;
	movie_id: string;
	is_multi_part: boolean;
	part_number: number;
	part_suffix: string;
	status: string;
	error?: string;
	field_sources?: Record<string, string>;
	actress_sources?: Record<string, string>;
	movie?: MovieSummary;
	started_at: string;
	ended_at?: string;
}

export interface MovieSummary {
	id: string;
	title?: string;
	poster_url?: string;
	cover_url?: string;
}

export interface MovieDetail {
	id: string;
	code: string;
	title: string;
	display_title: string;
	maker?: string;
	label?: string;
	director?: string;
	poster_url: string;
	cover_url: string;
	actresses: Array<{ first_name: string; last_name: string }>;
	genres: Array<{ name: string }>;
}

export interface MoviesListResponse {
	movies: MovieDetail[];
	total: number;
}

export interface OrganizePreviewResponse {
	folder_name: string;
	file_name: string;
	subfolder_path?: string;
	full_path: string;
	video_files?: string[];
	nfo_path?: string;
	nfo_paths?: string[];
	poster_path: string;
	fanart_path: string;
	extrafanart_path: string;
	trailer_path: string;
	screenshots?: string[];
	source_path?: string;
	operation_mode?: string;
}

export interface AuthLoginResponse {
	initialized: boolean;
	authenticated: boolean;
	username?: string;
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
	job_status: JobStatus | string;
	operations: OperationItem[];
	total: number;
}

export interface SubmitScrapeOptions {
	files: string[];
	selectedScrapers?: string[];
	destination?: string;
	operationMode?: string;
	update?: boolean;
}

export interface WaitForJobOptions {
	timeoutMs?: number;
	expectStatus?: JobStatus;
}
