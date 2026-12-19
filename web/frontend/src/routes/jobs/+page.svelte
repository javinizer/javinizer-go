<script lang="ts">
	import * as m from '$lib/paraglide/messages';
	import { formatDate as formatDateL } from '$lib/i18n/format';
	import { goto } from '$app/navigation';
	import { fade, fly } from 'svelte/transition';
	import { page } from '$app/stores';
	import { confirmDialog } from '$lib/stores/dialog.svelte';
	import { createMutation, useQueryClient } from '@tanstack/svelte-query';
	import {
		Activity,
		ArrowRight,
		ChevronLeft,
		ChevronRight,
		CircleX,
		Clock,
		RefreshCw,
		CheckCircle2,
		AlertTriangle,
		FolderOpen,
		Trash2,
		Eye,
		Undo2,
		Timer
	} from 'lucide-svelte';
	import Card from '$lib/components/ui/Card.svelte';
	import Button from '$lib/components/ui/Button.svelte';
	import StatusBadge from '$lib/components/StatusBadge.svelte';
	import RevertConfirmationModal from '$lib/components/RevertConfirmationModal.svelte';
	import { apiClient } from '$lib/api/client';
	import { getErrorMessage } from '$lib/utils';
	import { retryDmmPreview } from '$lib/utils/dmm-preview';
	import { toastStore } from '$lib/stores/toast';
	import { getRevertibleOperationCount } from '$lib/utils/revertible';
	import { createBatchJobsQuery, createConfigQuery } from '$lib/query/queries';
	import type { BatchJobResponse, FileResult } from '$lib/api/types';

	const queryClient = useQueryClient();

	const jobsQuery = createBatchJobsQuery();
	let jobs = $derived(jobsQuery.data?.jobs ?? []);
	let loading = $derived(jobsQuery.isPending && !jobsQuery.data);
	let isRefreshing = $derived(jobsQuery.isFetching && !!jobsQuery.data);
	let hasLoadedOnce = $derived(!!jobsQuery.data);
	let error = $derived(jobsQuery.error?.message ?? null);

	const configQuery = createConfigQuery();
	let config = $derived(configQuery.data ?? null);

	let isClearing = $state(false);
	let olderThanDays = $state(30);
	let isCleaningHistory = $state(false);
	let isCleaningEvents = $state(false);

	// Reactive per-job poster error state — reset when the job list changes
	// so a refreshed (same-URL) poster re-fetches instead of staying hidden
	// by a stale onerror display:none from a prior failed load.
	let posterErrors = $state<Set<string | undefined>>(new Set());
	$effect(() => { paginatedJobs; posterErrors = new Set(); });
	let activeFilter = $state<string>('all');
	let currentPage = $state(1);
	const pageSize = 10;

	let revertModalOpen = $state(false);
	let revertTargetId = $state('');
	let revertFileCount = $state(0);

	$effect(() => {
		const statusParam = $page.url.searchParams.get('status');
		if (statusParam && ['running', 'completed', 'failed', 'cancelled', 'organized', 'reverted'].includes(statusParam)) {
			activeFilter = statusParam;
		} else {
			activeFilter = 'all';
		}
	});

	const cancelJobMutation = createMutation(() => ({
		mutationFn: (id: string) => apiClient.cancelBatchJob(id),
		onSuccess: () => { void queryClient.invalidateQueries({ queryKey: ['batch-jobs'] }); },
		onError: (err: Error) => {
			toastStore.error(err.message || m.common_unknown_error());
		}
	}));

	const dismissJobMutation = createMutation(() => ({
		mutationFn: (id: string) => apiClient.deleteBatchJob(id),
		onSuccess: () => { void queryClient.invalidateQueries({ queryKey: ['batch-jobs'] }); },
		onError: (err: Error) => {
			toastStore.error(err.message || m.common_unknown_error());
		}
	}));

	const revertBatchMutation = createMutation(() => ({
		mutationFn: (targetJobId: string) => apiClient.revertBatchJob(targetJobId),
		onSuccess: (result) => {
			revertModalOpen = false;
			if (result.failed > 0 || result.skipped > 0) {
				toastStore.warning(m.jobs_revert_incomplete(result));
			} else {
				toastStore.success(m.jobs_revert_success({ count: result.succeeded }));
			}
			void queryClient.invalidateQueries({ queryKey: ['batch-jobs'] });
		},
		onError: (err: Error) => {
			toastStore.error(m.jobs_revert_failed({ error: err.message }));
			revertModalOpen = false;
		}
	}));

	function setFilter(filter: string) {
		activeFilter = filter;
		const url = new URL($page.url);
		if (filter === 'all') {
			url.searchParams.delete('status');
		} else {
			url.searchParams.set('status', filter);
		}
		void goto(url, { replaceState: true, noScroll: true, keepFocus: true });
	}

	function getJobsByStatus(status: string): BatchJobResponse[] {
		return jobs.filter(job => job.status.toLowerCase() === status.toLowerCase());
	}

	function getStatusCount(status: string): number {
		return getJobsByStatus(status).length;
	}

	let filteredJobs = $derived.by(() => {
		if (activeFilter === 'all') {
			return jobs;
		}
		return getJobsByStatus(activeFilter);
	});

	let totalPages = $derived(Math.max(1, Math.ceil(filteredJobs.length / pageSize)));
	let paginatedJobs = $derived(filteredJobs.slice((currentPage - 1) * pageSize, currentPage * pageSize));

	$effect(() => {
		activeFilter;
		currentPage = 1;
	});

	$effect(() => {
		if (jobsQuery.data && currentPage > totalPages) {
			currentPage = totalPages;
		}
	});

	async function clearAllJobs() {
		const clearableJobs = jobs.filter(job => job.status.toLowerCase() !== 'running');
		if (clearableJobs.length === 0) return;

		if (!(await confirmDialog(m.jobs_clear_confirm_title(), m.jobs_clear_confirm_desc({ count: clearableJobs.length }), { variant: 'danger', confirmLabel: m.jobs_clear_all() }))) return;

		isClearing = true;
		let failedCount = 0;

		try {
			for (const job of clearableJobs) {
				try {
					await apiClient.deleteBatchJob(job.id);
				} catch (e) {
					failedCount++;
				}
			}

			if (failedCount > 0) {
				toastStore.error(m.jobs_clear_failed({ count: failedCount }));
			}

			void queryClient.invalidateQueries({ queryKey: ['batch-jobs'] });
		} finally {
			isClearing = false;
		}
	}

	async function cleanHistory() {
		if (!olderThanDays || !Number.isFinite(olderThanDays) || olderThanDays < 1) {
			toastStore.error(m.jobs_valid_days());
			return;
		}
		isCleaningHistory = true;
		try {
			const result = await apiClient.deleteHistoryBulk({ older_than_days: olderThanDays });
			toastStore.success(m.jobs_history_deleted({ deleted: result.deleted, days: olderThanDays }));
		} catch (e) {
			toastStore.error(m.jobs_history_clean_failed({ error: getErrorMessage(e, m.common_unknown_error()) }));
		} finally {
			isCleaningHistory = false;
		}
	}

	async function cleanEvents() {
		if (!olderThanDays || !Number.isFinite(olderThanDays) || olderThanDays < 1) {
			toastStore.error(m.jobs_valid_days());
			return;
		}
		isCleaningEvents = true;
		try {
			const result = await apiClient.deleteEvents({ older_than_days: olderThanDays });
			toastStore.success(m.jobs_events_deleted({ deleted: result.deleted, days: olderThanDays }));
		} catch (e) {
			toastStore.error(m.jobs_events_clean_failed({ error: getErrorMessage(e, m.common_unknown_error()) }));
		} finally {
			isCleaningEvents = false;
		}
	}

	function openRevertModal(jobId: string, fileCount: number) {
		revertTargetId = jobId;
		revertFileCount = fileCount;
		revertModalOpen = true;
	}

	// codex P2 (PR #241 F2): terminal noop rows are non-revertible — the
	// shared helper subtracts them alongside reverted rows.
	function getRevertableCount(job: BatchJobResponse): number {
		return getRevertibleOperationCount(job);
	}

	async function handleRevertConfirm(): Promise<void> {
		const targetId = revertTargetId;
		if (!targetId) return;
		await revertBatchMutation.mutateAsync(targetId);
	}

	function formatDate(dateStr: string): string {
		const date = new Date(dateStr);
		const now = new Date();
		const diffMs = now.getTime() - date.getTime();
		const diffMins = Math.floor(diffMs / 60000);
		const diffHours = Math.floor(diffMs / 3600000);
		const diffDays = Math.floor(diffMs / 86400000);

		if (diffMins < 1) return m.jobs_just_now();
		if (diffMins < 60) return m.jobs_minutes_ago({ count: diffMins });
		if (diffHours < 24) return m.jobs_hours_ago({ count: diffHours });
		if (diffDays < 7) return m.jobs_days_ago({ count: diffDays });
		return formatDateL(date, { dateStyle: 'medium' });
	}

	function getStatusConfig(status: string): { icon: typeof Clock; color: string; bg: string; label: string } {
		const s = status.toLowerCase();
		switch (s) {
			case 'running':
				return { icon: Clock, color: 'text-blue-500', bg: 'bg-blue-500/10', label: m.jobs_status_running() };
			case 'completed':
				return { icon: CheckCircle2, color: 'text-green-500', bg: 'bg-green-500/10', label: m.jobs_status_ready() };
			case 'failed':
				return { icon: AlertTriangle, color: 'text-red-500', bg: 'bg-red-500/10', label: m.jobs_status_failed() };
			case 'organized':
				return { icon: CheckCircle2, color: 'text-purple-500', bg: 'bg-purple-500/10', label: m.jobs_status_organized() };
			case 'cancelled':
				return { icon: CircleX, color: 'text-gray-400', bg: 'bg-gray-500/10', label: m.jobs_status_cancelled() };
			case 'reverted':
				return { icon: Undo2, color: 'text-yellow-500', bg: 'bg-yellow-500/10', label: m.jobs_status_reverted() };
			default:
				return { icon: Clock, color: 'text-gray-400', bg: 'bg-gray-500/10', label: status };
		}
	}

	function getFirstPoster(job: BatchJobResponse): string | null {
		const results = Object.values(job.results || {});
		for (const r of results) {
			if (r.movie?.cropped_poster_url) {
				return apiClient.withSessionParam(r.movie.cropped_poster_url);
			}
			if (r.movie?.poster_url) {
				return apiClient.getPreviewImageURL(r.movie.poster_url);
			}
		}
		return null;
	}

	function getFileNames(job: BatchJobResponse): string {
		const files = job.files || Object.keys(job.results || {});
		if (files.length === 0) return m.jobs_no_files();
		if (files.length === 1) {
			const name = files[0].split('/').pop() || files[0];
			return name.length > 40 ? name.slice(0, 37) + '...' : name;
		}
		const first = files[0].split('/').pop() || files[0];
		return m.jobs_file_count_more({ first, count: files.length - 1 });
	}
