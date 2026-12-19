<script lang="ts">
	import { tick } from 'svelte';
	import { focusCreditGuidance } from './logic/credit-guidance';
	import { fade } from 'svelte/transition';
	import { page } from '$app/stores';
	import { goto } from '$app/navigation';
	import Button from '$lib/components/ui/Button.svelte';
	import Card from '$lib/components/ui/Card.svelte';
	import ActressEditor from '$lib/components/ActressEditor.svelte';
	
	import DestinationBrowserModal from './components/DestinationBrowserModal.svelte';
	import DestinationSettingsCard from './components/DestinationSettingsCard.svelte';
	
	import MovieNavigationCard from './components/MovieNavigationCard.svelte';
	import MovieMetadataCard from './components/MovieMetadataCard.svelte';
	import CollisionPanel from './components/CollisionPanel.svelte';
	import OrganizeStatusCard from './components/OrganizeStatusCard.svelte';
	import OutputPreviewModal from './components/OutputPreviewModal.svelte';
	import VideoModal from '$lib/components/VideoModal.svelte';
	import ImageViewer from '$lib/components/ImageViewer.svelte';
	import ImageManagerModal from './components/ImageManagerModal.svelte';
	import PosterCropModal from './components/PosterCropModal.svelte';
	import ReviewActionBar from './components/ReviewActionBar.svelte';
	import ReviewGridCard from './components/ReviewGridCard.svelte';
	import ReviewHeader from './components/ReviewHeader.svelte';
	import VideoCollisionPanel from './components/VideoCollisionPanel.svelte';
	import ReviewMediaSidebar from './components/ReviewMediaSidebar.svelte';
	import RescrapeModal from './components/RescrapeModal.svelte';
	import OfflineEvidenceCard from './components/OfflineEvidenceCard.svelte';
	import BulkRescrapeProgress from './components/BulkRescrapeProgress.svelte';
	import SourceViewerModal from './components/SourceViewerModal.svelte';
	import type { ScraperResult } from '$lib/api/types';
	import UnidentifiedFilesCard from './components/UnidentifiedFilesCard.svelte';
	import { createReviewState } from './stores/review-state.svelte';
	import { resolveDetailArrowNavDelta } from './review-utils';
	import { shouldSyncTab, buildReviewUrl, viewModeToUrlParam, type ReviewTabId } from '$lib/utils/review-tab-sync';
	import * as m from '$lib/paraglide/messages';
	import {
		AlertTriangle,
		ChevronLeft,
		CircleAlert,
		Film
	} from 'lucide-svelte';

	const s = createReviewState(
		() => $page.params.jobId as string,
		() => $page.url.searchParams.get('return') === 'source',
	);

	const tabFromUrl = (url: URL): ReviewTabId =>
		url.searchParams.get('tab') === 'failed' ? 'failed' : 'movies';
	let activeTab = $state<ReviewTabId>(tabFromUrl($page.url));

	const hasMovies = $derived(s.movieResults.length > 0);
	const hasFailed = $derived(s.failedResults.length > 0);

	$effect(() => {
		if (!hasMovies && hasFailed) {
			activeTab = 'failed';
		} else if (hasMovies && activeTab === 'failed' && !hasFailed) {
			activeTab = 'movies';
		}
	});

	$effect(() => {
		if (!s.viewModeInitialized) return;
		const currentTab = $page.url.searchParams.get('tab');
		const currentView = $page.url.searchParams.get('view');
		if (currentTab === (activeTab === 'movies' ? null : activeTab) && currentView === viewModeToUrlParam(s.viewMode)) return;
		void goto(buildReviewUrl($page.url, activeTab, s.viewMode), { replaceState: true, noScroll: true, keepFocus: true });
	});

	let sourceViewerLoading = $state(false);
	let sourceViewerResults: ScraperResult[] = $state([]);
	let sourceRequestGeneration = 0;
	let lastReviewJobId = '';
	let pendingOverrideField = $state<string | null>(null);

	$effect(() => {
		const routeJobId = $page.params.jobId as string;
		if (routeJobId === lastReviewJobId) return;
		lastReviewJobId = routeJobId;
		activeTab = tabFromUrl($page.url);
		sourceRequestGeneration += 1;
		sourceViewerLoading = false;
		sourceViewerResults = [];
		pendingOverrideField = null;
	});

	async function loadSourcesForCurrent() {
		const result = s.currentResult;
		if (!result) return;
		const targetJobId = $page.params.jobId as string;
		const targetResultId = result.result_id;
		const requestGeneration = ++sourceRequestGeneration;
		sourceViewerLoading = true;
		try {
			const resp = await s.loadSources(targetResultId);
			if (requestGeneration !== sourceRequestGeneration) return;
			if (targetJobId !== $page.params.jobId || targetResultId !== s.currentResult?.result_id) return;
			sourceViewerResults = resp.results ?? [];
		} catch (err) {
			if (requestGeneration !== sourceRequestGeneration) return;
			sourceViewerResults = [];
			console.error('Failed to load sources', err);
		} finally {
			if (requestGeneration === sourceRequestGeneration) sourceViewerLoading = false;
		}
	}

	function openSourceViewer() {
		if (!s.currentResult) return;
		sourceViewerResults = [];
		s.openSourceViewerModal();
		void loadSourcesForCurrent();
	}

	async function handleApplyOverride(field: string, source: string) {
		if (!s.currentResult) return;
		pendingOverrideField = field;
		try {
			await s.applyFieldOverride(field, source);
			await loadSourcesForCurrent();
		} finally {
			pendingOverrideField = null;
		}
	}

	let creditGuidanceRegion = $state<HTMLElement | undefined>();
	async function openCreditGuidance(filePath: string) {
		if (!s.openCreditGuidance(filePath)) return;
		activeTab = 'movies';
		const request = s.creditGuidanceRequest;
		await focusCreditGuidance(
			tick,
			() => request === s.creditGuidanceRequest && s.viewMode === 'detail' && activeTab === 'movies' &&
				(s.currentMovieGroup?.results.some(result => result.file_path === filePath) ?? false),
			() => creditGuidanceRegion,
		);
	}
	function handleDetailKeydown(event: KeyboardEvent) {
		if (activeTab !== 'movies' || s.viewMode !== 'detail' || s.movieResults.length <= 1) return;
		if (
			s.showImageManagerModal ||
			s.showOutputPreviewModal ||
			s.showTrailerModal ||
			s.showImageViewer ||
			s.showPosterCropModal ||
			s.showRescrapeModal ||
			s.showDestinationBrowser ||
			s.showSourceViewerModal ||
			document.querySelector('[role="dialog"], [aria-modal="true"]')
		) {
			return;
		}
		const delta = resolveDetailArrowNavDelta(event);
		if (delta === 0) return;
		const nextIndex = s.currentMovieIndex + delta;
		if (nextIndex < 0 || nextIndex >= s.movieResults.length) return;
		event.preventDefault();
		s.currentMovieIndex = nextIndex;
	}
