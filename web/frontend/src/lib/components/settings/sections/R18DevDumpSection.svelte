<script lang="ts">
	import * as m from '$lib/paraglide/messages';
	import { formatNumber, formatDateTime } from '$lib/i18n/format';
	import { formatBytes, getErrorMessage } from '$lib/utils';
	import SettingsSection from '$lib/components/settings/SettingsSection.svelte';
	import Modal from '$lib/components/ui/Modal.svelte';
	import { apiClient as api } from '$lib/api/client';
	import { websocketStore } from '$lib/stores/websocket';
	import type { DumpSearchResult, DumpStatus, R18DevDumpConfig } from '$lib/api/types';
	import { Download, RefreshCw, Search, CheckCircle, AlertCircle, Database, Trash2, Upload } from 'lucide-svelte';

	interface Props {
		dump?: R18DevDumpConfig;
		inputClass?: string;
		selectClass?: string;
	}
	let { dump, inputClass, selectClass }: Props = $props();

	let status: DumpStatus | null = $state(null);
	let loading = $state(false);
	let downloading = $state(false);
	let downloadError = $state('');
	let searchQuery = $state('');
	let searchResult: DumpSearchResult | null = $state(null);
	let searchError = $state('');
	let error = $state('');
	let dumpEnabled = $state(true);
	// Request ownership only; keep these counters outside Svelte reactivity.
	let statusRequestVersion = 0;
	let dumpOperationVersion = 0;
	let disposed = false;

	// Subscribe to WebSocket messages for dump download progress.
	let wsState = $state<{ messages: { job_id: string; progress: number; message: string; status: string; error?: string }[] }>({
		messages: [],
	});
	$effect(() => {
		const unsub = websocketStore.subscribe((s) => {
			wsState.messages = s.messages.filter((m) => m.job_id === 'r18dev-dump-download');
		});
		return unsub;
	});

	let downloadProgress = $derived(
		wsState.messages.length > 0 ? wsState.messages[wsState.messages.length - 1] : null,
	);

	async function fetchStatus(restoreCompletedError = false) {
		const requestVersion = ++statusRequestVersion;
		const operationVersion = dumpOperationVersion;
		loading = true;
		error = '';
		try {
			const nextStatus = await api.r18dev.getDumpStatus();
			if (requestVersion !== statusRequestVersion || operationVersion !== dumpOperationVersion) return;
			status = nextStatus;
			dumpEnabled = status.enabled;
			// Recover a job that finished while Settings was closed. Internal
			// refreshes after Clear or a WS terminal frame keep their own result.
			if (restoreCompletedError && !downloading && !polling) {
				downloadError = !status.running && status.last_error
					? status.last_error_kind
						? `[${status.last_error_kind}] ${status.last_error}`
						: status.last_error
					: '';
			}
			// Resume tracking an in-flight job: if the settings page was opened
			// or refreshed while a dump download/update is already running on the
			// backend, enter the progress/polling state so the UI follows the job
			// instead of showing stale Download/Clear controls.
			if (status.running && !downloading && !polling) {
				downloadError = '';
				downloading = true;
				pollDownloadProgress();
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

	async function download(updateOnly = false) {
		dumpOperationVersion++;
		downloading = true;
		downloadError = '';
		websocketStore.clearMessages('r18dev-dump-download');
		try {
			await api.r18dev.downloadDump(updateOnly);
			// The download runs in a background goroutine after 202 is returned.
			// Poll status to show progress until the dump appears or an error occurs.
			await pollDownloadProgress();
		} catch (e) {
			downloadError = getErrorMessage(e, m.settings_r18dev_download_failed_generic());
			downloading = false;
		}
	}

	let polling = $state(false);
	let fileInput = $state<HTMLInputElement | null>(null);

	// upload shares the download progress plumbing: after the 202 staging
	// response the same WS phases (downloading → importing → done/error) and
	// status polling apply.
	async function upload(file: File) {
		dumpOperationVersion++;
		downloadError = '';
		downloading = true;
		websocketStore.clearMessages('r18dev-dump-download');
		try {
			await api.r18dev.uploadDump(file);
			await pollDownloadProgress();
		} catch (e) {
			downloadError = getErrorMessage(e, m.settings_r18dev_upload_failed());
			downloading = false;
		}
	}

	function chooseFile(event: Event) {
		const input = event.currentTarget as HTMLInputElement;
		const file = input.files?.[0];
		input.value = ''; // allow re-picking the same file
		if (file) upload(file);
	}

	async function pollDownloadProgress() {
		// An upload/download acknowledgement may arrive after teardown.
		if (disposed) return;
		polling = true;
		// Record the pre-download state to detect completion as a fallback
		// for when the WebSocket terminal frame is missed.
		const wasPresent = status?.present ?? false;
		const prevImportedAt = status?.imported_at ?? '';
		const prevSourceDate = status?.source_date ?? '';
		// Codex #273: uploads/downloads have no server-side wall-clock cap, so
		// a fixed UI deadline would sit silent mid-import on slow storage.
		// Poll until the server stops reporting the job running (every exit
		// path below is completion-based; component unmount stops via polling
		// being cleared).
		const pollIntervalMs = 3000;
		// A frame already retained when status resumes a running job is stale,
		// even if that job finishes before the first poll.
		let ignoredTerminalFrame = status?.running ? downloadProgress : null;
		for (;;) {
			if (!polling) return; // stopped by component unmount
			await new Promise((r) => setTimeout(r, pollIntervalMs));
			if (!polling) return;
			// Check WebSocket terminal state first.
			const terminalFrame = downloadProgress;
			if (terminalFrame && terminalFrame !== ignoredTerminalFrame) {
				const wsStatus = terminalFrame.message || terminalFrame.status;
				if (wsStatus === 'done' || wsStatus === 'error') {
					const refreshedStatus = await fetchStatus();
					if (!polling || !refreshedStatus) continue;
					// Every job shares one WS ID. A retained terminal frame cannot
					// finish a newer job, including after its next status refresh.
					if (refreshedStatus.running) {
						ignoredTerminalFrame = terminalFrame;
						continue;
					}
					downloading = false;
					polling = false;
					if (refreshedStatus.last_error || wsStatus === 'error') {
						// Render the server's real error (upload failures, download
						// stalls); fall back to the generic string only when absent.
						const kind = refreshedStatus.last_error_kind;
						const text =
							terminalFrame.error ||
							refreshedStatus.last_error ||
							m.settings_r18dev_download_failed_msg();
						downloadError = kind ? `[${kind}] ${text}` : text;
					}
					return;
				}
			}
			// Also refresh status for UI updates (progress bar, etc).
			try {
				const requestVersion = ++statusRequestVersion;
				const operationVersion = dumpOperationVersion;
				const s = await api.r18dev.getDumpStatus();
				if (requestVersion !== statusRequestVersion || operationVersion !== dumpOperationVersion) continue;
				status = s;
				loading = false;
				if (s.running) continue;
				// Fallback: if the dump was absent before and is now present,
				// the download completed (WS frame may have been missed).
				// Failure wins over presence: a renamed-but-not-reloaded
				// upload reports present:true with a nonempty last_error.
				if (!s.running && s.last_error) {
					downloadError = s.last_error_kind
						? `[${s.last_error_kind}] ${s.last_error}`
						: s.last_error;
					downloading = false;
					polling = false;
					return;
				}
				if (!wasPresent && s.present) {
					downloading = false;
					polling = false;
					return;
				}
				// Fallback for unchanged updates and missed WS 'done' frames:
				// the backend exposes a `running` flag and a `last_error` field.
				// Once the job is no longer running, distinguish success from
				// failure: a non-empty last_error means the download failed;
				// an empty/absent last_error means it succeeded (the goroutine
				// always sets last_error on completion). This covers the
				// unchanged case where neither imported_at nor source_date
				// changes and the WebSocket terminal frame was missed.
			if (!s.running) {
					if (s.last_error) {
						downloadError = s.last_error_kind
							? `[${s.last_error_kind}] ${s.last_error}`
							: s.last_error;
					}
					downloading = false;
					polling = false;
					return;
				}
			// Fallback for updates: if the dump was already present, detect
				// completion by a changed imported_at timestamp OR a changed
				// source_date (the backend updates it on successful import).
				// If neither changed (unchanged update), check if the WS
				// terminal frame was received — now the backend sends 'done'
				// AFTER clearing running, so /status returns present:true,
				// running:false. We can detect this by checking if status
				// shows present AND the WS says done.
				if (wasPresent && s.imported_at && s.imported_at !== prevImportedAt) {
					downloading = false;
					polling = false;
					return;
				}
				if (wasPresent && s.source_date && s.source_date !== prevSourceDate) {
					downloading = false;
					polling = false;
					return;
				}
				// Last-resort fallback for unchanged updates: if the WS
				// terminal frame says 'done', the update completed.
				if (wasPresent && downloadProgress) {
					const wsStatus = downloadProgress.message || downloadProgress.status;
					if (wsStatus === 'done') {
						downloading = false;
						polling = false;
						return;
					}
				}
			} catch {
				// Auth error or network error — keep polling.
			}
		}
		downloading = false;
		polling = false;
	}

	async function search() {
		if (!searchQuery.trim()) return;
		searchError = '';
		searchResult = null;
		try {
			searchResult = await api.r18dev.searchDump(searchQuery.trim());
		} catch (e) {
			searchError = getErrorMessage(e, m.settings_r18dev_search_failed());
		}
	}

	let clearing = $state(false);
	let showClearConfirm = $state(false);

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
			// Revert on error
			dumpEnabled = !dumpEnabled;
			if (dump) dump.enabled = dumpEnabled;
			downloadError = getErrorMessage(e, m.settings_r18dev_update_config_failed());
		}
	}

	function progressPhase(): string {
		if (!downloadProgress) return downloading ? m.settings_r18dev_phase_starting() : '';
		const msg = downloadProgress.message || downloadProgress.status;
		if (msg === 'downloading') return m.settings_r18dev_phase_downloading();
		if (msg === 'importing') return m.settings_r18dev_phase_importing();
		if (msg === 'done') return m.settings_r18dev_phase_complete();
		if (msg === 'error') return m.settings_r18dev_phase_failed();
		return msg;
	}

	let isIndeterminate = $derived(
		!downloadProgress ||
		downloadProgress.progress <= 0 ||
		(downloadProgress.message !== 'downloading'),
	);
	let barWidth = $derived(
		isIndeterminate ? 0 : (downloadProgress?.progress ?? 0),
	);

	$effect(() => {
		fetchStatus(true);
		return () => { disposed = true; statusRequestVersion++; polling = false; };
	});
</script>

<input
	type="file"
	accept=".db,.gz"
	class="hidden"
	bind:this={fileInput}
	onchange={chooseFile}
	aria-hidden="true"
	tabindex="-1"
/>

<SettingsSection title={m.settings_r18dev_title()} description={m.settings_r18dev_desc()} defaultExpanded={false}>
	<!-- Enable/Disable toggle -->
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
			<RefreshCw class="h-4 w-4 animate-spin"></RefreshCw>
			{m.settings_r18dev_loading()}
		</div>
	{:else if error || (!status && downloadError)}
		<div class="flex items-center gap-2 text-sm text-destructive py-4">
			<AlertCircle class="h-4 w-4"></AlertCircle>
			{error || downloadError}
		</div>
	{:else if status}
		{#if status.present}
			<div class="space-y-4">
				<div class="flex items-center gap-2 text-sm text-green-600 dark:text-green-400">
					<CheckCircle class="h-4 w-4"></CheckCircle>
					{m.settings_r18dev_present()}
				</div>

				{#if !status.enabled}
					<div class="flex items-center gap-2 text-sm text-amber-600 dark:text-amber-400">
						<AlertCircle class="h-4 w-4"></AlertCircle>
						{m.settings_r18dev_disabled_warn()}
					</div>
				{/if}

				<dl class="grid grid-cols-2 gap-2 text-sm">
					<div>
						<dt class="text-muted-foreground">{m.settings_r18dev_rows()}</dt>
						<dd class="font-medium">{#if status.row_count}{formatNumber(status.row_count)}{:else}—{/if}</dd>
					</div>
					<div>
						<dt class="text-muted-foreground">{m.settings_r18dev_size()}</dt>
						<dd class="font-medium">{#if status.size_bytes}{formatBytes(status.size_bytes)}{:else}—{/if}</dd>
					</div>
					<div>
						<dt class="text-muted-foreground">{m.settings_r18dev_source_date()}</dt>
						<dd class="font-medium">{status.source_date || '—'}</dd>
					</div>
					<div>
						<dt class="text-muted-foreground">{m.settings_r18dev_imported_at()}</dt>
						<dd class="font-medium">{status.imported_at ? formatDateTime(status.imported_at) : '—'}</dd>
					</div>
				</dl>

				{#if downloadError}
					<div class="flex items-center gap-2 text-sm text-destructive">
						<AlertCircle class="h-4 w-4"></AlertCircle>
						{downloadError}
					</div>
				{/if}

				{#if downloading}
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
				{:else}
					<div class="flex gap-2 pt-2">
						<button
							type="button"
							class="inline-flex items-center gap-2 px-3 py-2 text-sm font-medium rounded-md bg-primary text-primary-foreground hover:bg-primary/90 disabled:opacity-50 disabled:cursor-not-allowed"
							onclick={() => download(true)}
							disabled={downloading}
						>
							<RefreshCw class="h-4 w-4"></RefreshCw>
							{m.settings_r18dev_check_updates()}
						</button>
						<button
							type="button"
							class="inline-flex items-center gap-2 px-3 py-2 text-sm font-medium rounded-md border border-input bg-background hover:bg-accent disabled:opacity-50 disabled:cursor-not-allowed"
							onclick={() => fileInput?.click()}
							disabled={downloading || clearing}
						>
							<Upload class="h-4 w-4"></Upload>
							{m.settings_r18dev_upload_dump()}
						</button>
						<button
							type="button"
							class="inline-flex items-center gap-2 px-3 py-2 text-sm font-medium rounded-md border border-input bg-background hover:bg-accent"
							onclick={() => fetchStatus(true)}
						>
							<RefreshCw class="h-4 w-4"></RefreshCw>
							{m.settings_r18dev_refresh()}
						</button>
						<button
							type="button"
							class="inline-flex items-center gap-2 px-3 py-2 text-sm font-medium rounded-md border border-destructive/50 text-destructive hover:bg-destructive/10 disabled:opacity-50 disabled:cursor-not-allowed"
							onclick={() => showClearConfirm = true}
							disabled={downloading || clearing}
						>
							<Trash2 class="h-4 w-4 {clearing ? 'animate-spin' : ''}"></Trash2>
							{clearing ? m.settings_r18dev_clearing() : m.settings_r18dev_clear_dump()}
						</button>
					</div>
				{/if}
			</div>
		{:else}
			<div class="space-y-4">
				<div class="flex items-center gap-2 text-sm text-muted-foreground">
					<Database class="h-4 w-4"></Database>
					{m.settings_r18dev_absent()}
				</div>

				{#if downloadError}
					<div class="flex items-center gap-2 text-sm text-destructive">
						<AlertCircle class="h-4 w-4"></AlertCircle>
						{downloadError}
					</div>
				{/if}

				{#if downloading}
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
			{:else}
					<div class="flex gap-2">
						<button
							type="button"
							class="inline-flex items-center gap-2 px-4 py-2 text-sm font-medium rounded-md bg-primary text-primary-foreground hover:bg-primary/90 disabled:opacity-50 disabled:cursor-not-allowed"
							onclick={() => download(false)}
							disabled={downloading}
						>
							<Download class="h-4 w-4"></Download>
							{m.settings_r18dev_download_dump()}
						</button>
						<button
							type="button"
							class="inline-flex items-center gap-2 px-4 py-2 text-sm font-medium rounded-md border border-input bg-background hover:bg-accent disabled:opacity-50 disabled:cursor-not-allowed"
							onclick={() => fileInput?.click()}
							disabled={downloading}
						>
							<Upload class="h-4 w-4"></Upload>
							{m.settings_r18dev_upload_dump()}
						</button>
					</div>
				{/if}
			</div>
		{/if}

		{#if status?.present}
		<!-- Search box for ad-hoc lookups -->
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
				<button
					type="button"
					class="inline-flex items-center gap-1 px-3 py-2 text-sm font-medium rounded-md border border-input bg-background hover:bg-accent"
					onclick={search}
				>
					<Search class="h-4 w-4"></Search>
					{m.settings_r18dev_search_button()}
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
										<span class="text-muted-foreground">
											{match.release_date}{match.release_date && match.service_code ? ' · ' : ''}{match.service_code}
										</span>
									</li>
								{/each}
							</ul>
						{/if}
					{:else if searchResult.content_id}
						<span class="text-muted-foreground">{m.settings_r18dev_search_content_id()}</span>
						<span class="font-mono">{searchResult.content_id}</span>
					{:else if searchResult.dvd_id}
						<span class="text-muted-foreground">{m.settings_r18dev_search_dvd_id()}</span>
						<span class="font-mono">{searchResult.dvd_id}</span>
					{:else}
						<span class="text-muted-foreground">{m.settings_r18dev_search_no_match()}</span>
					{/if}
				</div>
			{/if}
			{#if searchError}
				<div class="mt-2 text-sm text-destructive">{searchError}</div>
			{/if}
		</div>
		{/if}
	{:else}
		<p class="text-sm text-muted-foreground">{m.settings_r18dev_unable_load()}</p>
	{/if}

	<Modal
		show={showClearConfirm}
		onClose={() => { if (!clearing) showClearConfirm = false; }}
		maxWidthClass="max-w-sm"
		ariaLabelledBy="r18dev-clear-confirm-title"
		closeOnEscape={true}
		canCloseEscape={() => !clearing}
	>
		<div class="bg-card border border-border rounded-lg p-6">
			<h3 id="r18dev-clear-confirm-title" class="text-lg font-semibold mb-2">{m.settings_r18dev_clear_confirm_title()}</h3>
			<p class="text-sm text-muted-foreground mb-4">
				{m.settings_r18dev_clear_confirm_desc()}
			</p>
			<div class="flex justify-end gap-2">
				<button
					type="button"
					class="inline-flex items-center px-3 py-2 text-sm font-medium rounded-md border border-input bg-background hover:bg-accent"
					onclick={() => showClearConfirm = false}
					disabled={clearing}
				>{m.common_cancel()}</button>
				<button
					type="button"
					class="inline-flex items-center gap-2 px-3 py-2 text-sm font-medium rounded-md bg-destructive text-destructive-foreground hover:bg-destructive/90 disabled:opacity-50 disabled:cursor-not-allowed"
					onclick={clearDump}
					disabled={clearing}
				>
					{#if clearing}<RefreshCw class="h-4 w-4 animate-spin"></RefreshCw>{:else}<Trash2 class="h-4 w-4"></Trash2>{/if}
					{clearing ? m.settings_r18dev_clearing() : m.settings_r18dev_clear_dump()}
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
