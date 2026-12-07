import { AuthClient, SystemClient, getAPIBaseURL, type RequestOptions } from './clients/common';
import type { DesktopUpgradeRequest } from './types';
import { JobClient, FileClient, ScraperClient } from './clients/jobs';
import { ActressClient } from './clients/actress';
import { ReplacementClient } from './clients/replacement';
import { HistoryClient, JobsClient, EventsClient } from './clients/history';
import { ConfigClient } from './clients/config';
import { R18DevClient } from './clients/r18dev';
import { ActressNameSyncClient } from './clients/actress-name-sync';
import { ProfileClient } from './clients/profiles';
import { TokenClient } from './clients/tokens';

/**
 * APIClient composes domain-scoped sub-clients for all API endpoints.
 *
 * The sub-clients are:
 * - auth: Authentication (login, setup, logout)
 * - system: Health, version, CWD, preview images
 * - jobs: Batch job lifecycle (scrape, organize, update, rescrape, exclude)
 * - files: Filesystem scanning, browsing, path autocomplete
 * - scrapers: Standalone scrape, scraper metadata, movie queries
 * - actresses: Actress CRUD, merge, search, import/export
 * - replacements: Genre/word replacement CRUD, import/export
 * - history: History record queries, stats, deletion
 * - organizedJobs: Organized-jobs listing and revert
 * - events: Event log queries, stats, deletion
 * - config: Configuration, proxy testing, translation models
 *
 * All methods on APIClient delegate to the corresponding sub-client,
 * preserving backward compatibility for existing consumers.
 */
class APIClient {
	// Domain sub-clients
	readonly auth: AuthClient;
	readonly system: SystemClient;
	readonly jobs: JobClient;
	readonly files: FileClient;
	readonly scrapers: ScraperClient;
	readonly actresses: ActressClient;
	readonly replacements: ReplacementClient;
	readonly history: HistoryClient;
	readonly organizedJobs: JobsClient;
	readonly events: EventsClient;
	readonly config: ConfigClient;
	readonly r18dev: R18DevClient;
	readonly actressNameSync: ActressNameSyncClient;
	readonly profiles: ProfileClient;
	readonly tokens: TokenClient;

	constructor(baseURL?: string) {
		const url = baseURL ?? getAPIBaseURL();

		// Initialize domain sub-clients
		this.auth = new AuthClient(url);
		this.system = new SystemClient(url);
		this.jobs = new JobClient(url);
		this.files = new FileClient(url);
		this.scrapers = new ScraperClient(url);
		this.actresses = new ActressClient(url);
		this.replacements = new ReplacementClient(url);
		this.history = new HistoryClient(url);
		this.organizedJobs = new JobsClient(url);
		this.events = new EventsClient(url);
		this.config = new ConfigClient(url);
		this.r18dev = new R18DevClient(url);
		this.actressNameSync = new ActressNameSyncClient(url);
		this.profiles = new ProfileClient(url);
		this.tokens = new TokenClient(url);
	}

	// Shared request method — delegates to SystemClient (which extends BaseClient)
	public async request<T>(endpoint: string, options?: RequestInit): Promise<T> {
		return this.system.request<T>(endpoint, options);
	}

	// --- Backward-compatible facade methods ---
	// These delegate to the domain sub-clients so existing consumers
	// (routes, stores, components) don't need to change.

	// Health & auth
	async health() {
		return this.system.health();
	}
	async getAuthStatus() {
		return this.auth.getAuthStatus();
	}
	async setupAuth(credentials: Parameters<AuthClient['setupAuth']>[0]) {
		return this.auth.setupAuth(credentials);
	}
	async loginAuth(credentials: Parameters<AuthClient['loginAuth']>[0]) {
		return this.auth.loginAuth(credentials);
	}
	async logoutAuth() {
		return this.auth.logoutAuth();
	}

	// System
	getPreviewImageURL(imageURL: string) {
		return this.system.getPreviewImageURL(imageURL);
	}
	withSessionParam(url: string) {
		return this.system.withSessionParam(url);
	}
	async getCurrentWorkingDirectory() {
		return this.system.getCurrentWorkingDirectory();
	}
	async getVersionStatus() {
		return this.system.getVersionStatus();
	}
	async checkVersion() {
		return this.system.checkVersion();
	}

	async upgradeDesktop(request: DesktopUpgradeRequest) {
		return this.system.upgradeDesktop(request);
	}

	// File operations
	async scan(request: Parameters<FileClient['scan']>[0]) {
		return this.files.scan(request);
	}
	async browse(request: Parameters<FileClient['browse']>[0], options?: RequestOptions) {
		return this.files.browse(request, options);
	}

