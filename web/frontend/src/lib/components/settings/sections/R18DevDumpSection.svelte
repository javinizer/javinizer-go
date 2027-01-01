<script lang="ts">
	import * as m from '$lib/paraglide/messages';
	import { formatNumber, formatDateTime } from '$lib/i18n/format';
	import { formatBytes, getErrorMessage } from '$lib/utils';
	import { isDesktopApp } from '$lib/utils/desktop';
	import SettingsSection from '$lib/components/settings/SettingsSection.svelte';
	import Modal from '$lib/components/ui/Modal.svelte';
	import { apiClient as api } from '$lib/api/client';
	import { websocketStore } from '$lib/stores/websocket';
	import type { DumpSearchResult, DumpStatus, LatestDump, R18DevDumpConfig } from '$lib/api/types';
	import { Download, RefreshCw, Search, CheckCircle, AlertCircle, Database, Trash2, Upload } from 'lucide-svelte';

	interface Props {
		dump?: R18DevDumpConfig;
		inputClass?: string;
		selectClass?: string;
	}
	let { dump, inputClass, selectClass }: Props = $props();

	let status: DumpStatus | null = $state(null);
	let latest: LatestDump | null = $state(null);
	let loading = $state(false);
	let downloading = $state(false);
	let downloadError = $state('');
	let searchQuery = $state('');
	let searchResult: DumpSearchResult | null = $state(null);
	let searchError = $state('');
	let error = $state('');
	let dumpEnabled = $state(true);
	let polling = $state(false);
	let clearing = $state(false);
	let showClearConfirm = $state(false);
	let fileInput = $state<HTMLInputElement | null>(null);
	let statusRequestVersion = 0;
	let dumpOperationVersion = 0;
	let disposed = false;

	let wsState = $state<{ messages: { job_id: string; progress: number; message: string; status: string; error?: string }[] }>({ messages: [] });
	$effect(() => websocketStore.subscribe((s) => {
		wsState.messages = s.messages.filter((msg) => msg.job_id === 'r18dev-dump-download');
	}));

	const downloadProgress = $derived(wsState.messages.at(-1) ?? null);
	const isIndeterminate = $derived(!downloadProgress || downloadProgress.progress <= 0 || downloadProgress.message !== 'downloading');
	const barWidth = $derived(isIndeterminate ? 0 : (downloadProgress?.progress ?? 0));
	const btnBase = 'inline-flex items-center gap-2 text-sm font-medium rounded-md disabled:opacity-50 disabled:cursor-not-allowed';
	const btnPrimary = `${btnBase} bg-primary text-primary-foreground hover:bg-primary/90`;
	const btnOutline = `${btnBase} border border-input bg-background hover:bg-accent`;

	const formatDumpError = (s: DumpStatus, fallback?: string) => {
		const text = fallback || s.last_error || '';
		return text && s.last_error_kind ? `[${s.last_error_kind}] ${text}` : text;
	};

	const stopPolling = () => { downloading = false; polling = false; };

	async function fetchStatus(restoreCompletedError = false) {
		const requestVersion = ++statusRequestVersion;
		const operationVersion = dumpOperationVersion;
		loading = true;
		error = '';
		try {
			const nextStatus = await api.r18dev.getDumpStatus();
			if (requestVersion !== statusRequestVersion || operationVersion !== dumpOperationVersion) return;
			status = nextStatus;
			dumpEnabled = nextStatus.enabled;
			if (restoreCompletedError && !downloading && !polling) {
				downloadError = !nextStatus.running && nextStatus.last_error ? formatDumpError(nextStatus) : '';
			}
			if (nextStatus.running && !downloading && !polling) {
				downloadError = '';
				downloading = true;
				void pollDownloadProgress();
			}
			return nextStatus;
		} catch (e) {
			if (requestVersion === statusRequestVersion && operationVersion === dumpOperationVersion) {
				error = getErrorMessage(e, m.settings_r18dev_fetch_status_failed());
			}
		} finally {
			if (requestVersion === statusRequestVersion) loading = false;
		}
	}

	// Runs when the download button appears, so r18.dev is only contacted when the size is shown. Without a size the button has no number.
	function loadLatest(_node: HTMLElement) {
		if (latest) return;
		api.r18dev.getLatestDump().then((v) => { latest = v; }, () => {});
	}

	async function startDumpOp(action: () => Promise<unknown>, fallbackErr: () => string) {
		dumpOperationVersion++;
		downloading = true;
		downloadError = '';
		websocketStore.clearMessages('r18dev-dump-download');
		try {
			if ((await action()) === false) {
				downloading = false;
				return;
			}
			await pollDownloadProgress();
		} catch (e) {
			downloadError = getErrorMessage(e, fallbackErr());
			downloading = false;
		}
	}

	const download = (updateOnly = false) =>
		startDumpOp(() => api.r18dev.downloadDump(updateOnly), m.settings_r18dev_download_failed_generic);

	function upload() {
		if (isDesktopApp()) void startDumpOp(() => api.r18dev.uploadDumpFromDesktop(), m.settings_r18dev_upload_failed);
		else fileInput?.click();
	}

	function chooseFile(event: Event) {
		const input = event.currentTarget as HTMLInputElement;
		const file = input.files?.[0];
		input.value = '';
		if (file) void startDumpOp(() => api.r18dev.uploadDump(file), m.settings_r18dev_upload_failed);
	}

	async function pollDownloadProgress() {
		if (disposed) return;
		polling = true;
		let ignoredTerminalFrame = status?.running ? downloadProgress : null;
		while (polling) {
			await new Promise((r) => setTimeout(r, 3000));
			if (!polling) return;
			const terminalFrame = downloadProgress;
			if (terminalFrame && terminalFrame !== ignoredTerminalFrame) {
				const wsStatus = terminalFrame.message || terminalFrame.status;
				if (wsStatus === 'done' || wsStatus === 'error') {
					const refreshedStatus = await fetchStatus();
					if (!polling || !refreshedStatus) continue;
					if (refreshedStatus.running) {
						ignoredTerminalFrame = terminalFrame;
						continue;
					}
					stopPolling();
					if (refreshedStatus.last_error || wsStatus === 'error') {
						downloadError = formatDumpError(
							refreshedStatus,
							terminalFrame.error || refreshedStatus.last_error || m.settings_r18dev_download_failed_msg(),
						);
					}
					return;
				}
			}
			try {
				const requestVersion = ++statusRequestVersion;
				const operationVersion = dumpOperationVersion;
				const s = await api.r18dev.getDumpStatus();
				if (requestVersion !== statusRequestVersion || operationVersion !== dumpOperationVersion) continue;
				status = s;
				loading = false;
				if (!s.running) {
					if (s.last_error) downloadError = formatDumpError(s);
					stopPolling();
					return;
				}
			} catch {}
		}
		stopPolling();
	}

	async function search() {
		const q = searchQuery.trim();
		if (!q) return;
		searchError = '';
		searchResult = null;
		try {
			searchResult = await api.r18dev.searchDump(q);
		} catch (e) {
			searchError = getErrorMessage(e, m.settings_r18dev_search_failed());
		}
	}

	async function clearDump() {
		dumpOperationVersion++;
		clearing = true;
		downloadError = '';
		try {
			await api.r18dev.clearDump();
			await fetchStatus();
		} catch (e) {
			downloadError = getErrorMessage(e, m.settings_r18dev_clear_failed());
		} finally {
			clearing = false;
			showClearConfirm = false;
		}
	}

	async function toggleDumpEnabled() {
		dumpOperationVersion++;
		dumpEnabled = !dumpEnabled;
		if (dump) dump.enabled = dumpEnabled;
		try {
			const cfg = await api.config.getConfig();
			const meta = (cfg as any).metadata || {};
			meta.r18dev_dump = { ...(meta.r18dev_dump || {}), enabled: dumpEnabled };
			(cfg as any).metadata = meta;
			await api.updateConfig(cfg);
			await fetchStatus();
		} catch (e) {
			dumpEnabled = !dumpEnabled;
			if (dump) dump.enabled = dumpEnabled;
			downloadError = getErrorMessage(e, m.settings_r18dev_update_config_failed());
		}
	}

	function progressPhase(): string {
		if (!downloadProgress) return downloading ? m.common_starting() : '';
		const msg = downloadProgress.message || downloadProgress.status;
		const phases: Record<string, () => string> = {
			downloading: m.settings_r18dev_phase_downloading,
			importing: m.settings_r18dev_phase_importing,
			done: m.settings_r18dev_phase_complete,
			error: m.settings_r18dev_phase_failed,
		};
		return phases[msg]?.() ?? msg;
	}

	$effect(() => {
		void fetchStatus(true);
		return () => { disposed = true; statusRequestVersion++; polling = false; };
	});
