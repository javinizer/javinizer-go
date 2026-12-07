import type {
	ScanRequest,
	ScanResponse,
	BrowseRequest,
	BrowseResponse,
	PathAutocompleteRequest,
	PathAutocompleteResponse,
	BatchScrapeRequest,
	BatchScrapeResponse,
	BatchJobResponse,
	Movie,
	OrganizeRequest,
	OrganizeResponse,
	OrganizePreviewRequest,
	OrganizePreviewResponse,
	DisplayTitlePreviewRequest,
	DisplayTitlePreviewResponse,
	AvailableScrapersResponse,
	Scraper,
	RescrapeRequest,
	ScrapeRequest,
	ScrapeResponse,
	ScrapeMovieResult,
	BatchRescrapeRequest,
	BatchRescrapeResponse,
	PosterCropRequest,
	PosterCropResponse,
	PosterFromURLRequest,
	PosterFromURLResponse,
	UpdateRequest,
	BatchExcludeRequest,
	BatchExcludeResponse,
	BulkRescrapeRequest,
	BulkRescrapeResponse,
	SourceResultsResponse,
	FieldOverrideRequest,
	FieldOverrideResponse,
	ExistingNFOResponse,
	ActressNameOverrideResponse,
	SaveActressNameOverrideRequest,
	UpdateJobProfileResponse,
} from '../types';
import { BaseClient, type RequestOptions } from './common';
import { isDesktopApp } from '$lib/utils/desktop';

// JobClient handles batch job lifecycle: scrape, organize, update, rescrape, revert.
export class JobClient extends BaseClient {
	async batchScrape(request: BatchScrapeRequest): Promise<BatchScrapeResponse> {
		return this.request<BatchScrapeResponse>('/api/v1/batch/scrape', {
			method: 'POST',
			body: JSON.stringify(request),
		});
	}

	async getBatchJob(
		jobId: string,
		includeData = false,
		options?: RequestOptions,
	): Promise<BatchJobResponse> {
		const params = includeData ? '?include_data=true' : '';
		return this.request<BatchJobResponse>(`/api/v1/batch/${jobId}${params}`, options);
	}

	async cancelBatchJob(jobId: string): Promise<void> {
		await this.request(`/api/v1/batch/${jobId}/cancel`, { method: 'POST' });
	}

	async deleteBatchJob(jobId: string): Promise<void> {
		await this.request(`/api/v1/batch/${jobId}`, { method: 'DELETE' });
	}

	async listBatchJobs(): Promise<{ jobs: BatchJobResponse[] }> {
		return this.request<{ jobs: BatchJobResponse[] }>('/api/v1/batch');
	}

	async updateBatchJobProfile(
		jobId: string,
		profileId: string | null,
	): Promise<UpdateJobProfileResponse> {
		return this.request<UpdateJobProfileResponse>(
			`/api/v1/batch/${encodeURIComponent(jobId)}/profile`,
			{
				method: 'PATCH',
				body: JSON.stringify({ profile_id: profileId ?? '' }),
			},
		);
	}

	async updateBatchMovie(
		jobId: string,
		resultId: string,
		movie: Movie,
		expectedResultRevision?: number | Record<string, number>,
	): Promise<{ movie: Movie }> {
		const body: Record<string, unknown> = { movie };
		if (typeof expectedResultRevision === 'number') {
			body.expected_result_revision = expectedResultRevision;
		} else if (expectedResultRevision && typeof expectedResultRevision === 'object') {
			body.expected_result_revisions = expectedResultRevision;
		}
		return this.request<{ movie: Movie }>(`/api/v1/batch/${jobId}/results/${resultId}`, {
			method: 'PATCH',
			body: JSON.stringify(body),
		});
	}

	async updateBatchMoviePosterCrop(
		jobId: string,
		resultId: string,
		crop: PosterCropRequest,
	): Promise<PosterCropResponse> {
		return this.request<PosterCropResponse>(
			`/api/v1/batch/${jobId}/results/${resultId}/poster-crop`,
			{
				method: 'POST',
				body: JSON.stringify(crop),
			},
		);
	}

	async updateBatchMoviePosterFromURL(
		jobId: string,
		resultId: string,
		request: PosterFromURLRequest,
	): Promise<PosterFromURLResponse> {
		return this.request<PosterFromURLResponse>(
			`/api/v1/batch/${jobId}/results/${resultId}/poster-from-url`,
			{
				method: 'POST',
				body: JSON.stringify(request),
			},
		);
	}

