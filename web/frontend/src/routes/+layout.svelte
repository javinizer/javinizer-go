<script lang="ts">
	import { onMount, onDestroy, untrack } from 'svelte';
	import { page } from '$app/state';
	import { browser } from '$app/environment';
	import { QueryClientProvider } from '@tanstack/svelte-query';
	import Navigation from '$lib/components/Navigation.svelte';
	import ToastContainer from '$lib/components/ui/ToastContainer.svelte';
	import DialogContainer from '$lib/components/ui/DialogContainer.svelte';
	import BackgroundJobIndicator from '$lib/components/BackgroundJobIndicator.svelte';
	import ProgressModal from '$lib/components/ProgressModal.svelte';
	import { apiClient } from '$lib/api/client';
	import { getErrorMessage } from '$lib/utils';
	import { BaseClient } from '$lib/api/clients/common';
	import { websocketStore } from '$lib/stores/websocket';
	import { getBackgroundJobState, reopenModal, dismiss, closeModal, restoreJob } from '$lib/stores/background-job.svelte';
	import { getQueryClient } from '$lib/query/client';
	import { getThemeStore } from '$lib/stores/theme.svelte';
	import SetupWizard from '$lib/components/setup/SetupWizard.svelte';
	import { clearClientStorage } from '$lib/utils/storage';
	import * as m from '$lib/paraglide/messages';
	import { bootstrapLocale, onLocaleChange } from '$lib/i18n/locale';
	import { translateErrorCode } from '$lib/i18n/api-messages';
	import { ApiError } from '$lib/api/clients/common';
	import type { AuthStatusResponse } from '$lib/api/types';
	import { BrowseBootstrapCookie, type BrowseBootstrap } from '$lib/browse-bootstrap';
	import LocaleReconciler from '$lib/components/LocaleReconciler.svelte';
	import LanguageSelector from '$lib/components/LanguageSelector.svelte';
	import '../app.css';

	let { children, data = {} }: { children?: import('svelte').Snippet; data?: { authStatus?: AuthStatusResponse | null; browseBootstrap?: BrowseBootstrap | null } } = $props();
	const ssrState = untrack(() => { if (typeof window === "undefined") return null; return (window as unknown as { __JAVINIZER_SSR__?: { authStatus?: AuthStatusResponse | null; browseBootstrap?: BrowseBootstrap | null } }).__JAVINIZER_SSR__ ?? null; }); const initialAuthStatus = untrack(() => data.authStatus ?? ssrState?.authStatus ?? null);

	let bgJobId = $derived(getBackgroundJobState().jobId);
	let bgShowModal = $derived(getBackgroundJobState().showModal);

	let authLoading = $state(!initialAuthStatus);
	let showAuthLoading = $state(false);
	let authLoadingTimer: number | undefined;
	let restoreRetryTimer: number | undefined;
	let authSubmitting = $state(false);
	let authUnavailable = $state(false);
	let authInitialized = $state(initialAuthStatus?.initialized ?? false);
	let authAuthenticated = $state(initialAuthStatus?.authenticated ?? false);
	let authUsername = $state(initialAuthStatus?.username ?? '');
	let authError = $state<string | null>(null);
	let loginUsername = $state('');
	let loginPassword = $state('');
	let loginRememberMe = $state(true);
	let clientStorageCleared = false;
	let setupSessionActive = $state(false);
	let localeVersion = $state(0);
	let unsubscribeLocaleChange: (() => void) | undefined;

	function localizeApiError(error: unknown, fallback: string): string {
		if (error instanceof ApiError && error.code) {
			return translateErrorCode(error.code, error.params ?? null, error.message || fallback);
		}
		return getErrorMessage(error, fallback);
	}

	function syncWebSocketAuthState() {
		if (authAuthenticated) {
			websocketStore.connect();
		} else {
			websocketStore.disconnect();
		}
	}

	async function refreshAuthStatus() {
		authError = null;

		try {
			const status = await apiClient.getAuthStatus();
			authUnavailable = false;
			authInitialized = status.initialized;
			if (!status.initialized && !clientStorageCleared) {
				clearClientStorage();
				BaseClient.setSessionID(null);
				clientStorageCleared = true;
			}
			authAuthenticated = status.authenticated;
			authUsername = status.username ?? '';
			if (!loginUsername && authUsername) {
				loginUsername = authUsername;
			}
			if (status.authenticated && !getBackgroundJobState().jobId) {
				void maybeRestoreRunningJob();
			}
		} catch (error) {
			authUnavailable = true;
			authAuthenticated = false;
			authUsername = '';
			authError = localizeApiError(error, m.auth_failed_status());
		} finally {
			authLoading = false;
			showAuthLoading = false;
			if (authLoadingTimer !== undefined) window.clearTimeout(authLoadingTimer);
			syncWebSocketAuthState();
		}
	}

	// maybeRestoreRunningJob re-tracks an in-flight job after a full page load
	// (in-memory background-job state is lost) so the bottom-right indicator
	// reappears without reopening the modal. Guards: skip on refresh when a job
	// is already tracked (a scrape may have started while the HTTP call was in
	// flight) and never restore after logout (authAuthenticated flipped false).
	async function maybeRestoreRunningJob(retry = true) {
		let restored = false;
		try {
			// Phase predicate and row cap both live server-side: the
			// repository filters running jobs by the durable current_phase
			// marker in SQL before LIMIT 1 applies, so the probe returns the
			// newest scrape job without fetching/decoding every running row
			// even with many concurrent apply-phase jobs (codex P2, PR #255).
			// The client-side phase check below stays as a legacy-backend
			// guard — older servers ignore the param and return any running job.
			const result = await apiClient.listOrganizedJobs({ status: 'running', phase: 'scrape', limit: 1 });
			if (!authAuthenticated) return;
			// Restore only scrape-phase jobs: an apply (organize) job also sits in
			// 'running' but isn't the scrape progress the indicator/modal renders
			// (codex P2, PR #253). current_phase is absent for legacy/idle rows —
			// when the field is missing entirely the restore stays scrape-eligible
			// so older backends keep the pre-fix behavior.
			const running = result?.jobs?.find(
				(j) => j.status === 'running' && (j.current_phase === undefined || j.current_phase === '' || j.current_phase === 'scrape'),
			);
			if (running && !getBackgroundJobState().jobId) {
				restoreJob(running.id);
				restored = true;
			}
		} catch {
			// Restore failure is non-critical — never surface it to the user —
			// but a transient lookup failure (temporary 500/network blip) takes
			// the same one-shot reconcile below, otherwise an SSR-authenticated
			// reload loses the indicator for the whole session (codex P2,
			// PR #255 round 3).
		}
		if (!restored && retry && authAuthenticated) {
			// A scrape job is persisted synchronously as 'pending' and flips to
			// 'running' only when its background goroutine starts; a reload
			// inside that window finds nothing and would lose the indicator for
			// the entire scrape (issue #256). Reconcile exactly once instead of
			// tracking dead-pending rows (a job whose runner never started must
			// NOT be restored). The retry timer is component-scoped so unmount
			// cancels it.
			restoreRetryTimer = window.setTimeout(() => {
				restoreRetryTimer = undefined;
				void maybeRestoreRunningJob(false);
			}, 1500);
		}
	}

	async function handleLoginSubmit(event: SubmitEvent) {
		event.preventDefault();
		authError = null;
		authSubmitting = true;
		try {
			const loginResult = await apiClient.loginAuth({
				username: loginUsername,
				password: loginPassword,
				remember_me: loginRememberMe
			});
			loginPassword = '';
			if (loginResult?.session_id) { BaseClient.setSessionID(loginResult.session_id); }
			await refreshAuthStatus();
		} catch (error) {
			authError = localizeApiError(error, m.auth_failed_login());
		} finally {
			authSubmitting = false;
		}
	}

	async function handleLogout() {
		authError = null;
		try {
			await apiClient.logoutAuth();
		} catch (error) {
			authError = localizeApiError(error, m.auth_failed_logout());
		} finally {
			BaseClient.setSessionID(null);
			try { document.cookie = `${BrowseBootstrapCookie}=; Path=/; Max-Age=0`; } catch {}
			authAuthenticated = false;
			authUsername = '';
			loginPassword = '';
			syncWebSocketAuthState();
			await refreshAuthStatus();
		}
	}

	onMount(() => {
		unsubscribeLocaleChange = onLocaleChange(() => {
			localeVersion += 1;
		});
		authLoadingTimer = window.setTimeout(() => {
			if (authLoading) showAuthLoading = true;
		}, 500);
		getThemeStore().initTheme();
		// Bootstrap the interface locale before rendering the auth UI so the
		// login/setup screens are localized. Reconciliation with the configured
		// ui.language happens after the config loads (see configQuery effect).
		void bootstrapLocale();
		if (initialAuthStatus) {
			syncWebSocketAuthState();
			// SSR/injected auth state skips refreshAuthStatus, so the restore
			// hook inside it would never fire — trigger it here as well.
			if (initialAuthStatus.authenticated && !getBackgroundJobState().jobId) {
				void maybeRestoreRunningJob();
			}
		} else {
			void refreshAuthStatus();
		}
	});

	// Reconcile the interface locale with the configured ui.language once the
	// config is available (post-auth). The reconcile logic lives in
	// LocaleReconciler.svelte, rendered inside <QueryClientProvider> so the
	// createConfigQuery call has access to the QueryClient context.

	onDestroy(() => {
		unsubscribeLocaleChange?.();
		if (authLoadingTimer !== undefined) window.clearTimeout(authLoadingTimer);
		if (restoreRetryTimer !== undefined) window.clearTimeout(restoreRetryTimer);
		getThemeStore().destroyTheme();
		websocketStore.disconnect();
	});