</script>

{#snippet downloadProgressBar()}
	<div class="space-y-2">
		<div class="flex items-center gap-2 text-sm text-muted-foreground">
			<RefreshCw class="h-4 w-4 animate-spin"></RefreshCw>
			{progressPhase()}
		</div>
		<div class="w-full bg-muted rounded-full h-2 overflow-hidden">
			<div
				class="bg-primary h-full rounded-full transition-[width] duration-300 ease-out {isIndeterminate ? 'r18dev-progress-indeterminate' : ''}"
				style={isIndeterminate ? '' : `width: ${barWidth}%`}
			></div>
		</div>
		{#if !isIndeterminate && downloadProgress}
			<div class="text-xs text-muted-foreground text-right">{Math.round(downloadProgress.progress)}%</div>
		{/if}
	</div>
{/snippet}

<input type="file" accept=".db,.gz" class="hidden" bind:this={fileInput} onchange={chooseFile} aria-hidden="true" tabindex="-1" />

<SettingsSection title={m.settings_r18dev_title()} description={m.settings_r18dev_desc()} defaultExpanded={false}>
	<div class="flex items-center justify-between mb-4">
		<div>
			<label class="text-sm font-medium" for="dump-enabled">{m.settings_r18dev_use_label()}</label>
			<p class="text-xs text-muted-foreground mt-1">{m.settings_r18dev_use_desc()}</p>
		</div>
		<button
			id="dump-enabled"
			type="button"
			role="switch"
			aria-checked={dumpEnabled}
			aria-label={m.settings_r18dev_use_label()}
			class="relative inline-flex h-6 w-11 items-center rounded-full transition-colors {dumpEnabled ? 'bg-primary' : 'bg-muted'}"
			onclick={toggleDumpEnabled}
		>
			<span class="inline-block h-4 w-4 transform rounded-full bg-white transition-transform {dumpEnabled ? 'translate-x-6' : 'translate-x-1'}"></span>
		</button>
	</div>

	{#if dump}
		<div class="grid gap-4 mb-4 sm:grid-cols-2">
			<label class="text-sm font-medium">
				{m.settings_r18dev_lookup_strategy()}
				<select
					class={selectClass}
					value={dump.lookup_strategy || 'balanced'}
					onchange={(event) => { dump.lookup_strategy = event.currentTarget.value === 'legacy' ? 'legacy' : 'balanced'; }}
				>
					<option value="balanced">{m.settings_r18dev_balanced()}</option>
					<option value="legacy">{m.settings_r18dev_legacy()}</option>
				</select>
			</label>
			<label class="text-sm font-medium">
				{m.settings_r18dev_max_age_days()}
				<input
					class={inputClass}
					type="number"
					min="0"
					step="1"
					value={dump.max_age_days ?? 0}
					onchange={({ currentTarget }) => {
						if (currentTarget.validity.valid) dump.max_age_days = currentTarget.valueAsNumber || 0;
						currentTarget.value = String(dump.max_age_days ?? 0);
					}}
				/>
			</label>
		</div>
	{/if}

	{#if loading}
		<div class="flex items-center gap-2 text-sm text-muted-foreground py-4">
			<RefreshCw class="h-4 w-4 animate-spin"></RefreshCw>{m.settings_r18dev_loading()}
		</div>
	{:else if error || (!status && downloadError)}
		<div class="flex items-center gap-2 text-sm text-destructive py-4">
			<AlertCircle class="h-4 w-4"></AlertCircle>{error || downloadError}
		</div>
	{:else if status}
		<div class="space-y-4">
			{#if status.present}
				<div class="flex items-center gap-2 text-sm text-green-600 dark:text-green-400">
					<CheckCircle class="h-4 w-4"></CheckCircle>{m.settings_r18dev_present()}
				</div>
				{#if !status.enabled}
					<div class="flex items-center gap-2 text-sm text-amber-600 dark:text-amber-400">
						<AlertCircle class="h-4 w-4"></AlertCircle>{m.settings_r18dev_disabled_warn()}
					</div>
				{/if}
				<dl class="grid grid-cols-2 gap-2 text-sm">
					{#each [
						{ label: m.settings_r18dev_rows(), value: status.row_count ? formatNumber(status.row_count) : '—' },
						{ label: m.common_size(), value: status.size_bytes ? formatBytes(status.size_bytes) : '—' },
						{ label: m.settings_r18dev_source_date(), value: status.source_date || '—' },
						{ label: m.settings_r18dev_imported_at(), value: status.imported_at ? formatDateTime(status.imported_at) : '—' },
					] as row}
						<div><dt class="text-muted-foreground">{row.label}</dt><dd class="font-medium">{row.value}</dd></div>
					{/each}
				</dl>
			{:else}
				<div class="flex items-center gap-2 text-sm text-muted-foreground">
					<Database class="h-4 w-4"></Database>{m.settings_r18dev_absent()}
				</div>
			{/if}

			{#if downloadError}
				<div class="flex items-center gap-2 text-sm text-destructive">
					<AlertCircle class="h-4 w-4"></AlertCircle>{downloadError}
				</div>
			{/if}

			{#if downloading}
				{@render downloadProgressBar()}
			{:else if status.present}
				<div class="flex gap-2 pt-2">
					<button type="button" class="{btnPrimary} px-3 py-2" onclick={() => download(true)} disabled={downloading}>
						<RefreshCw class="h-4 w-4"></RefreshCw>{m.common_check_updates()}
					</button>
					<button type="button" class="{btnOutline} px-3 py-2" onclick={upload} disabled={downloading || clearing}>
						<Upload class="h-4 w-4"></Upload>{m.settings_r18dev_upload_dump()}
					</button>
					<button type="button" class="{btnOutline} px-3 py-2" onclick={() => fetchStatus(true)}>
						<RefreshCw class="h-4 w-4"></RefreshCw>{m.common_refresh()}
					</button>
					<button type="button" class="{btnBase} px-3 py-2 border border-destructive/50 text-destructive hover:bg-destructive/10" onclick={() => (showClearConfirm = true)} disabled={downloading || clearing}>
						<Trash2 class="h-4 w-4 {clearing ? 'animate-spin' : ''}"></Trash2>
						{clearing ? m.common_clearing() : m.settings_r18dev_clear_dump()}
					</button>
				</div>
			{:else}
				<div class="flex gap-2" use:loadLatest>
					<button type="button" class="{btnPrimary} px-4 py-2" onclick={() => download(false)} disabled={downloading}>
						<Download class="h-4 w-4"></Download>{latest ? m.settings_r18dev_download_dump_size({ size: formatBytes(latest.download_bytes, 0) }) : m.settings_r18dev_download_dump()}
					</button>
					<button type="button" class="{btnOutline} px-4 py-2" onclick={upload} disabled={downloading}>
						<Upload class="h-4 w-4"></Upload>{m.settings_r18dev_upload_dump()}
					</button>
				</div>
				{#if latest}
					<p class="text-xs text-muted-foreground">{m.settings_r18dev_installed_size({ size: formatBytes(latest.estimated_installed_bytes, 1) })}</p>
				{/if}
			{/if}
		</div>

		{#if status.present}
			<div class="border-t border-border mt-4 pt-4">
				<h4 class="text-sm font-medium mb-2">{m.settings_r18dev_search_heading()}</h4>
				<div class="flex gap-2">
					<input
						type="text"
						bind:value={searchQuery}
						placeholder={m.settings_r18dev_search_placeholder()}
						class="flex-1 px-3 py-2 text-sm rounded-md border border-input bg-background"
						onkeydown={(e) => e.key === 'Enter' && search()}
					/>
					<button type="button" class="inline-flex items-center gap-1 px-3 py-2 text-sm font-medium rounded-md border border-input bg-background hover:bg-accent" onclick={search}>
						<Search class="h-4 w-4"></Search>{m.common_search()}
					</button>
				</div>
				{#if searchResult}
					<div class="mt-2 p-2 rounded-md bg-muted text-sm">
						{#if searchResult.state === 'no_dvd_id'}
							<span class="text-muted-foreground">{m.settings_r18dev_search_no_dvd_id()}</span>
							{#if searchResult.matches?.length}
								<ul class="mt-1 space-y-0.5">
									{#each searchResult.matches as match (match.content_id)}
										<li>
											<span class="font-mono">{match.content_id}</span>
											<span class="text-muted-foreground">{match.release_date}{match.release_date && match.service_code ? ' · ' : ''}{match.service_code}</span>
										</li>
									{/each}
								</ul>
							{/if}
						{:else if searchResult.content_id}
							<span class="text-muted-foreground">{m.settings_r18dev_search_content_id()}</span><span class="font-mono">{searchResult.content_id}</span>
						{:else if searchResult.dvd_id}
							<span class="text-muted-foreground">{m.settings_r18dev_search_dvd_id()}</span><span class="font-mono">{searchResult.dvd_id}</span>
						{:else}
							<span class="text-muted-foreground">{m.settings_r18dev_search_no_match()}</span>
						{/if}
					</div>
				{/if}
				{#if searchError}<div class="mt-2 text-sm text-destructive">{searchError}</div>{/if}
			</div>
		{/if}
	{:else}
		<p class="text-sm text-muted-foreground">{m.settings_r18dev_unable_load()}</p>
	{/if}

	<Modal show={showClearConfirm} onClose={() => { if (!clearing) showClearConfirm = false; }} maxWidthClass="max-w-sm" ariaLabelledBy="r18dev-clear-confirm-title" closeOnEscape={true} canCloseEscape={() => !clearing}>
		<div class="bg-card border border-border rounded-lg p-6">
			<h3 id="r18dev-clear-confirm-title" class="text-lg font-semibold mb-2">{m.settings_r18dev_clear_confirm_title()}</h3>
			<p class="text-sm text-muted-foreground mb-4">{m.settings_r18dev_clear_confirm_desc()}</p>
			<div class="flex justify-end gap-2">
				<button type="button" class="{btnOutline} px-3 py-2" onclick={() => (showClearConfirm = false)} disabled={clearing}>{m.common_cancel()}</button>
				<button type="button" class="{btnBase} px-3 py-2 bg-destructive text-destructive-foreground hover:bg-destructive/90" onclick={clearDump} disabled={clearing}>
					{#if clearing}<RefreshCw class="h-4 w-4 animate-spin"></RefreshCw>{:else}<Trash2 class="h-4 w-4"></Trash2>{/if}
					{clearing ? m.common_clearing() : m.settings_r18dev_clear_dump()}
				</button>
			</div>
		</div>
	</Modal>
</SettingsSection>

<style>
	.r18dev-progress-indeterminate {
		position: relative;
		width: 40%;
		animation: r18dev-indeterminate-slide 1.4s ease-in-out infinite;
	}
	@keyframes r18dev-indeterminate-slide {
		0% { transform: translateX(-100%); }
		100% { transform: translateX(250%); }
	}
</style>