	getThumbnailURL(path: string, size: number, modTime?: string) {
		return this.files.getThumbnailURL(path, size, modTime);
	}

	async autocompletePath(request: Parameters<FileClient['autocompletePath']>[0]) {
		return this.files.autocompletePath(request);
	}

	// Batch jobs
	async batchScrape(request: Parameters<JobClient['batchScrape']>[0]) {
		return this.jobs.batchScrape(request);
	}
	async getBatchJob(jobId: string, includeData?: boolean, options?: RequestOptions) {
		return this.jobs.getBatchJob(jobId, includeData, options);
	}
	async cancelBatchJob(jobId: string) {
		return this.jobs.cancelBatchJob(jobId);
	}
	async deleteBatchJob(jobId: string) {
		return this.jobs.deleteBatchJob(jobId);
	}
	async listBatchJobs() {
		return this.jobs.listBatchJobs();
	}
	async updateBatchJobProfile(jobId: string, profileId: string | null) {
		return this.jobs.updateBatchJobProfile(jobId, profileId);
	}
	async updateBatchMovie(
		jobId: string,
		resultId: string,
		movie: Parameters<JobClient['updateBatchMovie']>[2],
		expectedResultRevision?: number | Record<string, number>,
	) {
		return this.jobs.updateBatchMovie(jobId, resultId, movie, expectedResultRevision);
	}
	async updateBatchMoviePosterCrop(
		jobId: string,
		resultId: string,
		crop: Parameters<JobClient['updateBatchMoviePosterCrop']>[2],
	) {
		return this.jobs.updateBatchMoviePosterCrop(jobId, resultId, crop);
	}
	async updateBatchMoviePosterFromURL(
		jobId: string,
		resultId: string,
		request: Parameters<JobClient['updateBatchMoviePosterFromURL']>[2],
	) {
		return this.jobs.updateBatchMoviePosterFromURL(jobId, resultId, request);
	}
	async getBatchMovieSources(jobId: string, resultId: string) {
		return this.jobs.getBatchMovieSources(jobId, resultId);
	}
	async getExistingNFO(jobId: string, resultId: string) {
		return this.jobs.getExistingNFO(jobId, resultId);
	}
	async overrideBatchMovieField(
		jobId: string,
		resultId: string,
		request: Parameters<JobClient['overrideBatchMovieField']>[2],
	) {
		return this.jobs.overrideBatchMovieField(jobId, resultId, request);
	}
	async excludeBatchMovie(jobId: string, resultId: string) {
		return this.jobs.excludeBatchMovie(jobId, resultId);
	}
	async batchExcludeMovies(jobId: string, request: Parameters<JobClient['batchExcludeMovies']>[1]) {
		return this.jobs.batchExcludeMovies(jobId, request);
	}
	async bulkRescrapeMovies(jobId: string, request: Parameters<JobClient['bulkRescrapeMovies']>[1]) {
		return this.jobs.bulkRescrapeMovies(jobId, request);
	}
	async reviewVideoCollisions(
		jobId: string,
		request: Parameters<JobClient['reviewVideoCollisions']>[1],
	) {
		return this.jobs.reviewVideoCollisions(jobId, request);
	}
	async organizeBatchJob(jobId: string, request: Parameters<JobClient['organizeBatchJob']>[1]) {
		return this.jobs.organizeBatchJob(jobId, request);
	}
	async updateBatchJob(jobId: string, request?: Parameters<JobClient['updateBatchJob']>[1]) {
		return this.jobs.updateBatchJob(jobId, request);
	}
	async previewOrganize(
		jobId: string,
		resultId: string,
		request: Parameters<JobClient['previewOrganize']>[2],
	) {
		return this.jobs.previewOrganize(jobId, resultId, request);
	}
	async previewDisplayTitle(
		jobId: string,
		resultId: string,
		request: Parameters<JobClient['previewDisplayTitle']>[2],
	) {
		return this.jobs.previewDisplayTitle(jobId, resultId, request);
	}
	async rescrapeBatchMovie(
		jobId: string,
		resultId: string,
		req: Parameters<JobClient['rescrapeBatchMovie']>[2],
	) {
		return this.jobs.rescrapeBatchMovie(jobId, resultId, req);
	}

