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
	VideoCollisionReport,
} from '../types';
import { BaseClient, type RequestOptions } from './common';
import { isDesktopApp } from '$lib/utils/desktop';

export class JobClient extends BaseClient {
	batchScrape(request: BatchScrapeRequest): Promise<BatchScrapeResponse> {
		return this.post('/api/v1/batch/scrape', request);
	}
	getBatchJob(
		jobId: string,
		includeData = false,
		options?: RequestOptions,
	): Promise<BatchJobResponse> {
		return this.request(
			`/api/v1/batch/${jobId}${includeData ? '?include_data=true' : ''}`,
			options,
		);
	}
	async cancelBatchJob(jobId: string): Promise<void> {
		await this.post(`/api/v1/batch/${jobId}/cancel`);
	}
	async deleteBatchJob(jobId: string): Promise<void> {
		await this.del(`/api/v1/batch/${jobId}`);
	}
	listBatchJobs(): Promise<{ jobs: BatchJobResponse[] }> {
		return this.request('/api/v1/batch');
	}
	updateBatchJobProfile(
		jobId: string,
		profileId: string | null,
	): Promise<UpdateJobProfileResponse> {
		return this.patch(`/api/v1/batch/${encodeURIComponent(jobId)}/profile`, {
			profile_id: profileId ?? '',
		});
	}
	updateBatchMovie(
		jobId: string,
		resultId: string,
		movie: Movie,
		expectedResultRevision?: number | Record<string, number>,
	): Promise<{ movie: Movie }> {
		const body: Record<string, unknown> = { movie };
		if (typeof expectedResultRevision === 'number')
			body.expected_result_revision = expectedResultRevision;
		else if (expectedResultRevision && typeof expectedResultRevision === 'object') {
			body.expected_result_revisions = expectedResultRevision;
		}
		return this.patch(`/api/v1/batch/${jobId}/results/${resultId}`, body);
	}
	updateBatchMoviePosterCrop(
		jobId: string,
		resultId: string,
		crop: PosterCropRequest,
	): Promise<PosterCropResponse> {
		return this.post(`/api/v1/batch/${jobId}/results/${resultId}/poster-crop`, crop);
	}
	updateBatchMoviePosterFromURL(
		jobId: string,
		resultId: string,
		request: PosterFromURLRequest,
	): Promise<PosterFromURLResponse> {
		return this.post(`/api/v1/batch/${jobId}/results/${resultId}/poster-from-url`, request);
	}
	getBatchMovieSources(jobId: string, resultId: string): Promise<SourceResultsResponse> {
		return this.request(`/api/v1/batch/${jobId}/results/${resultId}/sources`);
	}
	getExistingNFO(jobId: string, resultId: string): Promise<ExistingNFOResponse> {
		return this.request(`/api/v1/batch/${jobId}/results/${resultId}/existing-nfo`);
	}
	overrideBatchMovieField(
		jobId: string,
		resultId: string,
		request: FieldOverrideRequest,
	): Promise<FieldOverrideResponse> {
		return this.post(`/api/v1/batch/${jobId}/results/${resultId}/field-override`, request);
	}
	excludeBatchMovie(jobId: string, resultId: string): Promise<{ message: string }> {
		return this.post(`/api/v1/batch/${jobId}/results/${resultId}/exclude`);
	}
	batchExcludeMovies(jobId: string, request: BatchExcludeRequest): Promise<BatchExcludeResponse> {
		return this.post(`/api/v1/batch/${jobId}/movies/batch-exclude`, request);
	}
	bulkRescrapeMovies(jobId: string, request: BulkRescrapeRequest): Promise<BulkRescrapeResponse> {
		return this.post(`/api/v1/batch/${jobId}/movies/batch-rescrape`, request);
	}
	reviewVideoCollisions(jobId: string, request: OrganizeRequest): Promise<VideoCollisionReport> {
		return this.post(`/api/v1/batch/${jobId}/video-collisions`, request);
	}
	organizeBatchJob(jobId: string, request: OrganizeRequest): Promise<OrganizeResponse> {
		return this.post(`/api/v1/batch/${jobId}/organize`, request);
	}
	updateBatchJob(jobId: string, request?: UpdateRequest): Promise<OrganizeResponse> {
		return this.post(`/api/v1/batch/${jobId}/update`, request);
	}
	previewOrganize(
		jobId: string,
		resultId: string,
		request: OrganizePreviewRequest,
	): Promise<OrganizePreviewResponse> {
		return this.post(`/api/v1/batch/${jobId}/results/${resultId}/preview`, request);
	}
	previewDisplayTitle(
		jobId: string,
		resultId: string,
		request: DisplayTitlePreviewRequest,
	): Promise<DisplayTitlePreviewResponse> {
		return this.post(`/api/v1/batch/${jobId}/results/${resultId}/display-title-preview`, request);
	}
	rescrapeBatchMovie(
		jobId: string,
		resultId: string,
		req: BatchRescrapeRequest,
	): Promise<BatchRescrapeResponse> {
		return this.post(`/api/v1/batch/${jobId}/results/${resultId}/rescrape`, req);
	}
}

