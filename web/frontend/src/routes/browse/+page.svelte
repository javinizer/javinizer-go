<script lang="ts">
	import * as m from '$lib/paraglide/messages';
	import { onMount, untrack } from 'svelte';
	import { page } from '$app/stores';
	import { MediaQuery } from 'svelte/reactivity';
	import { quintOut } from 'svelte/easing';
	import { fade, scale, slide } from 'svelte/transition';
	import { portalToBody } from '$lib/actions/portal';
	import FileBrowser from '$lib/components/FileBrowser.svelte';
	import ScraperSelector from '$lib/components/ScraperSelector.svelte';
	import OfflineEvidenceOption from '$lib/components/OfflineEvidenceOption.svelte';
	import Button from '$lib/components/ui/Button.svelte';
	import Card from '$lib/components/ui/Card.svelte';
	import OperationPlan from './OperationPlan.svelte';
	import SelectionPanel from './SelectionPanel.svelte';
	import { replaceState } from '$app/navigation';
	import { Play, FileEdit, RotateCcw, LoaderCircle, RefreshCw, Settings, ChevronUp, ChevronDown, X, ListChecks } from 'lucide-svelte';
	import { createBrowseStore, type BrowsePageData } from './browse-store.svelte';

	let { data = {} }: { data?: BrowsePageData } = $props();

	const returnPath = untrack(() => $page.state?.browseReturnPath || '');
	onMount(() => {
		if (!returnPath) return;
		const { browseReturnPath: _consumed, ...state } = $page.state;
		replaceState($page.url, state);
	});

	const store = createBrowseStore({ data: untrack(() => data), returnPath });

	let mounted = $state(false);
	onMount(() => {
		mounted = true;
	});

	let profileSelectEl: HTMLSelectElement | undefined = $state();
	$effect(() => {
		store.profiles;
		if (profileSelectEl) {
			profileSelectEl.value = store.selectedProfileId;
		}
	});

	const prefersReducedMotion = new MediaQuery('(prefers-reduced-motion: reduce)');

</script>

<svelte:window onkeydown={store.handleOptionsKeydown} />

