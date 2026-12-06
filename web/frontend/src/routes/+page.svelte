<script lang="ts">
	import { flip } from 'svelte/animate';
	import { goto } from '$app/navigation';
	import { browser } from '$app/environment';
	import { cubicOut, quintOut } from 'svelte/easing';
	import { fade, fly, scale } from 'svelte/transition';
	import { createQuery, useQueryClient } from '@tanstack/svelte-query';
	import {
		Activity,
		ArrowRight,
		BookOpen,
		CheckCircle2,
		Clock3,
		FolderOpen,
		Github,
		History,
		Link2,
		RefreshCw,
		Settings,
		TriangleAlert,
		Users,
		CircleX
	} from 'lucide-svelte';
	import Card from '$lib/components/ui/Card.svelte';
	import Button from '$lib/components/ui/Button.svelte';
	import { apiClient } from '$lib/api/client';
	import { websocketStore } from '$lib/stores/websocket';
	import { isTerminalStatus, computeJobProgress, selectLatestJobCounts } from '$lib/utils/job-progress';
	import type { HealthResponse, HistoryRecord, HistoryStats, ProgressMessage } from '$lib/api/types';
	import * as m from '$lib/paraglide/messages';
	import { formatDateTime } from '$lib/i18n/format';
	import { translateProgressMessage } from '$lib/i18n/api-messages';
	import { GITHUB_REPO_URL } from '$lib/constants/links';

	const STORAGE_KEY_INPUT = 'javinizer_input_path';
	const STORAGE_KEY_OUTPUT = 'javinizer_output_path';

	const queryClient = useQueryClient();

	const healthQuery = createQuery(() => ({
		queryKey: ['health'],
		queryFn: () => apiClient.health(),
		staleTime: 30_000
	}));

	const statsQuery = createQuery(() => ({
		queryKey: ['history', 'stats'],
		queryFn: () => apiClient.getHistoryStats(),
		staleTime: 30_000
	}));

	const recentRunsQuery = createQuery(() => ({
		queryKey: ['history', 'recent'],
		queryFn: () => apiClient.getHistory({ limit: 8, offset: 0 }),
		staleTime: 30_000
	}));

	const historyWindowQuery = createQuery(() => ({
		queryKey: ['history', 'window'],
		queryFn: () => apiClient.getHistory({ limit: 200, offset: 0 }),
		staleTime: 30_000
	}));

	const actressCountQuery = createQuery(() => ({
		queryKey: ['actresses', 'count'],
		queryFn: () => apiClient.listActresses({ limit: 1, offset: 0 }),
		staleTime: 30_000
	}));

	const cwdQuery = createQuery(() => ({
		queryKey: ['cwd'],
		queryFn: () => apiClient.getCurrentWorkingDirectory(),
		staleTime: 30_000
	}));

	let health = $derived(healthQuery.data ?? null);
	let stats = $derived(statsQuery.data ?? null);
	let recentRuns = $derived(recentRunsQuery.data?.records ?? []);
	let historyWindow = $derived(historyWindowQuery.data?.records ?? []);
	let actressTotal = $derived(actressCountQuery.data?.total ?? null);
	let currentWorkingDirectory = $derived(cwdQuery.data?.path ?? '');

	let inputPath = $state('');
	let outputPath = $state('');
	let recentRenderKey = $derived.by(() => {
		const records = recentRunsQuery.data?.records;
		if (!records) return 0;
		return records.reduce((hash, r) => ((hash * 31 + r.id) | 0), 0);
	});

	let loading = $derived(
		healthQuery.isPending &&
			statsQuery.isPending &&
			recentRunsQuery.isPending &&
			historyWindowQuery.isPending &&
			actressCountQuery.isPending &&
			cwdQuery.isPending
	);

	let refreshing = $derived(
		!loading &&
			(healthQuery.isFetching ||
				statsQuery.isFetching ||
				recentRunsQuery.isFetching ||
				historyWindowQuery.isFetching ||
				actressCountQuery.isFetching ||
				cwdQuery.isFetching)
	);

	let dashboardError = $derived.by(() => {
		const errors = [
			healthQuery.error,
			statsQuery.error,
			recentRunsQuery.error,
			historyWindowQuery.error,
			actressCountQuery.error,
			cwdQuery.error
		].filter(Boolean);
		if (errors.length === 0) return null;
		if (errors.length === 6) return m.home_load_failed();
		return m.home_partial_errors({ count: errors.length });
	});

	$effect(() => {
		const cwd = cwdQuery.data?.path ?? '';
		if (!browser) return;
		const savedInput = localStorage.getItem(STORAGE_KEY_INPUT);
		const savedOutput = localStorage.getItem(STORAGE_KEY_OUTPUT);
		if (savedInput || cwd) inputPath = savedInput || cwd;
		if (savedOutput || cwd) outputPath = savedOutput || cwd;
	});


	const wsState = $derived($websocketStore);
	const recentRunCount = $derived(recentRuns.length);
	const releaseVersion = $derived(health?.version ?? m.home_version_unknown());

	const sevenDayMetrics = $derived.by(() => {
		const now = Date.now();
		const sevenDaysAgo = now - 7 * 24 * 60 * 60 * 1000;
		const records = historyWindow.filter((record) => {
			const timestamp = Date.parse(record.created_at);
			return !Number.isNaN(timestamp) && timestamp >= sevenDaysAgo;
		});

		const total = records.length;
		const failed = records.filter((record) => record.status === 'failed').length;
		const success = records.filter((record) => record.status === 'success').length;
		const attempted = records.filter((record) => record.status !== 'skipped').length;
		const successRate = attempted > 0 ? Math.round((success / attempted) * 100) : 0;

		return { total, failed, successRate };
	});

	const latestActivity = $derived.by(() => {
		if (wsState.messages.length === 0) return null;
		return wsState.messages[wsState.messages.length - 1];
	});

	// Overall (monotonic) progress for the latest activity's job, so the Home
	// "Current Activity" bar advances 0→100 for BOTH scrape and organize/update
	// instead of oscillating per file or pegging at 100%.
	//
	// This re-applies the reverted iter-5 fix (revert 30e6e53f) SAFELY: the
	// MAJOR regression there was using msgs.length / Object.values(files).length
	// as the total — for organize, messagesByFile holds only terminal per-file
	// 'organized'/'updated' messages (Progress:100), so finished/total pegged at
	// 100% after the first file. The backend now stamps AUTHORITATIVE
	// total_files/completed/failed on every ProgressMessage (see
	// batch.stampJobCounts), so we read totals from the newest WS message that
	// carries them — never from message counts. With authoritative totals,
	// completed+failed ≤ totalFiles always, so the bar is ≤100 and only reaches
	// 100 at completion (NOT pegged after file 1).
	const latestActivityProgress = $derived.by(() => {
		const latest = latestActivity;
		if (!latest) return 0;
		const jobId = latest.job_id;

		// Derive authoritative job-level totals from the newest WS message that
		// carries them (scan backwards). Invariant #1: NEVER use
		// Object.values(files).length / msgs.length as total — that is the
		// iter-6 MAJOR. The only exception is the early-window fallback below.
		const wsCounts = selectLatestJobCounts(wsState.messages, jobId);
		let totalFiles = wsCounts?.totalFiles ?? 0;
		let completed = wsCounts?.completed ?? 0;
		let failed = wsCounts?.failed ?? 0;

		// Early-scrape fallback ONLY: before any total-bearing message arrives,
		// the only signal is how many per-file rows have appeared. Acceptable as a
		// transient pre-total window; organize's first message is job-level and
		// carries total, so this path is effectively scrape-only. Once totals
		// arrive the authoritative snapshot above wins and this is bypassed.
		const filesForJob = wsState.messagesByFile[jobId];
		if (totalFiles === 0) {
			totalFiles = filesForJob ? Object.keys(filesForJob).length : 0;
			completed = 0;
			failed = 0;
		}

		// isRunning: the job has any non-terminal in-flight file, OR the latest
		// status is pending/running (job-level message before per-file rows exist).
		let isRunning = false;
		if (filesForJob) {
			isRunning = Object.values(filesForJob).some((m) => !isTerminalStatus(m.status));
		}
		if (!isRunning && (latest.status === 'pending' || latest.status === 'running')) {
			isRunning = true;
		}

		return computeJobProgress(filesForJob, totalFiles, latest.progress, isRunning, completed + failed);
	});

	// Clamped view of latestActivityProgress so the bar width and the label
	// can never disagree (an out-of-range frame must not render 125% while the
	// bar is capped at 100%).
	const latestActivityProgressPercent = $derived(
		Math.max(0, Math.min(100, latestActivityProgress))
	);

	const activeJobCount = $derived.by(() => {
		// Reuse the shared terminal-status set (includes per-file scrape
		// 'success'/'error'), so a fully-failed scrape job (per-file 'error') is
		// NOT perpetually counted as active. A hand-maintained local set that
		// omitted 'success'/'error' left finished failed scrape jobs stuck in
		// "Active jobs: N" until WS reconnect.
		//
		// Fold in the latest message per job across ALL messages (aggregate +
		// per-file): a job that has emitted only aggregate 'pending'/'running'
		// frames carries no file_path, so it is absent from messagesByFile and
		// would otherwise be missed (it shows in Current Activity but is not
		// counted). messages are in arrival order, so the last entry per job_id
		// is the newest.
		const latestByJob = new Map<string, ProgressMessage>();
		for (const m of wsState.messages) {
			latestByJob.set(m.job_id, m);
		}

		let active = 0;
		for (const [jobId, latest] of latestByJob) {
			// Active if the latest message is non-terminal, OR any per-file row is
			// still in flight (defensive: a per-file 'pending' can coexist with a
			// recent non-terminal aggregate before the terminal frame lands).
			let hasActive = !isTerminalStatus(latest.status);
			if (!hasActive) {
				const files = wsState.messagesByFile[jobId];
				if (files) {
					hasActive = Object.values(files).some((status) => !isTerminalStatus(status.status));
				}
			}
			if (hasActive) active += 1;
		}

		return active;
	});

	function itemDelay(index: number): number {
		return Math.min(index * 30, 240);
	}

	function formatDate(dateStr: string): string {
		return formatDateTime(dateStr);
	}

	function operationLabel(operation: string): string {
		const labels: Record<string, string> = {
			scrape: m.home_op_scrape(),
			organize: m.home_op_organize(),
			download: m.home_op_download(),
			nfo: m.home_op_nfo()
		};
		return labels[operation] || operation;
	}

	function statusBadgeClass(status: string): string {
		switch (status) {
			case 'success':
				return 'bg-green-100 text-green-700';
			case 'failed':
				return 'bg-red-100 text-red-700';
			case 'reverted':
				return 'bg-yellow-100 text-yellow-700';
			default:
				return 'bg-muted text-muted-foreground';
		}
	}

	function truncateMiddle(value: string, maxLength = 52): string {
		if (!value || value.length <= maxLength) return value;
		const half = Math.floor((maxLength - 3) / 2);
		return `${value.slice(0, half)}...${value.slice(-half)}`;
	}

	function getHealthChecks() {
		return [
			{
				label: m.home_check_api(),
				ok: health?.status === 'ok',
				hint: health?.status === 'ok' ? m.home_check_api_ok() : m.home_check_api_bad(),
				actionLabel: m.common_retry(),
				action: refreshDashboard
			},
			{
				label: m.home_check_ws(),
				ok: wsState.connected,
				hint: wsState.skipped ? m.home_check_ws_skipped() : wsState.connected ? m.home_check_ws_ok() : m.home_check_ws_bad(),
				actionLabel: m.home_check_browse_jobs(),
				action: () => goto('/browse')
			},
			{
				label: m.home_check_scrapers(),
				ok: (health?.scrapers?.length ?? 0) > 0,
				hint:
					(health?.scrapers?.length ?? 0) > 0
						? m.home_check_scrapers_ok({ count: health?.scrapers?.length ?? 0 })
						: m.home_check_scrapers_bad(),
				actionLabel: m.home_check_open_settings(),
				action: () => goto('/settings')
			},
			{
				label: m.home_check_output(),
				ok: outputPath.trim().length > 0,
				hint: outputPath.trim().length > 0 ? m.home_check_output_ok() : m.home_check_output_bad(),
				actionLabel: m.home_check_set_browse(),
				action: () => goto('/browse')
			}
		];
	}

	async function openDocs() {
		if (browser) {
			// Same-origin docs: in dev the Vite proxy serves /docs, in prod the
			// backend serves them. Deriving from location avoids hardcoding a port
			// that breaks users on non-default server ports.
			window.open(`${location.origin}/docs`, '_blank', 'noopener,noreferrer');
			return;
		}
		await goto('/docs');
	}

	function refreshDashboard() {
		void queryClient.invalidateQueries();
	}