</script>

<div class="min-h-screen bg-background">
	<div class="w-full px-4 py-8 lg:px-6">
		<div class="flex flex-col sm:flex-row sm:items-center sm:justify-between gap-4 mb-6">
			<div>
				<h1 class="text-2xl font-bold tracking-tight">{m.jobs_title()}</h1>
				<p class="text-muted-foreground text-sm mt-1">{m.jobs_desc()}</p>
			</div>
			<div class="flex items-center gap-2">
				<Button variant="outline" size="sm" onclick={() => queryClient.invalidateQueries({ queryKey: ['batch-jobs'] })} disabled={isRefreshing || isClearing}>
					<RefreshCw class="h-4 w-4 mr-1.5 {isRefreshing ? 'animate-spin' : ''}" />
					{m.jobs_refresh()}
				</Button>
				<Button
					variant="destructive"
					size="sm"
					onclick={clearAllJobs}
					disabled={isClearing || jobs.length === 0 || jobs.every(j => j.status.toLowerCase() === 'running')}
					title={m.jobs_clear_all_tooltip()}
				>
					<Trash2 class="h-4 w-4 mr-1.5 {isClearing ? 'animate-pulse' : ''}" />
					{isClearing ? m.jobs_clearing() : m.jobs_clear_all()}
				</Button>
				<Button size="sm" onclick={() => goto('/browse')}>
					<FolderOpen class="h-4 w-4 mr-1.5" />
					{m.jobs_new_scrape()}
				</Button>
			</div>
		</div>

		<div class="flex items-center gap-2 mb-6 p-3 bg-card border border-border rounded-lg">
			<Timer class="h-4 w-4 text-muted-foreground flex-shrink-0" />
			<label class="text-sm text-muted-foreground whitespace-nowrap" for="older-than-days">{m.jobs_older_than()}</label>
			<input
				id="older-than-days"
				type="number"
				bind:value={olderThanDays}
				min="1"
				class="w-20 h-8 rounded-md border border-input bg-background px-2 text-sm"
			/>
			<span class="text-sm text-muted-foreground">{m.jobs_days()}</span>
			<div class="flex items-center gap-2 ml-2">
								<Button
					variant="destructive"
					size="sm"
					onclick={cleanHistory}
					disabled={isCleaningHistory || isCleaningEvents || olderThanDays < 1}
				>
					{isCleaningHistory ? m.jobs_cleaning() : m.jobs_clean_history()}
				</Button>
				<Button
					variant="destructive"
					size="sm"
					onclick={cleanEvents}
					disabled={isCleaningHistory || isCleaningEvents || olderThanDays < 1}
				>
					{isCleaningEvents ? m.jobs_cleaning() : m.jobs_clean_events()}
				</Button>
			</div>
		</div>

		{#if error}
			<div in:fade={{ duration: 150 }} class="mb-4">
				<Card class="p-3 bg-destructive/5 border-destructive/20">
					<div class="flex items-center gap-2 text-destructive text-sm">
						<AlertTriangle class="h-4 w-4" />
						<span>{error}</span>
					</div>
				</Card>
			</div>
		{/if}

		{#if !loading || hasLoadedOnce}
			<div class="flex flex-wrap gap-1.5 mb-6" in:fade={{ duration: 150 }}>
				{#each ['all', 'running', 'failed', 'completed', 'cancelled', 'organized', 'reverted'] as filter}
					{@const count = filter === 'all' ? jobs.length : getStatusCount(filter)}
					<Button
						variant={activeFilter === filter ? 'default' : 'ghost'}
						size="sm"
						onclick={() => setFilter(filter)}
					>
						{filter === 'all' ? m.jobs_filter_all() : getStatusConfig(filter).label}
						<span class="ml-1.5 text-xs opacity-70">({count})</span>
					</Button>
				{/each}
			</div>
		{/if}

		{#if loading && !hasLoadedOnce}
			<div class="flex items-center justify-center py-20">
				<div class="text-center">
					<Clock class="h-8 w-8 animate-spin mx-auto mb-3 text-muted-foreground" />
					<p class="text-muted-foreground text-sm">{m.jobs_loading()}</p>
				</div>
			</div>
		{:else if jobs.length === 0}
			<Card class="p-12 text-center">
				<Activity class="h-12 w-12 mx-auto mb-4 text-muted-foreground/50" />
				<p class="text-muted-foreground mb-4">{m.jobs_empty()}</p>
				<Button onclick={() => goto('/browse')}>
					<ArrowRight class="h-4 w-4 mr-1.5" />
					{m.jobs_start_first_scrape()}
				</Button>
			</Card>
		{:else if filteredJobs.length === 0}
			<Card class="p-8 text-center">
				<p class="text-muted-foreground">{m.jobs_no_match()}</p>
			</Card>
		{:else}
			<div class="space-y-3" in:fade={{ duration: 150 }}>
					{#each paginatedJobs as job, index (job.id)}
						{@const statusConfig = getStatusConfig(job.status)}
						{@const poster = getFirstPoster(job)}
						<div
							in:fly={{ y: 10, duration: 200, delay: Math.min(index * 30, 150) }}
							class="group"
						>
							<Card class="overflow-hidden hover:border-border/80 transition-colors shadow-sm">
								<div class="flex items-center p-3 gap-4">
									{#if poster}
										<div class="w-20 h-20 flex-shrink-0 bg-muted rounded-md overflow-hidden flex items-center justify-center">
											<!-- [hidden] attr: a Tailwind 'block'/'flex' utility on this <img>
											     would override [hidden]; keep display utilities off this element -->
											<img
												src={poster}
												alt=""
												class="w-full h-full object-cover object-center" hidden={posterErrors.has(poster)}
												onerror={(e) => { if (!retryDmmPreview(e.currentTarget, poster)) posterErrors = new Set([...posterErrors, poster]); }}
											/>
										</div>
									{:else}
										<div class="w-20 h-20 flex-shrink-0 bg-muted rounded-md flex items-center justify-center">
											<FolderOpen class="h-8 w-8 text-muted-foreground/30" />
										</div>
									{/if}

									<div class="flex-1 min-w-0">
										<div class="flex flex-wrap items-center gap-2 mb-1">
											<span class="font-mono text-xs text-muted-foreground">
												{job.id.slice(0, 8)}
											</span>
											<span class="inline-flex items-center gap-1 px-1.5 py-0.5 rounded text-xs font-medium {statusConfig.bg} {statusConfig.color}">
												<statusConfig.icon class="h-3 w-3" />
												{statusConfig.label}
											</span>
											{#if job.profile_id}
												{#if job.profile_missing}
													<span class="inline-flex items-center gap-1 px-1.5 py-0.5 rounded text-xs font-medium bg-amber-500/10 text-amber-600 dark:text-amber-400">
														<AlertTriangle class="h-3 w-3" />
														{m.jobs_profile_missing()}
													</span>
												{:else}
													<span class="inline-flex items-center px-2 py-0.5 rounded-full text-xs font-medium bg-secondary text-secondary-foreground">
														{job.profile_name || job.profile_id}
													</span>
												{/if}
											{/if}
										</div>
										<p class="text-sm truncate mb-1.5" title={job.files?.[0]}>
											{getFileNames(job)}
										</p>
										<div class="flex items-center gap-4 text-xs text-muted-foreground">
											<span>{m.jobs_file_count({ count: job.total_files })}</span>
											{#if job.completed > 0}
												<span class="text-green-600">{m.jobs_done({ count: job.completed })}</span>
											{/if}
											{#if job.failed > 0}
												<span class="text-red-500">{m.jobs_failed_count({ count: job.failed })}</span>
											{/if}
											<span>{formatDate(job.started_at)}</span>
										</div>

										{#if job.status.toLowerCase() === 'running'}
											<div class="mt-2">
												<div class="h-1.5 rounded-full bg-muted overflow-hidden">
													<div
														class="h-full bg-primary transition-all duration-300"
														style="width: {Math.max(0, Math.min(100, job.progress))}%"
													></div>
												</div>
											</div>
										{/if}
									</div>

									<div class="flex items-center gap-1.5 flex-shrink-0">
										{#if job.status.toLowerCase() === 'running'}
											<Button variant="destructive" size="sm" onclick={() => cancelJobMutation.mutate(job.id)} disabled={cancelJobMutation.isPending}>
													{m.jobs_cancel()}
											</Button>
											<Button variant="default" size="sm" onclick={() => goto(`/review/${job.id}?return=source`)}>
												<Eye class="h-4 w-4 mr-1" />
													{m.jobs_view()}
											</Button>
										{:else if job.status.toLowerCase() === 'completed'}
											{#if job.completed > 0}
												<Button variant="default" size="sm" onclick={() => goto(`/review/${job.id}?return=source`)}>
														{m.jobs_review_organize()}
												</Button>
											{/if}
											{#if job.failed > 0}
												<Button variant="outline" size="sm" class="min-w-[150px]" onclick={() => goto(`/review/${job.id}?tab=failed&return=source`)} title={m.jobs_view_failed_tooltip()}>
													<Eye class="h-4 w-4 mr-1" />
													{job.completed > 0 ? m.jobs_review_failed() : m.jobs_view_failed()}
												</Button>
											{/if}
											<Button variant="ghost" size="sm" onclick={() => dismissJobMutation.mutate(job.id)} disabled={dismissJobMutation.isPending} title={m.jobs_dismiss()}>
												<Trash2 class="h-4 w-4 text-muted-foreground" />
											</Button>
										{:else if job.status.toLowerCase() === 'organized'}
											<Button variant="secondary" size="sm" onclick={() => goto(`/jobs/${job.id}`)}>
												<ArrowRight class="h-4 w-4 mr-1" />
													{m.jobs_view_details()}
											</Button>
											{#if config?.output?.allow_revert && getRevertableCount(job) > 0}
											<Button
												variant="destructive"
												size="sm"
												onclick={() => openRevertModal(job.id, getRevertableCount(job))}
												disabled={revertBatchMutation.isPending}
											>
												<Undo2 class="h-4 w-4 mr-1" />
													{m.jobs_revert()}
											</Button>
											{/if}
											<Button variant="ghost" size="sm" onclick={() => dismissJobMutation.mutate(job.id)} disabled={dismissJobMutation.isPending} title={m.jobs_dismiss()}>
												<Trash2 class="h-4 w-4 text-muted-foreground" />
											</Button>
										{:else if job.status.toLowerCase() === 'failed'}
											<Button variant="outline" size="sm" class="min-w-[150px]" onclick={() => goto(`/review/${job.id}?tab=failed&return=source`)} title={m.jobs_view_failed_tooltip()}>
												<Eye class="h-4 w-4 mr-1" />
												{job.completed > 0 ? m.jobs_review() : m.jobs_view_failed()}
											</Button>
											<Button variant="ghost" size="sm" onclick={() => dismissJobMutation.mutate(job.id)} disabled={dismissJobMutation.isPending} title={m.jobs_dismiss()}>
												<Trash2 class="h-4 w-4 text-muted-foreground" />
											</Button>
										{:else}
											<Button variant="ghost" size="sm" onclick={() => dismissJobMutation.mutate(job.id)} disabled={dismissJobMutation.isPending} title={m.jobs_dismiss()}>
												<Trash2 class="h-4 w-4 text-muted-foreground" />
											</Button>
										{/if}
									</div>
								</div>
							</Card>
						</div>
					{/each}
				</div>

			{#if totalPages > 1}
				<div class="flex items-center justify-between mt-4 px-1">
					<p class="text-sm text-muted-foreground">
						{m.jobs_showing({ start: (currentPage - 1) * pageSize + 1, end: Math.min(currentPage * pageSize, filteredJobs.length), total: filteredJobs.length })}
					</p>
					<div class="flex items-center gap-1">
						<Button variant="outline" size="sm" onclick={() => currentPage--} disabled={currentPage <= 1}>
							<ChevronLeft class="h-4 w-4" />
						</Button>
						{#each Array.from({ length: totalPages }, (_, i) => i + 1) as pageNum}
							<Button
								variant={pageNum === currentPage ? 'default' : 'ghost'}
								size="sm"
								onclick={() => currentPage = pageNum}
							>
								{pageNum}
							</Button>
						{/each}
						<Button variant="outline" size="sm" onclick={() => currentPage++} disabled={currentPage >= totalPages}>
							<ChevronRight class="h-4 w-4" />
						</Button>
					</div>
				</div>
			{/if}
		{/if}
	</div>
</div>

<!-- Revert Confirmation Modal -->
<RevertConfirmationModal
	bind:open={revertModalOpen}
	mode="batch"
	targetId={revertTargetId}
	fileCount={revertFileCount}
	onConfirm={handleRevertConfirm}
	onCancel={() => (revertModalOpen = false)}
/>