	async getBatchMovieSources(jobId: string, resultId: string): Promise<SourceResultsResponse> {
		return this.request<SourceResultsResponse>(
			`/api/v1/batch/${jobId}/results/${resultId}/sources`,
		);
	}

	async getExistingNFO(jobId: string, resultId: string): Promise<ExistingNFOResponse> {
		return this.request<ExistingNFOResponse>(
			`/api/v1/batch/${jobId}/results/${resultId}/existing-nfo`,
		);
	}

	async overrideBatchMovieField(
		jobId: string,
		resultId: string,
		request: FieldOverrideRequest,
	): Promise<FieldOverrideResponse> {
		return this.request<FieldOverrideResponse>(
			`/api/v1/batch/${jobId}/results/${resultId}/field-override`,
			{
				method: 'POST',
				body: JSON.stringify(request),
			},
		);
	}

	async excludeBatchMovie(jobId: string, resultId: string): Promise<{ message: string }> {
		return this.request<{ message: string }>(`/api/v1/batch/${jobId}/results/${resultId}/exclude`, {
			method: 'POST',
		});
	}

	async batchExcludeMovies(
		jobId: string,
		request: BatchExcludeRequest,
	): Promise<BatchExcludeResponse> {
		return this.request<BatchExcludeResponse>(`/api/v1/batch/${jobId}/movies/batch-exclude`, {
			method: 'POST',
			body: JSON.stringify(request),
		});
	}

	async bulkRescrapeMovies(
		jobId: string,
		request: BulkRescrapeRequest,
	): Promise<BulkRescrapeResponse> {
		return this.request<BulkRescrapeResponse>(`/api/v1/batch/${jobId}/movies/batch-rescrape`, {
			method: 'POST',
			body: JSON.stringify(request),
		});
	}

	async reviewVideoCollisions(jobId: string, request: OrganizeRequest) {
		return this.request<import('../types').VideoCollisionReport>(
			`/api/v1/batch/${jobId}/video-collisions`,
			{ method: 'POST', body: JSON.stringify(request) },
		);
	}

	async organizeBatchJob(jobId: string, request: OrganizeRequest): Promise<OrganizeResponse> {
		return this.request<OrganizeResponse>(`/api/v1/batch/${jobId}/organize`, {
			method: 'POST',
			body: JSON.stringify(request),
		});
	}

	async updateBatchJob(jobId: string, request?: UpdateRequest): Promise<OrganizeResponse> {
		const options: RequestInit = { method: 'POST' };
		if (request) {
			options.body = JSON.stringify(request);
		}
		return this.request<OrganizeResponse>(`/api/v1/batch/${jobId}/update`, options);
	}

	async previewOrganize(
		jobId: string,
		resultId: string,
		request: OrganizePreviewRequest,
	): Promise<OrganizePreviewResponse> {
		return this.request<OrganizePreviewResponse>(
			`/api/v1/batch/${jobId}/results/${resultId}/preview`,
			{
				method: 'POST',
				body: JSON.stringify(request),
			},
		);
	}

	async previewDisplayTitle(
		jobId: string,
		resultId: string,
		request: DisplayTitlePreviewRequest,
	): Promise<DisplayTitlePreviewResponse> {
		return this.request<DisplayTitlePreviewResponse>(
			`/api/v1/batch/${jobId}/results/${resultId}/display-title-preview`,
			{
				method: 'POST',
				body: JSON.stringify(request),
			},
		);
	}

	async rescrapeBatchMovie(
		jobId: string,
		resultId: string,
		req: BatchRescrapeRequest,
	): Promise<BatchRescrapeResponse> {
		return this.request<BatchRescrapeResponse>(
			`/api/v1/batch/${jobId}/results/${resultId}/rescrape`,
			{
				method: 'POST',
				body: JSON.stringify(req),
			},
		);
	}
}

// FileClient handles filesystem scanning, browsing, and path autocompletion.
export class FileClient extends BaseClient {
	async scan(request: ScanRequest): Promise<ScanResponse> {
		return this.request<ScanResponse>('/api/v1/scan', {
			method: 'POST',
			body: JSON.stringify(request),
		});
	}