</script>

<!-- Keep one reactive title owner: a persistent layout's static title is not
     restored when a child page with its own title unmounts. -->
<svelte:head>
	<title>{(void localeVersion, !authLoading && !authUnavailable && authInitialized && authAuthenticated && !page.error && page.route.id === '/manual' ? m.manual_title() : 'Javinizer')}</title>
</svelte:head>

{#if !authAuthenticated && !(setupSessionActive && !authInitialized)}
	{#key localeVersion}
		<div class="fixed top-4 right-4 z-50">
			<LanguageSelector />
		</div>
	{/key}
{/if}

{#if authLoading}
	{#key localeVersion}
		{#if showAuthLoading}
			<div class="min-h-screen bg-background flex items-center justify-center px-4">
				<div class="w-full max-w-md rounded-lg border bg-card p-6 shadow-sm text-center">
					<p class="text-lg font-semibold">{m.auth_checking()}</p>
				</div>
			</div>
		{/if}
	{/key}
{:else if authUnavailable}
	{#key localeVersion}
		<div class="min-h-screen bg-background flex items-center justify-center px-4 py-10">
		<div class="w-full max-w-md rounded-lg border bg-card p-6 shadow-sm space-y-4">
			<div class="space-y-1">
				<h1 class="text-2xl font-bold">{m.auth_service_unavailable()}</h1>
				<p class="text-sm text-muted-foreground">
					{m.auth_service_unavailable_desc()}
				</p>
			</div>

			{#if authError}
				<div class="rounded-md border border-destructive/40 bg-destructive/10 px-3 py-2 text-sm text-destructive">
					{authError}
				</div>
			{/if}

			<button
				type="button"
				onclick={() => refreshAuthStatus()}
				class="w-full rounded-md bg-primary px-4 py-2 text-sm font-medium text-primary-foreground"
			>
				{m.auth_retry()}
			</button>
		</div>
	</div>
	{/key}
{:else if !authInitialized}
	{#key localeVersion}
		<SetupWizard
			onComplete={() => { void refreshAuthStatus(); }}
			onSessionCreated={() => { setupSessionActive = true; }}
		/>
	{/key}
{:else if !authAuthenticated}
	{#key localeVersion}
		<div class="min-h-screen bg-background flex items-center justify-center px-4 py-10">
		<div class="w-full max-w-md rounded-lg border bg-card p-6 shadow-sm space-y-4">
			<div class="space-y-1">
				<h1 class="text-2xl font-bold">{m.auth_login_required()}</h1>
				<p class="text-sm text-muted-foreground">
					{m.auth_login_required_desc()}
				</p>
			</div>

			{#if authError}
				<div class="rounded-md border border-destructive/40 bg-destructive/10 px-3 py-2 text-sm text-destructive">
					{authError}
				</div>
			{/if}

			<form class="space-y-3" onsubmit={handleLoginSubmit}>
				<div class="space-y-1">
					<label class="text-sm font-medium" for="login-username">{m.auth_username()}</label>
					<input
						id="login-username"
						class="w-full rounded-md border bg-background px-3 py-2 text-sm"
						type="text"
						required
						autocomplete="username"
						bind:value={loginUsername}
					/>
				</div>
				<div class="space-y-1">
					<label class="text-sm font-medium" for="login-password">{m.auth_password()}</label>
					<input
						id="login-password"
						class="w-full rounded-md border bg-background px-3 py-2 text-sm"
						type="password"
						required
						autocomplete="current-password"
						bind:value={loginPassword}
					/>
				</div>
				<label class="flex items-start gap-3 rounded-md border border-border/60 bg-muted/20 px-3 py-2 text-sm">
					<input
						type="checkbox"
						class="mt-0.5 rounded"
						bind:checked={loginRememberMe}
					/>
					<span class="space-y-0.5">
						<span class="block font-medium text-foreground">{m.auth_remember_me()}</span>
						<span class="block text-xs text-muted-foreground">
							{m.auth_remember_me_desc()}
						</span>
					</span>
				</label>
				<button
					type="submit"
					disabled={authSubmitting}
					class="w-full rounded-md bg-primary px-4 py-2 text-sm font-medium text-primary-foreground disabled:opacity-60"
				>
					{authSubmitting ? m.auth_signing_in() : m.auth_sign_in()}
				</button>
			</form>
		</div>
	</div>
	{/key}
{:else}
	<QueryClientProvider client={getQueryClient()}>
		{#if browser}<LocaleReconciler getAuthenticated={() => authAuthenticated} />{/if}
		{#key localeVersion}
			<div class="min-h-screen bg-background">
				<Navigation authenticated={authAuthenticated} username={authUsername} onLogout={handleLogout} />
				<main class="route-container">
					{#key page.url.pathname}
						<div class="route-content">
							{@render children?.()}
						</div>
					{/key}
				</main>
				<ToastContainer />
				<DialogContainer />
				{#if bgJobId && !bgShowModal}
					<BackgroundJobIndicator
						jobId={bgJobId}
						onReopen={reopenModal}
						onDismiss={dismiss}
					/>
				{/if}
				{#if bgShowModal && bgJobId}
					<ProgressModal
						jobId={bgJobId}
						onClose={closeModal}
					/>
				{/if}
			</div>
		{/key}
	</QueryClientProvider>
{/if}

<style>
	.route-container {
		position: relative;
	}

	.route-content {
		min-height: 0;
	}
</style>