	// Scrapers & movies
	async getAvailableScrapers(profileId?: string | null) {
		return this.scrapers.getAvailableScrapers(profileId);
	}
	async getScrapers(profileId?: string | null) {
		return this.scrapers.getScrapers(profileId);
	}
	async rescrapeMovie(id: string, req: Parameters<ScraperClient['rescrapeMovie']>[1]) {
		return this.scrapers.rescrapeMovie(id, req);
	}
	async scrapeMovie(input: string, options?: Parameters<ScraperClient['scrapeMovie']>[1]) {
		return this.scrapers.scrapeMovie(input, options);
	}
	async getMovie(id: string) {
		return this.scrapers.getMovie(id);
	}
	async listMovies(limit?: number, offset?: number) {
		return this.scrapers.listMovies(limit, offset);
	}

	// Actresses
	async listActresses(params?: Parameters<ActressClient['listActresses']>[0]) {
		return this.actresses.listActresses(params);
	}
	async searchActresses(query: string) {
		return this.actresses.searchActresses(query);
	}
	async getActress(id: number) {
		return this.actresses.getActress(id);
	}
	async createActress(request: Parameters<ActressClient['createActress']>[0]) {
		return this.actresses.createActress(request);
	}
	async updateActress(id: number, request: Parameters<ActressClient['updateActress']>[1]) {
		return this.actresses.updateActress(id, request);
	}
	async deleteActress(id: number) {
		return this.actresses.deleteActress(id);
	}
	async previewActressMerge(request: Parameters<ActressClient['previewActressMerge']>[0]) {
		return this.actresses.previewActressMerge(request);
	}
	async mergeActresses(request: Parameters<ActressClient['mergeActresses']>[0]) {
		return this.actresses.mergeActresses(request);
	}
	async exportActresses() {
		return this.actresses.exportActresses();
	}
	async importActresses(request: Parameters<ActressClient['importActresses']>[0]) {
		return this.actresses.importActresses(request);
	}

	// Actress identity / credit operations
	async listCandidates(limit = 50, offset = 0, dismissed = false) {
		return this.actresses.listCandidates(limit, offset, dismissed);
	}
	async promoteCandidate(id: number, request?: Parameters<ActressClient['promoteCandidate']>[1]) {
		return this.actresses.promoteCandidate(id, request);
	}
	async dismissCandidate(id: number) {
		return this.actresses.dismissCandidate(id);
	}
	async restoreCandidate(id: number) {
		return this.actresses.restoreCandidate(id);
	}

	async listCollisions(movieId: string) {
		return this.actresses.listCollisions(movieId);
	}
	async resolveCollision(id: number, request: Parameters<ActressClient['resolveCollision']>[1]) {
		return this.actresses.resolveCollision(id, request);
	}
	async updateCreditOverride(creditId: number, overrideName: string, userOverride: boolean) {
		return this.actresses.updateCreditOverride(creditId, overrideName, userOverride);
	}
	async suppressCredit(creditId: number, suppressed: boolean) {
		return this.actresses.suppressCredit(creditId, suppressed);
	}

	// Replacements
	async listGenreReplacements(params?: Parameters<ReplacementClient['listGenreReplacements']>[0]) {
		return this.replacements.listGenreReplacements(params);
	}
	async createGenreReplacement(
		request: Parameters<ReplacementClient['createGenreReplacement']>[0],
	) {
		return this.replacements.createGenreReplacement(request);
	}
	async deleteGenreReplacement(id: number) {
		return this.replacements.deleteGenreReplacement(id);
	}
	async updateGenreReplacement(
		request: Parameters<ReplacementClient['updateGenreReplacement']>[0],
	) {
		return this.replacements.updateGenreReplacement(request);
	}
	async exportGenreReplacements() {
		return this.replacements.exportGenreReplacements();
	}
	async importGenreReplacements(
		request: Parameters<ReplacementClient['importGenreReplacements']>[0],
	) {
		return this.replacements.importGenreReplacements(request);
	}
	async listIgnoredGenres() {
		return this.replacements.listIgnoredGenres();
	}
	async addIgnoredGenre(request: Parameters<ReplacementClient['addIgnoredGenre']>[0]) {
		return this.replacements.addIgnoredGenre(request);
	}
	async replaceIgnoredGenres(request: Parameters<ReplacementClient['replaceIgnoredGenres']>[0]) {
		return this.replacements.replaceIgnoredGenres(request);
	}
	async deleteIgnoredGenre(genre: string) {
		return this.replacements.deleteIgnoredGenre(genre);
	}
	async listFavoriteGenres() {
		return this.replacements.listFavoriteGenres();
	}
	async addFavoriteGenre(request: Parameters<ReplacementClient['addFavoriteGenre']>[0]) {
		return this.replacements.addFavoriteGenre(request);
	}
	async replaceFavoriteGenres(request: Parameters<ReplacementClient['replaceFavoriteGenres']>[0]) {
		return this.replacements.replaceFavoriteGenres(request);
	}
	async deleteFavoriteGenre(genre: string) {
		return this.replacements.deleteFavoriteGenre(genre);
	}
	async listWordReplacements(params?: Parameters<ReplacementClient['listWordReplacements']>[0]) {
		return this.replacements.listWordReplacements(params);
	}
	async createWordReplacement(request: Parameters<ReplacementClient['createWordReplacement']>[0]) {
		return this.replacements.createWordReplacement(request);
	}
	async updateWordReplacement(request: Parameters<ReplacementClient['updateWordReplacement']>[0]) {
		return this.replacements.updateWordReplacement(request);
	}
	async deleteWordReplacement(id: number) {
		return this.replacements.deleteWordReplacement(id);
	}
	async exportWordReplacements() {
		return this.replacements.exportWordReplacements();
	}
	async importWordReplacements(
		request: Parameters<ReplacementClient['importWordReplacements']>[0],
	) {
		return this.replacements.importWordReplacements(request);
	}