	async browse(request: BrowseRequest, options?: RequestOptions): Promise<BrowseResponse> {
		return this.request<BrowseResponse>('/api/v1/browse', {
			...options,
			method: 'POST',
			body: JSON.stringify(request),
		});
	}

	getThumbnailURL(path: string, size: number, modTime?: string): string {
		let url = `${this.baseURL}/api/v1/browse/thumbnail?path=${encodeURIComponent(path)}&size=${size}`;
		if (modTime) url += `&v=${encodeURIComponent(modTime)}`;
		return isDesktopApp() ? BaseClient.appendSessionParam(url) : url;
	}

	async autocompletePath(request: PathAutocompleteRequest): Promise<PathAutocompleteResponse> {
		return this.request<PathAutocompleteResponse>('/api/v1/browse/autocomplete', {
			method: 'POST',
			body: JSON.stringify(request),
		});
	}
}

// ScraperClient handles standalone scrape and scraper metadata endpoints.
export class ScraperClient extends BaseClient {
	private nameOverridePath(sourceID: string): string {
		if (!/^[A-Za-z0-9]{1,64}$/.test(sourceID)) {
			throw new Error('Invalid JAVLibrary source ID');
		}
		return `/api/v1/scrapers/javlibrary/name-overrides/${encodeURIComponent(sourceID)}`;
	}

	async getNameOverride(
		sourceID: string,
		options?: RequestOptions,
	): Promise<ActressNameOverrideResponse> {
		return this.request<ActressNameOverrideResponse>(this.nameOverridePath(sourceID), options);
	}

	async saveNameOverride(
		sourceID: string,
		rule: SaveActressNameOverrideRequest,
	): Promise<ActressNameOverrideResponse> {
		return this.request<ActressNameOverrideResponse>(this.nameOverridePath(sourceID), {
			method: 'PUT',
			body: JSON.stringify(rule),
			timeoutMs: 15000,
		});
	}

	async getAvailableScrapers(profileId?: string | null): Promise<AvailableScrapersResponse> {
		const trimmed = profileId?.trim();
		const query = trimmed ? `?${new URLSearchParams({ profile_id: trimmed })}` : '';
		return this.request<AvailableScrapersResponse>(`/api/v1/scrapers${query}`);
	}

	async getScrapers(profileId?: string | null): Promise<Scraper[]> {
		const response = await this.getAvailableScrapers(profileId);
		return response.scrapers.map((s) => ({
			name: s.name,
			display_title: s.display_title,
			enabled: s.enabled,
			options: s.options || {},
		}));
	}

	async rescrapeMovie(id: string, req: RescrapeRequest): Promise<ScrapeMovieResult> {
		const response = await this.request<ScrapeMovieResult>(`/api/v1/movies/${id}/rescrape`, {
			method: 'POST',
			body: JSON.stringify(req),
		});
		return {
			movie: response.movie,
			...(response.offline_evidence ? { offline_evidence: response.offline_evidence } : {}),
			translation_warning: response.translation_warning,
			translation_warning_code: response.translation_warning_code,
		};
	}

	async scrapeMovie(
		input: string,
		options?: { force?: boolean; selected_scrapers?: string[]; show_offline_evidence?: boolean },
	): Promise<ScrapeMovieResult> {
		const request: ScrapeRequest = {
			id: input,
			force: options?.force,
			selected_scrapers: options?.selected_scrapers,
			...(options?.show_offline_evidence ? { show_offline_evidence: true } : {}),
		};
		const response = await this.request<ScrapeResponse>('/api/v1/scrape', {
			method: 'POST',
			body: JSON.stringify(request),
		});
		return {
			movie: response.movie,
			...(response.offline_evidence ? { offline_evidence: response.offline_evidence } : {}),
			translation_warning: response.translation_warning,
			translation_warning_code: response.translation_warning_code,
		};
	}

	async getMovie(id: string): Promise<Movie> {
		const response = await this.request<{ movie: Movie }>(`/api/v1/movies/${id}`);
		return response.movie;
	}

	async listMovies(limit?: number, offset?: number): Promise<{ movies: Movie[]; count: number }> {
		const params = new URLSearchParams();
		if (limit) params.set('limit', limit.toString());
		if (offset) params.set('offset', offset.toString());
		const query = params.toString() ? `?${params}` : '';
		return this.request(`/api/v1/movies${query}`);
	}
}