</script>

<div class="w-full px-4 py-8 lg:px-6">
	<div class="space-y-6">
		<!-- Top Row -->
		<div class="grid grid-cols-1 lg:grid-cols-3 gap-4">
			<div class="lg:col-span-2" in:fly|local={{ y: -12, duration: 240, easing: cubicOut }}>
				<Card class="relative overflow-hidden p-6 border-primary/30 bg-linear-to-br from-primary/10 via-card to-card">
					<div class="absolute -right-10 -top-10 h-40 w-40 rounded-full bg-primary/10 blur-2xl"></div>
					<div class="relative space-y-4">
						<div>
							<p class="text-sm font-medium text-primary">{m.home_dashboard()}</p>
							<h1 class="text-4xl font-bold tracking-tight">{m.home_title()}</h1>
							<p class="text-muted-foreground mt-2 max-w-2xl">
								{m.home_subtitle()}
							</p>
						</div>
						<div class="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-2">
							<Button onclick={() => goto('/browse')}>
								<FolderOpen class="h-4 w-4" />
								{m.home_start_scrape()}
							</Button>
							<Button variant="outline" onclick={() => goto('/history')}>
								<History class="h-4 w-4" />
								{m.home_recent_history()}
							</Button>
							<Button variant="outline" onclick={() => goto('/actresses')}>
								<Users class="h-4 w-4" />
								{m.home_manage_actresses()}
							</Button>
							<Button variant="outline" onclick={() => goto('/settings')}>
								<Settings class="h-4 w-4" />
								{m.nav_settings()}
							</Button>
						</div>
					</div>
				</Card>
			</div>

			<div in:fly|local={{ y: -8, duration: 260, easing: quintOut }}>
				<Card class="p-5 h-full">
					<div class="flex items-center justify-between mb-3">
						<h2 class="text-lg font-semibold">{m.home_current_activity()}</h2>
						<Button variant="ghost" size="sm" onclick={refreshDashboard} title={m.home_refresh_dashboard()}>
							<RefreshCw class="h-4 w-4 {refreshing ? 'animate-spin' : ''}" />
						</Button>
					</div>

					{#if latestActivity}
						<div class="space-y-2">
							<div class="flex items-center gap-2 text-sm">
								<Activity class="h-4 w-4 text-primary" />
								<span class="font-medium">{m.home_job_label({ id: latestActivity.job_id.slice(0, 8) })}</span>
							</div>
							<p class="text-sm text-muted-foreground line-clamp-2">{latestActivity.message_code ? translateProgressMessage(latestActivity.message_code, latestActivity.message_args ?? null, latestActivity.message) : latestActivity.message}</p>
							<div class="h-2 rounded-full bg-muted overflow-hidden">
								<div class="h-full bg-primary transition-all duration-300" style="width: {latestActivityProgressPercent}%"></div>
							</div>
							<div class="flex items-center justify-between text-xs text-muted-foreground">
								<span>{m.home_status({ status: latestActivity.status })}</span>
								<span>{latestActivityProgressPercent.toFixed(0)}%</span>
							</div>
							<div class="flex gap-2 pt-1">
<Button size="sm" variant="outline" onclick={() => goto('/jobs')}>
								{m.home_open_jobs()}
							</Button>
								<Button size="sm" variant="outline" onclick={() => goto('/history')}>
									{m.home_view_history()}
								</Button>
							</div>
						</div>
					{:else}
						<div class="text-sm text-muted-foreground space-y-2">
							<p>{m.home_no_activity()}</p>
							<Button size="sm" onclick={() => goto('/browse')}>
								<ArrowRight class="h-4 w-4" />
								{m.home_go_browse()}
							</Button>
						</div>
					{/if}

					<div class="mt-4 pt-4 border-t text-xs text-muted-foreground flex items-center justify-between">
						<span>{m.home_active_jobs({ count: activeJobCount })}</span>
						<span>{wsState.connected ? m.home_ws_connected() : wsState.skipped ? m.home_ws_na_desktop() : m.home_ws_disconnected()}</span>
					</div>
				</Card>
			</div>
		</div>

		{#if dashboardError}
			<div in:fade|local={{ duration: 150 }}>
				<Card class="p-4 bg-destructive/10 border-destructive text-destructive">
					<div class="flex items-center gap-2">
						<TriangleAlert class="h-5 w-5" />
						<span>{dashboardError}</span>
					</div>
				</Card>
			</div>
		{/if}

		<!-- Metrics -->
		<div class="grid grid-cols-2 lg:grid-cols-4 gap-4">
			<div in:fly|local={{ y: 8, duration: 200, easing: quintOut }}>
				<Card class="p-4">
					<p class="text-sm text-muted-foreground">{m.home_total_operations()}</p>
					<p class="text-3xl font-bold mt-1">{stats?.total ?? '-'}</p>
				</Card>
			</div>
			<div in:fly|local={{ y: 8, duration: 220, easing: quintOut }}>
				<Card class="p-4">
					<p class="text-sm text-muted-foreground">{m.home_success_rate()}</p>
					<p class="text-3xl font-bold mt-1 text-green-600">{sevenDayMetrics.successRate}%</p>
				</Card>
			</div>
			<div in:fly|local={{ y: 8, duration: 240, easing: quintOut }}>
				<Card class="p-4">
					<p class="text-sm text-muted-foreground">{m.home_failures()}</p>
					<p class="text-3xl font-bold mt-1 text-red-600">{sevenDayMetrics.failed}</p>
				</Card>
			</div>
			<div in:fly|local={{ y: 8, duration: 260, easing: quintOut }}>
				<Card class="p-4">
					<p class="text-sm text-muted-foreground">{m.home_actresses_in_db()}</p>
					<p class="text-3xl font-bold mt-1">{actressTotal ?? '-'}</p>
				</Card>
			</div>
		</div>

		<!-- Main Grid -->
		<div class="grid grid-cols-1 lg:grid-cols-3 gap-4">
			<div class="lg:col-span-2" in:scale|local={{ start: 0.98, duration: 200, easing: quintOut }}>
				<Card class="p-5">
					<div class="flex items-center justify-between mb-3">
						<h2 class="text-xl font-semibold">{m.home_recent_runs()}</h2>
						<div class="text-sm text-muted-foreground">{m.home_recent_records({ count: recentRunCount })}</div>
					</div>

					{#if loading}
						<div class="text-sm text-muted-foreground py-10 text-center">{m.home_loading_recent()}</div>
					{:else if recentRuns.length === 0}
						<div class="text-sm text-muted-foreground py-10 text-center">{m.home_no_operations()}</div>
					{:else}
						{#key recentRenderKey}
							<div class="space-y-2" in:fade|local={{ duration: 150 }}>
								{#each recentRuns as run, index (`${run.id}-${recentRenderKey}`)}
									<div animate:flip={{ duration: 220, easing: quintOut }} in:fly|local={{ y: 8, duration: 180, delay: itemDelay(index), easing: quintOut }}>
										<div class="rounded-md border p-3 hover:bg-accent/40 transition-colors">
											<div class="flex flex-wrap items-center justify-between gap-2">
												<div class="flex items-center gap-2 min-w-0">
													<span class="font-medium">{operationLabel(run.operation)}</span>
													<span class="px-2 py-0.5 text-xs rounded {statusBadgeClass(run.status)}">{run.status}</span>
													{#if run.movie_id}
														<span class="text-xs text-muted-foreground truncate max-w-44">{run.movie_id}</span>
													{/if}
												</div>
												<div class="text-xs text-muted-foreground">{formatDate(run.created_at)}</div>
											</div>
											{#if run.error_message}
												<p class="text-xs text-red-600 mt-1 line-clamp-1">{run.error_message}</p>
											{/if}
										</div>
									</div>
								{/each}
							</div>
						{/key}
					{/if}

					<div class="pt-3 mt-3 border-t flex justify-end">
						<Button variant="outline" onclick={() => goto('/history')}>
							<History class="h-4 w-4" />
							{m.home_open_full_history()}
						</Button>
					</div>
				</Card>
			</div>

			<div class="space-y-4" in:fade|local={{ duration: 200 }}>
				<Card class="p-5">
					<h2 class="text-lg font-semibold mb-3">{m.home_setup_health()}</h2>
					<div class="space-y-3">
						{#each getHealthChecks() as check}
							<div class="rounded-md border p-3">
								<div class="flex items-start justify-between gap-2">
									<div class="min-w-0">
										<div class="flex items-center gap-2">
											{#if check.ok}
												<CheckCircle2 class="h-4 w-4 text-green-600" />
											{:else}
												<CircleX class="h-4 w-4 text-red-600" />
											{/if}
											<p class="font-medium text-sm">{check.label}</p>
										</div>
										<p class="text-xs text-muted-foreground mt-1">{check.hint}</p>
									</div>
									{#if !check.ok}
										<Button size="sm" variant="outline" onclick={check.action}>{check.actionLabel}</Button>
									{/if}
								</div>
							</div>
						{/each}
					</div>
				</Card>

				<Card class="p-5">
					<h2 class="text-lg font-semibold mb-3">{m.home_path_shortcuts()}</h2>
					<div class="space-y-2 text-sm">
						<div class="rounded-md border p-2">
							<p class="text-xs text-muted-foreground">{m.home_working_directory()}</p>
							<p class="font-medium" title={currentWorkingDirectory}>{truncateMiddle(currentWorkingDirectory)}</p>
						</div>
						<div class="rounded-md border p-2">
							<p class="text-xs text-muted-foreground">{m.home_input_path()}</p>
							<p class="font-medium" title={inputPath}>{truncateMiddle(inputPath)}</p>
						</div>
						<div class="rounded-md border p-2">
							<p class="text-xs text-muted-foreground">{m.home_output_path()}</p>
							<p class="font-medium" title={outputPath}>{truncateMiddle(outputPath)}</p>
						</div>
					</div>
					<div class="grid grid-cols-2 gap-2 mt-3">
						<Button size="sm" variant="outline" onclick={() => goto('/browse')}>
							<Link2 class="h-4 w-4" />
							{m.home_open_browse()}
						</Button>
						<Button size="sm" variant="outline" onclick={openDocs}>
							<BookOpen class="h-4 w-4" />
							{m.home_api_docs()}
						</Button>
					</div>
				</Card>
			</div>
		</div>

		<div class="flex items-center justify-between text-xs text-muted-foreground px-1" in:fade|local={{ duration: 180 }}>
			<div class="flex flex-wrap items-center gap-2">
				<Clock3 class="h-3.5 w-3.5" />
				<span>{m.home_ws_messages({ count: wsState.messages.length })}</span>
				<span>•</span>
				<span>{m.home_version({ version: releaseVersion })}</span>
				<span>•</span>
				<a
					href={GITHUB_REPO_URL}
					target="_blank"
					rel="noopener noreferrer"
					class="inline-flex items-center gap-1 hover:text-foreground transition-colors"
				>
					<Github class="h-3.5 w-3.5" />
					<span>{m.nav_github()}</span>
				</a>
			</div>
			<div>
				{refreshing ? m.home_refreshing() : m.home_ready()}
			</div>
		</div>
	</div>
</div>