	// History
	async getHistory(params?: Parameters<HistoryClient['getHistory']>[0]) {
		return this.history.getHistory(params);
	}
	async getHistoryStats() {
		return this.history.getHistoryStats();
	}
	async deleteHistory(id: number) {
		return this.history.deleteHistory(id);
	}
	async deleteHistoryBulk(params: Parameters<HistoryClient['deleteHistoryBulk']>[0]) {
		return this.history.deleteHistoryBulk(params);
	}

	// Organized jobs
	async listOrganizedJobs(params?: Parameters<JobsClient['listOrganizedJobs']>[0]) {
		return this.organizedJobs.listOrganizedJobs(params);
	}
	async getJob(jobId: string) {
		return this.organizedJobs.getJob(jobId);
	}
	async getJobOperations(jobId: string) {
		return this.organizedJobs.getJobOperations(jobId);
	}
	async revertBatchJob(jobId: string) {
		return this.organizedJobs.revertBatchJob(jobId);
	}
	async revertJobOperation(jobId: string, movieId: string) {
		return this.organizedJobs.revertJobOperation(jobId, movieId);
	}

	// Events
	async listEvents(params?: Parameters<EventsClient['listEvents']>[0]) {
		return this.events.listEvents(params);
	}
	async getEventStats() {
		return this.events.getEventStats();
	}
	async deleteEvents(params: Parameters<EventsClient['deleteEvents']>[0]) {
		return this.events.deleteEvents(params);
	}

	// Config
	async getConfig() {
		return this.config.getConfig();
	}
	async updateConfig(payload: Parameters<ConfigClient['updateConfig']>[0]) {
		return this.config.updateConfig(payload);
	}
	async testProxy(request: Parameters<ConfigClient['testProxy']>[0]) {
		return this.config.testProxy(request);
	}
	async getTranslationModels(request: Parameters<ConfigClient['getTranslationModels']>[0]) {
		return this.config.getTranslationModels(request);
	}
	async getDeepLUsage(request: Parameters<ConfigClient['getDeepLUsage']>[0]) {
		return this.config.getDeepLUsage(request);
	}
	async updateSecurityConfig(request: Parameters<ConfigClient['updateSecurityConfig']>[0]) {
		return this.config.updateSecurityConfig(request);
	}

	async listTokens() {
		return this.tokens.listTokens();
	}
	async createToken(name?: string) {
		return this.tokens.createToken(name);
	}
	async revokeToken(id: string) {
		return this.tokens.revokeToken(id);
	}
	async regenerateToken(id: string) {
		return this.tokens.regenerateToken(id);
	}

	async listProfiles(options?: RequestOptions) {
		return this.profiles.listProfiles(options);
	}
	async getProfile(id: string, effective?: boolean, options?: RequestOptions) {
		return this.profiles.getProfile(id, effective, options);
	}
	async createProfile(request: Parameters<ProfileClient['createProfile']>[0]) {
		return this.profiles.createProfile(request);
	}
	async updateProfile(id: string, request: Parameters<ProfileClient['updateProfile']>[1]) {
		return this.profiles.updateProfile(id, request);
	}
	async deleteProfile(id: string) {
		return this.profiles.deleteProfile(id);
	}
	async exportProfile(id: string) {
		return this.profiles.exportProfile(id);
	}
	async importProfile(input: Parameters<ProfileClient['importProfile']>[0]) {
		return this.profiles.importProfile(input);
	}
}

export const apiClient = new APIClient();
export default apiClient;