</script>

<svelte:window onkeydown={handleDetailKeydown} />

<div class="w-full px-4 py-6 lg:px-6">
	<div class="space-y-6">
		{#if s.loading}
			<div class="text-center py-12">
				<p class="text-muted-foreground">{m.review_loading_job()}</p>
			</div>
		{:else if s.error}
			<Card class="p-6">
				<div role="alert" aria-labelledby="review-load-error-title" class="text-center text-destructive">
					<CircleAlert class="h-12 w-12 mx-auto mb-4" />
					<p id="review-load-error-title" class="font-semibold">{m.review_error_title()}</p>
					<p class="text-sm">{s.error}</p>
					<div class="mt-4 flex justify-center gap-2">
						<Button onclick={s.retryLoad}>{m.review_retry_load()}</Button>
						<Button variant="outline" onclick={() => goto('/browse')}>
							{#snippet children()}
								<ChevronLeft class="h-4 w-4 mr-2" />
								{m.review_back_to_browse()}
							{/snippet}
						</Button>
					</div>
				</div>
			</Card>
		{:else if s.job && !hasMovies && !hasFailed}
			{#if s.refreshError}
				<div role="status" aria-live="polite" class="flex items-center justify-between gap-4 rounded-md border border-amber-500/40 bg-amber-500/10 p-3 text-sm">
					<span>{s.refreshError}</span>
					<Button variant="outline" size="sm" onclick={s.retryLoad}>{m.review_retry_load()}</Button>
				</div>
			{/if}
			<Card class="p-6">
				<div class="text-center">
					<p class="text-muted-foreground">{m.review_no_movies()}</p>
					<Button onclick={() => goto('/browse')} class="mt-4">
						{#snippet children()}
							<ChevronLeft class="h-4 w-4 mr-2" />
							{m.review_back_to_browse()}
						{/snippet}
					</Button>
				</div>
			</Card>
		{:else if s.job}
			{#if s.refreshError}
				<div role="status" aria-live="polite" class="flex items-center justify-between gap-4 rounded-md border border-amber-500/40 bg-amber-500/10 p-3 text-sm">
					<span>{s.refreshError}</span>
					<Button variant="outline" size="sm" onclick={s.retryLoad}>{m.review_retry_load()}</Button>
				</div>
			{/if}
			<OrganizeStatusCard
				organizeStatus={s.organizeStatus}
				organizeProgress={s.organizeProgress}
				fileStatuses={s.displayedFileStatuses}
				expectedOrganizeFilePaths={s.expectedOrganizeFilePaths}
				isUpdateMode={s.isUpdateMode}
				retryDisabled={s.creditWritesBlocked || s.isSavingEdits || s.organizing}
				retryAvailable={s.canRetryFailed}
				historicalJob={s.creditGuidance.size > 0 && s.job.status !== 'completed'}
				creditGuidance={s.creditGuidance}
				onReviewCredits={openCreditGuidance}
				reviewCreditsDisabled={s.creditWritesBlocked || s.isSavingEdits || s.organizing}
				onRetryFailed={() => s.retryFailed()}
				onContinue={() => goto('/browse')}
			/>
			<div class="border-b border-border">
				<nav class="flex gap-1" aria-label={m.review_tabs_aria()}>
					<button
						type="button"
						role="tab"
						id="movies-tab"
						aria-selected={activeTab === 'movies'}
						aria-controls="movies-panel"
						onclick={() => (activeTab = 'movies')}
						disabled={!hasMovies}
						class="inline-flex items-center gap-2 border-b-2 px-4 py-3 text-sm font-medium transition-colors
							{activeTab === 'movies'
								? 'border-primary text-primary'
								: 'border-transparent text-muted-foreground hover:border-border hover:text-foreground'}
							{!hasMovies ? 'opacity-50 cursor-not-allowed' : 'cursor-pointer'}"
					>
						<Film class="h-4 w-4" />
						{m.review_tab_movies()}
						{#if hasMovies}
							<span class="rounded-full bg-muted px-2 py-0.5 text-xs font-normal">
								{s.movieResults.length}
							</span>
						{/if}
					</button>
					<button
						type="button"
						role="tab"
						id="failed-tab"
						aria-selected={activeTab === 'failed'}
						aria-controls="failed-panel"
						onclick={() => (activeTab = 'failed')}
						disabled={!hasFailed}
						class="inline-flex items-center gap-2 border-b-2 px-4 py-3 text-sm font-medium transition-colors
							{activeTab === 'failed'
								? 'border-primary text-primary'
								: 'border-transparent text-muted-foreground hover:border-border hover:text-foreground'}
							{!hasFailed ? 'opacity-50 cursor-not-allowed' : 'cursor-pointer'}"
					>
						<AlertTriangle class="h-4 w-4" />
						{m.review_tab_failed()}
						{#if hasFailed}
							<span class="rounded-full bg-destructive/10 text-destructive px-2 py-0.5 text-xs font-normal">
								{s.failedResults.length}
							</span>
						{/if}
					</button>
				</nav>
			</div>

			<div
				role="tabpanel"
				id="movies-panel"
				aria-labelledby="movies-tab"
				hidden={activeTab !== 'movies'}
				class={activeTab === 'movies' ? 'space-y-6' : ''}
			>
				{#if activeTab === 'movies' && s.currentMovie && s.currentResult}
					{#if !s.organizing && !s.isUpdateMode && s.canOrganize && s.getEffectiveOperationMode() !== 'metadata-artwork'}
						<VideoCollisionPanel report={s.videoCollisionReport} pending={s.videoCollisionPending} error={s.videoCollisionError} blocked={s.videoCollisionBlocked} decisions={s.videoCollisionDecisions} onReview={s.reviewVideoCollisions} onDecide={s.decideVideoCollision} />
					{/if}
					<ReviewHeader
						isUpdateMode={s.isUpdateMode}
						canOrganize={s.canOrganize}
						organizing={s.organizing}
						movieResultsLength={s.movieResults.length}
						destinationPath={s.destinationPath}
						operationMode={s.getEffectiveOperationMode()}
						applyInvalid={s.applyInvalid || s.creditWritesBlocked || s.isSavingEdits || s.videoCollisionBlocked}
						bind:viewMode={s.viewMode}
						bind:forceOverwrite={s.forceOverwrite}
						bind:preserveNfo={s.preserveNfo}
						bind:skipNfo={s.skipNfo}
						bind:skipDownload={s.skipDownload}
						bind:overwriteExistingMedia={s.overwriteExistingMedia}
						bind:applyPreset={s.applyPreset}
						bind:applyScalarStrategy={s.applyScalarStrategy}
						bind:applyArrayStrategy={s.applyArrayStrategy}
						usesLegacyApplyDefaults={s.usesLegacyApplyDefaults}
						selectedCount={s.selectedCount}
						allSelected={s.allSelected}
						bulkExcluding={s.bulkExcludeMutation.isPending}
						bulkRescraping={s.bulkRescraping}
						completenessFilter={s.completenessFilter}
						tierCounts={s.tierCounts}
						selectionMode={s.selectionMode}
						onToggleCompletenessTier={s.toggleCompletenessTier}
						onToggleSelectionMode={s.toggleSelectionMode}
						onSelectAll={s.selectAllMovies}
						onDeselectAll={s.deselectAllMovies}
						onBulkExclude={s.bulkExcludeMovies}
						onBulkRescrape={s.openBulkRescrapeModal}
						onClose={() => goto('/browse')}
						onUpdateAll={() => s.updateAll()}
						onOrganizeAll={() => s.organizeAll()}
						onSaveAll={s.saveAllEdits}
						hasEdits={s.editedMovieCount > 0}
						editCount={s.editedMovieCount}
						savingEdits={s.isSavingEdits}
						profiles={s.profiles}
						currentProfileId={s.job?.profile_id ?? ''}
						currentProfileName={s.job?.profile_name}
						profileMissing={s.job?.profile_missing ?? false}
						profileDisabled={s.profileSwapDisabled}
						swappingProfile={s.swappingProfile}
						suggestedDestination={s.suggestedProfileDestination}
						onSwapProfile={(id) => { void s.swapProfile(id); }}
						onUseSuggestedDestination={s.useSuggestedProfileDestination}
						onDismissSuggestedDestination={s.dismissSuggestedProfileDestination}
					/>


					{#if s.viewMode === 'grid-poster' || s.viewMode === 'grid-cover'}
						<div class="grid {s.viewMode === 'grid-cover' ? 'grid-cols-[repeat(auto-fill,minmax(min(22rem,100%),1fr))]' : 'grid-cols-[repeat(auto-fill,minmax(min(11rem,100%),1fr))]'} {s.viewMode === 'grid-cover' ? 'gap-2' : 'gap-4'}">
							{#each s.filteredMovieGroups as group}
								{@const effMovie = s.getEffectiveMovie(group.primaryResult.file_path, group.primaryResult.movie)}
								<ReviewGridCard
									posterFallbackMode={s.config?.output?.poster_fallback_mode}
									movieGroup={group}
									isSelected={group.primaryResult.result_id === s.currentResult?.result_id}
									isEdited={s.editedMovies.has(group.primaryResult.file_path)}
									isBulkSelected={s.selectedMovieIds.has(group.movieId)}
									selectionMode={s.selectionMode}
									effectiveMovie={effMovie ?? undefined}
									displayPosterUrl={(() => {
										if (!effMovie) return undefined;
										return s.resolvePosterUrl(effMovie, group.primaryResult.file_path);
									})()}
									displayCoverUrl={effMovie?.cover_url}
									displayImageType={s.viewMode === 'grid-cover' ? 'cover' : 'poster'}
									previewImageURL={s.previewImageURL}
									onclick={(e) => {
										if (s.selectionMode) {
											s.toggleMovieSelection(group.movieId, e.shiftKey);
										} else {
											s.currentMovieIndex = s.movieGroups.findIndex(g => g.movieId === group.movieId);
											s.viewMode = 'detail';
										}
									}}
									completenessConfig={s.completenessConfig}
								/>
							{/each}
						</div>
					{:else}
						{#key `${$page.params.jobId}:${s.currentResult.file_path}`}
							<div class="grid grid-cols-1 gap-4 lg:grid-cols-[clamp(20rem,24vw,22.5rem)_minmax(0,1fr)] lg:gap-6" in:fade|local={{ duration: 180 }}>
							<div class="lg:col-start-2 lg:row-start-1 sticky top-16 z-30 bg-background lg:static lg:z-auto lg:bg-transparent">
							<MovieNavigationCard
								bind:currentMovieIndex={s.currentMovieIndex}
								movieResultsLength={s.movieResults.length}
								currentMovieId={s.currentMovie.id}
								hasChanges={s.hasChanges(s.currentResult.file_path)}
								sourceResults={s.currentMovieGroup?.results || [s.currentResult]}
								primaryFilePath={s.currentResult.file_path}
								bind:showFullSourcePath={s.showFullSourcePath}
								showOutputPreview={s.canPreviewOutput}
								outputPreviewDisabled={s.previewNeedsDestination && !s.destinationPath.trim()}
								onOpenOutputPreview={() => (s.showOutputPreviewModal = true)}
								onExclude={s.excludeCurrentMovie}
							/>
							</div>
							<div class="lg:col-start-1 lg:row-start-1 lg:row-span-2">
							<ReviewMediaSidebar
								posterFallbackMode={s.config?.output?.poster_fallback_mode}
								currentMovie={s.currentMovie}
								displayPosterUrl={s.displayPosterUrl}
								showPosterPanel={s.showPosterPanel}
								showCoverPanel={s.showCoverPanel}
								showTrailerPanel={s.showTrailerPanel}
								showScreenshotsPanel={s.showScreenshotsPanel}
								onOpenImageManager={() => (s.showImageManagerModal = true)}
							onOpenTrailerModal={() => (s.showTrailerModal = true)}
							onOpenPosterViewer={(url) => {
								s.imageViewerImages = [s.previewImageURL(url)];
								s.imageViewerIndex = 0;
								s.imageViewerTitle = m.review_poster();
								s.showImageViewer = true;
							}}
							onOpenCoverViewer={s.openCoverViewer}
							onOpenScreenshotViewer={s.openScreenshotViewer}
							previewImageURL={s.previewImageURL}
						/>
						</div>

						<div class="space-y-6 min-w-0 lg:col-start-2 lg:row-start-2">
							<MovieMetadataCard
								currentMovie={s.currentMovie}
								currentResult={s.currentResult}
								bind:showFieldScraperSources={s.showFieldScraperSources}
								isRescraping={s.rescrapingStates.get(s.currentResult?.result_id || '') || false}
							jobId={$page.params.jobId}
							profileId={s.job?.profile_id ?? ''}
								onOpenRescrape={() => s.currentResult && s.openRescrapeModal(s.currentResult.movie_id)}
							onOpenSourceViewer={openSourceViewer}
								onResetCurrentMovie={s.resetCurrentMovie}
								onUpdateCurrentMovie={s.updateCurrentMovie}
							nfoDifferences={s.nfoDifferences}
							/>

							<OfflineEvidenceCard report={s.currentResult.offline_evidence} />

							{#if s.currentMovie?.code}
								{#key s.creditGuidanceRequest}
									<section bind:this={creditGuidanceRegion} tabindex="-1" aria-label={m.review_credit_panel_title()} class="scroll-mt-24">
										<CollisionPanel
											movieContentId={s.currentMovie.code}
											onMutationStart={s.beginCreditMutation}
											disabled={s.organizing || s.isSavingEdits}
											showEmpty={s.currentMovieGroup?.results.some(result => result.file_path === s.creditGuidanceFilePath) ?? false}
										/>
									</section>
								{/key}
							{/if}

							<Card class="p-6">
								<ActressEditor
									movie={s.currentMovie!}
									actressSortOrder={s.job?.actress_sort_order}
									onUpdate={s.updateCurrentMovie}
									onCreditMutationStart={s.beginCreditMutation}
								onPersistEdits={s.saveAllEdits}
								savingEdits={s.isSavingEdits}
								organizing={s.organizing}
									actressSources={s.currentResult.actress_sources}
									showFieldSources={s.showFieldScraperSources}
								/>
							</Card>

							

							
							{#if s.canOrganize}
								<DestinationSettingsCard
									bind:destinationPath={s.destinationPath}
									bind:organizeOperation={s.organizeOperation}
								previewNeedsDestination={s.previewNeedsDestination}
									effectiveOperationMode={s.getEffectiveOperationMode()}
									bind:skipNfo={s.skipNfo}
									bind:skipDownload={s.skipDownload}
									onOpenDestinationBrowser={s.openDestinationBrowser}
								/>
							{/if}

							

{#if s.canOrganize}
								<ReviewActionBar
									isUpdateMode={s.isUpdateMode}
									organizing={s.organizing}
									destinationPath={s.destinationPath}
									operationMode={s.getEffectiveOperationMode()}
									applyInvalid={s.applyInvalid || s.creditWritesBlocked || s.isSavingEdits || s.videoCollisionBlocked}
									movieResultsLength={s.movieResults.length}
									onCancel={() => goto('/browse')}
									onOrganizeAll={() => s.organizeAll()}
								/>
							{/if}
						</div>
						</div>
					{/key}
					{/if}
				{:else if activeTab === 'movies'}
					<Card class="p-6">
						<div class="text-center text-muted-foreground">
							<p>{m.review_no_movies_yet()}</p>
						</div>
					</Card>
				{/if}
			</div>

			<div
				role="tabpanel"
				id="failed-panel"
				aria-labelledby="failed-tab"
				hidden={activeTab !== 'failed'}
				class="space-y-6"
			>
				{#if activeTab === 'failed'}
					{#if hasFailed}
						<UnidentifiedFilesCard
							failedResults={s.failedResults}
							onSearchManually={s.openRescrapeModalForFailed}
						/>
						<div class="text-center">
							<Button onclick={() => goto('/browse')}>
								{#snippet children()}
									<ChevronLeft class="h-4 w-4 mr-2" />
									{m.review_back_to_browse()}
								{/snippet}
							</Button>
						</div>
					{:else}
						<Card class="p-6">
							<div class="text-center text-muted-foreground">
								<p>{m.review_no_failed()}</p>
							</div>
						</Card>
					{/if}
				{/if}
			</div>
		{/if}
	</div>
</div>



{#if s.currentMovie && s.currentResult}
	<ImageManagerModal
		posterFallbackMode={s.config?.output?.poster_fallback_mode}
		bind:show={s.showImageManagerModal}
		currentMovie={s.currentMovie}
		currentResult={s.currentResult}
		displayPosterUrl={s.displayPosterUrl}
		showFieldScraperSources={s.showFieldScraperSources}
		canResetPoster={s.canResetPoster}
		canResetCover={s.canResetCover}
		onUpdateCurrentMovie={s.updateCurrentMovie}
		onUseScreenshotAsPoster={s.useScreenshotAsPoster}
		onUseScreenshotAsCover={s.useScreenshotAsCover}
		onOpenPosterCropModal={s.posterCropController.openPosterCropModal}
		onResetPoster={s.resetPoster}
		onResetCover={s.resetCover}
	/>
{/if}

<OutputPreviewModal
	bind:show={s.showOutputPreviewModal}
	preview={s.preview}
	destinationPath={s.destinationPath}
	previewNeedsDestination={s.previewNeedsDestination}
	onClose={() => (s.showOutputPreviewModal = false)}
/>


<VideoModal
	bind:show={s.showTrailerModal}
	videoUrl={s.currentMovie?.trailer_url ?? ''}
	title={m.review_trailer_title()}
	onClose={() => (s.showTrailerModal = false)}
/>

<ImageViewer
	bind:show={s.showImageViewer}
	images={s.imageViewerImages}
	initialIndex={s.imageViewerIndex}
	title={s.imageViewerTitle}
	onClose={s.closeImageViewer}
/>

<PosterCropModal
	bind:show={s.showPosterCropModal}
	posterCropSaving={s.posterCropSaving}
	posterCropLoadError={s.posterCropLoadError}
	cropSourceURL={s.cropSourceURL}
	cropMetrics={s.cropMetrics}
	cropBox={s.cropBox}
	overlayStyle={s.posterCropController.getPosterCropOverlayStyle()}
	configMaxPosterHeight={s.config?.output?.max_poster_height ?? 0}
	maxPosterHeight={s.maxPosterHeight}
	onClose={s.posterCropController.closePosterCropModal}
	onReset={s.posterCropController.resetPosterCropBox}
	onApply={s.posterCropController.applyPosterCrop}
	onImageLoad={s.posterCropController.handlePosterCropImageLoad}
	onImageError={s.posterCropController.handlePosterCropImageError}
	onCropMouseDown={s.posterCropController.startPosterCropDrag}
	onMaxPosterHeightChange={(v) => { s.maxPosterHeight = v; }}
/>

<RescrapeModal
	bind:show={s.showRescrapeModal}
	rescraping={s.rescrapingStates.get(s.rescrapeResultId) || false || s.bulkRescraping}
	rescrapeMovieId={s.rescrapeMovieId}
	rescrapeMovieName={s.currentMovie?.id}
	bulkMovieCount={s.bulkRescrapeMovieIds.length || undefined}
	availableScrapers={s.availableScrapers}
	bind:selectedScrapers={s.rescrapeSelectedScrapers}
	bind:manualSearchMode={s.manualSearchMode}
	bind:manualSearchInput={s.manualSearchInput}
	bind:rescrapePreset={s.rescrapePreset}
	bind:rescrapeScalarStrategy={s.rescrapeScalarStrategy}
	onApplyPreset={(preset) => s.applyRescrapePreset(preset)}
	onExecute={s.bulkRescrapeMovieIds.length > 0 ? s.executeBulkRescrape : s.executeRescrape}
/>

<DestinationBrowserModal
	bind:show={s.showDestinationBrowser}
	destinationPath={s.destinationPath}
	bind:tempDestinationPath={s.tempDestinationPath}
	onCancel={s.cancelDestination}
	onConfirm={s.confirmDestination}
/>

<BulkRescrapeProgress
	progress={s.bulkRescrapeProgress}
	active={s.bulkRescraping}
	onDismiss={() => { s.dismissBulkRescrapeProgress(); }}
/>

<SourceViewerModal
	bind:show={s.showSourceViewerModal}
	loading={sourceViewerLoading}
	results={sourceViewerResults}
	fieldSources={s.currentResult?.field_sources}
	pendingField={pendingOverrideField}
	onLoad={loadSourcesForCurrent}
	onApply={handleApplyOverride}
/>