export class FileClient extends BaseClient {
	scan(request: ScanRequest): Promise<ScanResponse> {
		return this.post('/api/v1/scan', request);
	}
	browse(request: BrowseRequest, options?: RequestOptions): Promise<BrowseResponse> {
		return this.post('/api/v1/browse', request, options);
	}
	getThumbnailURL(path: string, size: number, modTime?: string): string {
		let url = `${this.baseURL}/api/v1/browse/thumbnail?path=${encodeURIComponent(path)}&size=${size}`;
		if (modTime) url += `&v=${encodeURIComponent(modTime)}`;
		return isDesktopApp() ? BaseClient.appendSessionParam(url) : url;
	}
	autocompletePath(request: PathAutocompleteRequest): Promise<PathAutocompleteResponse> {
		return this.post('/api/v1/browse/autocomplete', request);
	}
}

function nameOverridePath(sourceID: string): string {
	if (!/^[A-Za-z0-9]{1,64}$/.test(sourceID)) throw new Error('Invalid JAVLibrary source ID');
	return `/api/v1/scrapers/javlibrary/name-overrides/${encodeURIComponent(sourceID)}`;
}

function pickScrapeResult(response: ScrapeMovieResult | ScrapeResponse): ScrapeMovieResult {
	return {
		movie: response.movie,
		...(response.offline_evidence ? { offline_evidence: response.offline_evidence } : {}),
		translation_warning: response.translation_warning,
		translation_warning_code: response.translation_warning_code,
	};
}

export class ScraperClient extends BaseClient {
	async getNameOverride(
		sourceID: string,
		options?: RequestOptions,
	): Promise<ActressNameOverrideResponse> {
		return this.request(nameOverridePath(sourceID), options);
	}
	async saveNameOverride(
		sourceID: string,
		rule: SaveActressNameOverrideRequest,
	): Promise<ActressNameOverrideResponse> {
		return this.put(nameOverridePath(sourceID), rule, { timeoutMs: 15000 });
	}
	getAvailableScrapers(profileId?: string | null): Promise<AvailableScrapersResponse> {
		return this.request(this.withQuery('/api/v1/scrapers', { profile_id: profileId?.trim() }));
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
		return pickScrapeResult(
			await this.post<ScrapeMovieResult>(`/api/v1/movies/${id}/rescrape`, req),
		);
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
		return pickScrapeResult(await this.post<ScrapeResponse>('/api/v1/scrape', request));
	}
	async getMovie(id: string): Promise<Movie> {
		return (await this.request<{ movie: Movie }>(`/api/v1/movies/${id}`)).movie;
	}
	listMovies(limit?: number, offset?: number): Promise<{ movies: Movie[]; count: number }> {
		return this.request(this.withQuery('/api/v1/movies', { limit, offset }));
	}
}