<div class="w-full px-4 py-8 pb-32 lg:px-6">
	<div class="browse-enter space-y-6">
		<div class="flex flex-wrap items-start justify-between gap-3">
			<div class="min-w-0">
				<p class="font-mono text-[0.6875rem] font-medium uppercase tracking-[0.18em] text-muted-foreground">{m.browse_eyebrow()}</p>
				<h1 class="mt-1 text-2xl font-semibold tracking-tight sm:text-3xl">{m.browse_title()}</h1>
				<p class="mt-1 max-w-2xl text-sm text-muted-foreground">
					{m.browse_subtitle()}
				</p>
			</div>
			<Button variant="outline" onclick={store.resetDirectories} class="shrink-0">
				{#snippet children()}
					<RotateCcw class="h-4 w-4 mr-2" />
					{m.browse_reset_paths()}
				{/snippet}
			</Button>
		</div>

		<Card class="px-4 py-3 sm:px-5">
			<div class="flex flex-wrap items-center justify-between gap-3">
				<div class="flex flex-wrap items-center gap-3 min-w-0">
					<div class="flex items-center gap-2">
						<label for="browse-profile-select" class="text-xs font-semibold uppercase tracking-wider text-muted-foreground whitespace-nowrap">
							{m.browse_profile_label()}
						</label>
						<select
							id="browse-profile-select"
							bind:this={profileSelectEl}
							value={store.selectedProfileId}
							onchange={(e) => void store.handleProfileChange(e.currentTarget.value)}
							class="h-9 min-w-[12rem] rounded-md border border-input bg-background px-3 text-sm focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
						>
							<option value="">{m.profile_default_option()}</option>
							{#each store.profiles as profile (profile.id)}
								<option value={profile.id}>{profile.name}</option>
							{/each}
						</select>
					</div>

					{#if store.selectedProfile}
						<div class="flex flex-wrap items-center gap-1.5">
							{#each store.selectedProfile.overridden_sections ?? [] as section}
								<span class="rounded border border-primary-soft bg-primary-tint px-2 py-0.5 font-mono text-[0.6875rem] text-primary">
									{store.profileSectionLabel(section)}
								</span>
							{/each}
							{#if store.selectedProfile.overrides?.metadata?.nfo?.display_title}
								<span class="rounded border border-border bg-muted-soft px-2 py-0.5 font-mono text-[0.6875rem] text-foreground">
									{m.browse_profile_display_title_chip({ template: store.selectedProfile.overrides.metadata.nfo.display_title })}
								</span>
							{/if}
						</div>
					{/if}
				</div>

				<a
					href={store.selectedProfile ? `/settings?profile=${encodeURIComponent(store.selectedProfile.id)}` : '/settings'}
					class="inline-flex items-center gap-1.5 text-sm font-medium text-primary hover:underline shrink-0"
				>
					{store.selectedProfile ? m.browse_profile_edit() : m.browse_profile_manage()}
				</a>
			</div>
		</Card>

		<OperationPlan {store} ready={mounted} />

		<div class="grid items-start gap-6 xl:grid-cols-[minmax(0,1fr)_22rem]">
			<div class="min-w-0">
				{#if mounted && (store.pathInitialized || store.activeInitialBrowse)}
					{#key store.browserReset}
						<div in:fade|local={{ duration: prefersReducedMotion.current ? 0 : 260 }}>
						<FileBrowser
							showEntryFilter={true}
							initialPath={store.initialPath}
							bind:selectedFiles={store.selectedFiles}
							onFileSelect={store.handleFileSelect}
							onPathChange={store.handleBrowserPathChange}
							multiSelect={true}
							folderSelection={store.folderSelection}
							onAutoSelect={store.autoSelect}
							autoSelecting={store.scanning}
							bind:includeSubfolders={store.recursiveScan}
							onItemsLoad={store.rememberMovieIds}
							whitelistPaths={store.config?.api?.security?.allowed_directories ?? []}
							initialData={store.activeInitialBrowse ?? undefined}
						/>
						</div>
					{/key}
				{:else}
					<div class="overflow-hidden rounded-lg border bg-card shadow-sm" role="status" aria-busy="true">
						<span class="sr-only">{m.common_loading()}</span>
						<div class="flex h-12 items-center gap-2 border-b bg-muted-faint px-3 *:animate-pulse motion-reduce:*:animate-none" aria-hidden="true">
							<span class="h-6 w-24 rounded bg-muted"></span>
							<span class="h-7 flex-1 rounded-md bg-muted"></span>
							<span class="h-7 w-56 rounded-md bg-muted"></span>
						</div>
						<div class="space-y-1 p-3 *:animate-pulse motion-reduce:*:animate-none" aria-hidden="true">
							{#each [58, 44, 67, 51, 39, 63, 48, 55] as width, i (i)}
								<div class="flex h-8 items-center gap-3 px-1"><span class="h-4 w-4 rounded bg-muted"></span><span class="h-3 rounded bg-muted" style="width: {width}%"></span></div>
							{/each}
						</div>
					</div>
				{/if}
			</div>
			<div id="browse-selection" class="scroll-mt-24 xl:sticky xl:top-20">
				{#if mounted}
					<div in:fade|local={{ duration: prefersReducedMotion.current ? 0 : 260 }}>
					<SelectionPanel
						files={store.selectedFiles}
						movieIds={store.movieIds}
						pendingFolders={store.folderSelection.loadingCount}
						onRemove={store.removeFiles}
						onClear={store.clearSelection}
						class="max-h-[28rem] xl:max-h-[calc(100dvh-11rem)]"
					/>
					</div>
				{:else}
					<div class="overflow-hidden rounded-lg border bg-card shadow-sm" aria-hidden="true">
						<div class="flex h-11 items-center border-b bg-muted-faint px-3"><span class="h-3.5 w-20 rounded bg-muted"></span></div>
						<div class="space-y-2.5 px-4 py-5 *:animate-pulse motion-reduce:*:animate-none">
							<span class="block h-3.5 w-2/3 rounded bg-muted"></span>
							<span class="block h-3 w-full rounded bg-muted"></span>
							<span class="block h-3 w-5/6 rounded bg-muted"></span>
							<span class="block h-3 w-4/5 rounded bg-muted"></span>
						</div>
					</div>
				{/if}
			</div>
		</div>

		<Card class="p-5">
			<h3 class="font-mono text-[0.6875rem] font-semibold uppercase tracking-[0.18em] text-muted-foreground">{m.browse_how_to_use()}</h3>
			<ul class="mt-3 text-sm text-muted-foreground space-y-1.5">
				<li>{m.browse_howto_1()}</li>
				<li>{m.browse_howto_2()}</li>
				<li>{m.browse_howto_3()}</li>
				<li>{m.browse_howto_4()}</li>
				<li>{m.browse_howto_5()}</li>
			</ul>
			<p class="text-xs text-muted-foreground mt-3 pt-3 border-t border-border/50 font-mono">
				{m.browse_tip_filter()}
			</p>
		</Card>
	</div>
</div>

<div class="sticky bottom-0 left-0 right-0 z-40 border-t border-border bg-bar shadow-[0_-12px_32px_-16px_rgb(0_0_0/0.35)] backdrop-blur-sm">
	{#if store.showOptionsPanel}
		<div id="browse-options-panel" class="plan-motion absolute bottom-full left-3 right-3 mb-2 max-h-[min(65vh,32rem)] overflow-y-auto rounded-lg border border-border bg-background shadow-xl sm:left-auto sm:right-4 sm:w-[32rem]" role="region" aria-labelledby="browse-options-title" transition:slide|local={{ duration: prefersReducedMotion.current ? 0 : 180, easing: quintOut }}>
			<div class="p-3">
				<div class="mb-2 flex items-center justify-between">
					<h3 id="browse-options-title" class="text-sm font-semibold">{m.browse_options()}</h3>
					<button
						type="button"
						onclick={store.closeOptionsPanel}
						class="grid h-9 w-9 place-items-center rounded-md text-muted-foreground transition-colors hover:bg-accent-soft hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
						aria-label={m.common_close()}
					>
						<X class="h-4 w-4" aria-hidden="true" />
					</button>
				</div>
				<div class="grid gap-2 sm:grid-cols-2">
					<label
						class="flex min-h-16 cursor-pointer items-center gap-3 rounded-md border border-border bg-background p-2.5 transition-colors hover:border-primary-soft hover:bg-accent-soft"
					>
						<input
							type="checkbox"
							bind:checked={store.forceRefresh}
							class="h-4 w-4 rounded border-input text-primary focus:ring-2 focus:ring-primary"
						/>
						<div class="flex-1">
							<span class="text-sm font-medium">{m.browse_force_refresh()}</span>
							<p class="text-xs text-muted-foreground">{m.browse_force_refresh_desc()}</p>
						</div>
					</label>

					<label
						class="flex min-h-16 cursor-pointer items-center gap-3 rounded-md border border-border bg-background p-2.5 transition-colors hover:border-primary-soft hover:bg-accent-soft"
					>
						<input
							type="checkbox"
							bind:checked={store.showScraperSelector}
							class="h-4 w-4 rounded border-input text-primary focus:ring-2 focus:ring-primary"
						/>
						<div class="flex-1">
							<span class="text-sm font-medium">{m.browse_manual_scraper_selection()}</span>
							<p class="text-xs text-muted-foreground">{m.browse_manual_scraper_selection_desc()}</p>
						</div>
					</label>

					<label
						class="flex min-h-16 cursor-pointer items-center gap-3 rounded-md border border-border bg-background p-2.5 transition-colors hover:border-primary-soft hover:bg-accent-soft"
					>
						<input
							type="checkbox"
							bind:checked={store.manualScrapeMode}
							class="h-4 w-4 rounded border-input text-primary focus:ring-2 focus:ring-primary"
						/>
						<div class="flex-1">
							<span class="text-sm font-medium">{m.browse_plan_manual_ids_urls()}</span>
							<p class="text-xs text-muted-foreground">{m.browse_manual_scrape_desc()}</p>
						</div>
					</label>

				</div>

				{#if !store.manualScrapeMode}
					<div class="mt-4"><OfflineEvidenceOption bind:checked={store.showOfflineEvidence} disabled={store.scraping} /></div>
				{/if}

				{#if store.showScraperSelector}
					<div class="mt-4 pt-4 border-t" transition:fade|local={{ duration: 160 }}>
						<ScraperSelector scrapers={store.availableScrapers} bind:selected={store.selectedScrapers} />
					</div>
				{/if}
			</div>
		</div>
	{/if}

	<div class="w-full px-4 py-3">
		<div class="flex justify-end">
			<div class="flex flex-wrap items-center justify-end gap-2 sm:flex-nowrap sm:gap-3">
				<a
					href="#browse-selection"
					class="flex items-center gap-1.5 rounded px-1.5 py-1 text-xs font-medium text-muted-foreground transition-colors hover:text-foreground xl:hidden"
				>
					{#if store.folderSelection.loadingCount > 0}
						<LoaderCircle class="h-3.5 w-3.5 animate-spin text-primary" aria-hidden="true" />
					{:else}
						<ListChecks class="h-3.5 w-3.5 text-primary" aria-hidden="true" />
					{/if}
					{m.browse_selection_count({ count: store.selectedFiles.length })}
				</a>
				<div class="h-6 w-px bg-border xl:hidden"></div>

				<Button
					variant="outline"
					size="sm"
					id="browse-options-trigger"
					aria-expanded={store.showOptionsPanel}
					aria-controls="browse-options-panel"
					aria-haspopup="true"
					onclick={() => store.showOptionsPanel = !store.showOptionsPanel}
				>
					{#snippet children()}
						<Settings class="h-4 w-4 mr-2" />
						{m.browse_options()}
						{#if store.showOptionsPanel}
							<ChevronDown class="h-4 w-4 ml-1" />
						{:else}
							<ChevronUp class="h-4 w-4 ml-1" />
						{/if}
					{/snippet}
				</Button>

				{#if store.manualScrapeMode || store.forceRefresh || store.showScraperSelector}
					<div class="hidden sm:flex items-center gap-1 text-xs">
						{#if store.manualScrapeMode}
							<span class="rounded border border-primary-soft bg-primary-tint px-1.5 py-0.5 font-mono text-[0.6875rem] text-primary">{m.browse_manual_badge()}</span>
						{/if}
						{#if store.forceRefresh}
							<span class="rounded border border-primary-soft bg-primary-tint px-1.5 py-0.5 font-mono text-[0.6875rem] text-primary">{m.browse_force_badge()}</span>
						{/if}
						{#if store.showScraperSelector}
							<span class="rounded border border-primary-soft bg-primary-tint px-1.5 py-0.5 font-mono text-[0.6875rem] text-primary">{m.browse_scrapers_count({ count: store.selectedScrapers.length })}</span>
						{/if}
					</div>
				{/if}

				<Button onclick={store.manualScrapeMode ? store.continueToManual : store.startBatchScrape} disabled={store.selectedFiles.length === 0 || store.scraping || !store.applyPlan || store.planErrors.length > 0}>
					{#snippet children()}
						{#if store.manualScrapeMode && !store.scraping}
							<FileEdit class="h-4 w-4 mr-2" />
						{:else if store.scraping}
							<LoaderCircle class="h-4 w-4 mr-2 animate-spin" />
						{:else if store.applyPlan?.video_operation === 'leave-in-place'}
							<RefreshCw class="h-4 w-4 mr-2" />
						{:else}
							<Play class="h-4 w-4 mr-2" />
						{/if}
						{#if store.manualScrapeMode && !store.scraping}
							{m.browse_continue_to_manual()}
						{:else if store.scraping}
							{m.browse_starting()}
						{:else if store.applyPlan?.video_operation === 'leave-in-place'}
							{m.browse_action_update({ count: store.selectedFiles.length })}
						{:else}
							{m.browse_action_scrape({ count: store.selectedFiles.length })}
						{/if}
					{/snippet}
				</Button>
			</div>
		</div>
	</div>
</div>

{#if store.showDestinationBrowser}
	<div class="fixed inset-0 bg-black/50 flex items-center justify-center z-50 p-4" use:portalToBody in:fade|local={{ duration: 140 }} out:fade|local={{ duration: 120 }}>
		<div class="bg-background rounded-lg shadow-xl max-w-4xl w-full max-h-[80vh] flex flex-col" in:scale|local={{ start: 0.97, duration: 180, easing: quintOut }} out:scale|local={{ start: 1, opacity: 0.7, duration: 140, easing: quintOut }}>
			<div class="p-6 border-b flex items-center justify-between">
				<div>
					<h2 class="text-xl font-bold">{m.browse_select_destination()}</h2>
					<p class="text-sm text-muted-foreground mt-1">
						{m.common_select_folder_desc()}
					</p>
				</div>
				<button
					onclick={store.cancelDestination}
					class="text-muted-foreground hover:text-foreground transition-colors"
				>
					✕
				</button>
			</div>

			<div class="flex-1 overflow-auto p-6">
				<FileBrowser
					initialPath={store.tempDestinationPath || store.destinationPath || store.initialPath}
					onFileSelect={store.handleDestinationSelect}
					onPathChange={store.handleDestinationPathChange}
					multiSelect={false}
					folderOnly={true}
					whitelistPaths={store.config?.api?.security?.allowed_directories ?? []}
				/>
			</div>

			<div class="p-6 border-t space-y-3">
				<div class="flex items-center gap-2">
					<span class="text-sm font-medium text-muted-foreground">{m.browse_selected_path()}</span>
					<code
						class="flex-1 px-3 py-1.5 bg-accent rounded text-sm font-mono text-foreground overflow-x-auto"
					>
						{store.tempDestinationPath || store.initialPath}
					</code>
				</div>
				<div class="flex items-center justify-end gap-2">
					<Button variant="outline" onclick={store.cancelDestination}>
						{#snippet children()}
							{m.common_cancel()}
						{/snippet}
					</Button>
					<Button onclick={store.confirmDestination}>
						{#snippet children()}
							{m.browse_use_this_folder()}
						{/snippet}
					</Button>
				</div>
			</div>
		</div>
	</div>
{/if}

<style>
	.browse-enter > :global(*) {
		animation: browse-rise 360ms cubic-bezier(0.2, 0.8, 0.2, 1) both;
	}
	.browse-enter > :global(:nth-child(2)) {
		animation-delay: 40ms;
	}
	.browse-enter > :global(:nth-child(3)) {
		animation-delay: 80ms;
	}
	.browse-enter > :global(:nth-child(n + 4)) {
		animation-delay: 120ms;
	}
	@keyframes browse-rise {
		from {
			opacity: 0;
			transform: translateY(6px);
		}
	}
	@media (prefers-reduced-motion: reduce) {
		.plan-motion,
		.browse-enter > :global(*) {
			animation: none !important;
			transition: none !important;
		}
	}
</style>
