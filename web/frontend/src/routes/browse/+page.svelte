<script lang="ts">
	import * as m from '$lib/paraglide/messages';
	import { onMount, untrack } from 'svelte';
	import { page } from '$app/stores';
	import { MediaQuery } from 'svelte/reactivity';
	import { flip } from 'svelte/animate';
	import { quintOut } from 'svelte/easing';
	import { fade, scale, slide } from 'svelte/transition';
	import { portalToBody } from '$lib/actions/portal';
	import FileBrowser from '$lib/components/FileBrowser.svelte';
	import PathInput from '$lib/components/PathInput.svelte';
	import ScraperSelector from '$lib/components/ScraperSelector.svelte';
	import OfflineEvidenceOption from '$lib/components/OfflineEvidenceOption.svelte';
	import Button from '$lib/components/ui/Button.svelte';
	import Card from '$lib/components/ui/Card.svelte';
	import VideoOperationSelector from './VideoOperationSelector.svelte';
	import { replaceState } from '$app/navigation';
	import {
		Play,
		FolderOutput,
		FolderOpen,
		FileEdit,
		FileText,
		RotateCcw,
		LoaderCircle,
		RefreshCw,
		Settings,
		ChevronUp,
		ChevronDown,
		X,
		Scan,
		FileX,
		Download,
		Replace,
		ImageOff,
		ListChecks,
		CircleAlert,
		TriangleAlert,
	} from 'lucide-svelte';
	import type {
		ArrayMergeStrategy,
		BatchApplyPlan,
		MediaPolicy,
		MergePreset,
		NFOOutputPolicy,
		ScalarMergeStrategy,
	} from '$lib/api/types';
	import { arrayStrategyLabel, scalarStrategyLabel } from '$lib/apply-plan';
	import { STORAGE_KEY_OUTPUT, saveStoredPath } from './browse-helpers';
	import { createBrowseStore, type BrowsePageData } from './browse-store.svelte';

	let { data = {} }: { data?: BrowsePageData } = $props();

	const returnPath = untrack(() => $page.state?.browseReturnPath || '');
	onMount(() => {
		if (!returnPath) return;
		const { browseReturnPath: _consumed, ...state } = $page.state;
		replaceState($page.url, state);
	});

	const store = createBrowseStore({ data: untrack(() => data), returnPath });

	let profileSelectEl: HTMLSelectElement | undefined = $state();
	$effect(() => {
		store.profiles;
		if (profileSelectEl) {
			profileSelectEl.value = store.selectedProfileId;
		}
	});

	const prefersReducedMotion = new MediaQuery('(prefers-reduced-motion: reduce)');

	const nfoChoices = [
		{ value: 'write' as NFOOutputPolicy, label: m.browse_plan_nfo_write(), icon: FileText },
		{ value: 'skip' as NFOOutputPolicy, label: m.browse_plan_nfo_skip(), icon: FileX },
	];
	let mediaChoices = $derived.by(() => {
		const plan = store.applyPlan as BatchApplyPlan | null;
		return [
			{
				value: 'missing' as MediaPolicy,
				label: m.browse_plan_media_missing(),
				icon: Download,
				destructive: false,
			},
			...(plan?.video_operation === 'leave-in-place'
				? [
						{
							value: 'replace' as MediaPolicy,
							label: m.browse_plan_media_replace(),
							icon: Replace,
							destructive: true,
						},
					]
				: []),
			{
				value: 'skip' as MediaPolicy,
				label: m.browse_plan_media_skip(),
				icon: ImageOff,
				destructive: false,
			},
		];
	});
	const presetChoices = [
		{
			value: 'conservative' as MergePreset,
			name: m.browse_plan_preset_conservative(),
			desc: m.browse_preset_conservative_desc(),
			mapping: `${scalarStrategyLabel('preserve-existing')} · ${arrayStrategyLabel('merge')}`,
		},
		{
			value: 'gap-fill' as MergePreset,
			name: m.browse_plan_preset_gap_fill(),
			desc: m.browse_preset_gap_fill_desc(),
			mapping: `${scalarStrategyLabel('fill-missing-only')} · ${arrayStrategyLabel('merge')}`,
		},
		{
			value: 'aggressive' as MergePreset,
			name: m.browse_plan_preset_aggressive(),
			desc: m.browse_preset_aggressive_desc(),
			mapping: `${scalarStrategyLabel('prefer-scraper')} · ${arrayStrategyLabel('replace')}`,
		},
	];
</script>

<svelte:window onkeydown={store.handleOptionsKeydown} />

<div class="w-full px-4 py-8 pb-32 lg:px-6">
	<div class="space-y-6">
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

		<Card class="overflow-hidden">
			<div class="flex flex-wrap items-start justify-between gap-3 border-b bg-muted-faint px-5 py-4 {store.planExpanded ? 'border-border' : 'border-transparent'}">
				<div class="min-w-0 flex-1">
					<h2 id="apply-plan-title" class="font-mono text-[0.6875rem] font-semibold uppercase tracking-[0.18em] text-muted-foreground">{m.browse_plan_eyebrow()}</h2>
					{#if store.planExpanded}
						<p class="mt-1 min-h-5 max-w-2xl text-sm leading-5 text-muted-foreground">{m.browse_plan_intro()}</p>
					{:else}
						<p class="plan-motion mt-1 flex min-h-5 items-center gap-2 font-mono text-xs leading-5 text-muted-foreground" in:fade|local={{ duration: prefersReducedMotion.current ? 0 : 140 }}>
							<ListChecks class="h-3.5 w-3.5 shrink-0 text-primary" aria-hidden="true" />
							<span class="truncate" title={store.planDigest}>{store.planDigest}</span>
						</p>
					{/if}
				</div>
				<div class="flex shrink-0 items-center gap-2">
					{#if !store.planExpanded && store.planErrors.length > 0}
						<span role="status" class="flex items-center gap-1.5 rounded border border-destructive-soft bg-destructive-faint px-1.5 py-0.5 font-mono text-[0.6875rem] text-destructive" aria-label={store.planErrors.join('. ')}>
							<CircleAlert class="h-3 w-3" aria-hidden="true" />
							<span class="tabular-nums">{store.planErrors.length}</span>
						</span>
					{/if}
					<Button variant="outline" size="sm" class="w-36 justify-between" aria-expanded={store.planExpanded} aria-controls="apply-plan-body" onclick={() => store.planExpanded = !store.planExpanded}>
						{#snippet children()}
							{store.planExpanded ? m.browse_plan_collapse() : m.browse_plan_expand()}
							{#if store.planExpanded}<ChevronUp class="h-4 w-4 ml-1" aria-hidden="true" />{:else}<ChevronDown class="h-4 w-4 ml-1" aria-hidden="true" />{/if}
						{/snippet}
					</Button>
				</div>
			</div>

			{#if store.planMigrationWarning}
				<div class="border-b border-amber-500/30 bg-amber-500/10 px-5 py-3 text-sm" role="alert">
					<span class="flex items-start gap-2"><TriangleAlert class="mt-0.5 h-4 w-4 shrink-0 text-amber-600 dark:text-amber-400" aria-hidden="true" /><span class="min-w-0">{store.planMigrationWarning}</span></span>
				</div>
			{/if}

			{#if store.planExpanded}
				<div id="apply-plan-body" role="region" aria-labelledby="apply-plan-title" class="plan-motion space-y-8 p-5 sm:p-6" transition:slide|local={{ duration: prefersReducedMotion.current ? 0 : 180, easing: quintOut }}>
				<div class="grid gap-3 sm:grid-cols-[1.75rem_minmax(0,1fr)] sm:gap-5">
					<div class="flex sm:flex-col sm:items-center" aria-hidden="true">
						<span class="font-mono text-xs font-medium tabular-nums text-muted-foreground sm:pt-0.5">01</span>
						<span class="mt-2 hidden w-px flex-1 bg-border sm:block"></span>
					</div>
					<div class="min-w-0">
						<VideoOperationSelector bind:value={store.selectedVideoOperation} errorId={store.planErrors.length > 0 ? 'apply-plan-errors' : undefined} renameFile={store.selectedProfile?.overrides?.output?.rename_file ?? store.config?.output?.rename_file} />
					</div>
				</div>

				{#if store.applyPlan}
					<div class="grid gap-3 sm:grid-cols-[1.75rem_minmax(0,1fr)] sm:gap-5">
						<div class="flex sm:flex-col sm:items-center" aria-hidden="true">
							<span class="font-mono text-xs font-medium tabular-nums text-muted-foreground sm:pt-0.5">02</span>
							<span class="mt-2 hidden w-px flex-1 bg-border sm:block"></span>
						</div>
						<div class="min-w-0 space-y-3">
							<h3 class="text-sm font-semibold">{m.browse_plan_outputs()}</h3>
							<div class="grid gap-4 lg:grid-cols-2">
								<fieldset class="min-w-0 space-y-2">
									<legend class="text-sm font-medium">{m.browse_plan_nfo_output()}</legend>
									<div class="flex flex-col gap-1 rounded-lg border border-border bg-muted-soft p-1 sm:flex-row">
										{#each nfoChoices as choice}
											{@const active = store.applyPlan.nfo_output === choice.value}
											<label class="min-w-0 flex-1">
												<input type="radio" name="nfo-output" class="peer sr-only" checked={active} onchange={() => store.setNFOOutput(choice.value)} />
												<span class="flex min-h-10 cursor-pointer select-none items-center justify-center gap-2 rounded-md px-3 text-sm font-medium transition-colors peer-focus-visible:ring-2 peer-focus-visible:ring-ring peer-focus-visible:ring-offset-1 peer-focus-visible:ring-offset-background {active ? 'bg-background text-foreground shadow-sm ring-1 ring-primary-soft' : 'text-muted-foreground hover:bg-canvas-soft hover:text-foreground'}">
													<choice.icon class="h-4 w-4 shrink-0 {active ? 'text-primary' : ''}" aria-hidden="true" />
													<span class="truncate">{choice.label}</span>
												</span>
											</label>
										{/each}
									</div>
								</fieldset>

								<fieldset class="min-w-0 space-y-2">
									<legend class="text-sm font-medium">{m.browse_plan_media_policy()}</legend>
									<div class="flex flex-col gap-1 rounded-lg border border-border bg-muted-soft p-1 sm:flex-row">
										{#each mediaChoices as choice}
											{@const active = store.applyPlan.media_policy === choice.value}
											<label class="min-w-0 flex-1">
												<input type="radio" name="media-policy" class="peer sr-only" checked={active} onchange={() => store.setMediaPolicy(choice.value)} />
												<span class="flex min-h-10 cursor-pointer select-none items-center justify-center gap-2 rounded-md px-3 text-sm font-medium transition-colors peer-focus-visible:ring-2 peer-focus-visible:ring-ring peer-focus-visible:ring-offset-1 peer-focus-visible:ring-offset-background {active ? choice.destructive ? 'bg-destructive-soft text-destructive shadow-sm ring-1 ring-destructive-soft' : 'bg-background text-foreground shadow-sm ring-1 ring-primary-soft' : 'text-muted-foreground hover:bg-canvas-soft hover:text-foreground'}">
													<choice.icon class="h-4 w-4 shrink-0 {active ? choice.destructive ? 'text-destructive' : 'text-primary' : ''}" aria-hidden="true" />
													<span class="truncate">{choice.label}</span>
												</span>
											</label>
										{/each}
									</div>
								</fieldset>
							</div>
						</div>
					</div>

					{#if store.applyPlan.video_operation === 'organize'}
						<div class="grid gap-3 sm:grid-cols-[1.75rem_minmax(0,1fr)] sm:gap-5">
							<div class="flex sm:flex-col sm:items-center" aria-hidden="true">
								<span class="font-mono text-xs font-medium tabular-nums text-muted-foreground sm:pt-0.5">03</span>
								<span class="mt-2 hidden w-px flex-1 bg-border sm:block"></span>
							</div>
							<div class="min-w-0 space-y-2">
								<div class="flex items-center gap-2">
									<FolderOutput class="h-4 w-4 shrink-0 text-muted-foreground" aria-hidden="true" />
									<label class="text-sm font-semibold" for="apply-destination">{m.browse_output_destination()}</label>
								</div>
								<div class="flex flex-col gap-2 sm:flex-row">
									<PathInput id="apply-destination" bind:value={store.destinationPath} onchange={(v) => saveStoredPath(STORAGE_KEY_OUTPUT, v)} placeholder={m.browse_destination_placeholder()} whitelistPaths={store.config?.api?.security?.allowed_directories ?? []} ariaDescribedby={store.planErrors.length > 0 ? 'apply-plan-errors' : undefined} ariaInvalid={store.planErrors.some((error) => error.toLowerCase().includes('destination'))} required={true} class="px-3 py-2" />
									<Button onclick={store.openDestinationBrowser} class="w-full shrink-0 sm:w-auto">{#snippet children()}<FolderOpen class="h-4 w-4 mr-2" />{m.browse_browse_button()}{/snippet}</Button>
								</div>
								{#if store.destinationMatchesSource}<p class="flex items-start gap-2 text-sm text-amber-700 dark:text-amber-300" role="status"><TriangleAlert class="mt-0.5 h-4 w-4 shrink-0" aria-hidden="true" /><span class="min-w-0">{m.browse_plan_same_source_warning()}</span></p>{/if}
							</div>
						</div>
					{:else if store.applyPlan.video_operation === 'leave-in-place' && store.applyPlan.merge}
						<div class="grid gap-3 sm:grid-cols-[1.75rem_minmax(0,1fr)] sm:gap-5">
							<div class="flex sm:flex-col sm:items-center" aria-hidden="true">
								<span class="font-mono text-xs font-medium tabular-nums text-muted-foreground sm:pt-0.5">03</span>
								<span class="mt-2 hidden w-px flex-1 bg-border sm:block"></span>
							</div>
							<div class="min-w-0 space-y-4">
								<div>
									<h3 class="text-sm font-semibold">{m.browse_plan_existing_merge()}</h3>
									<p class="mt-0.5 text-sm text-muted-foreground">{m.browse_merge_strategy_desc()}</p>
								</div>
								<div class="grid gap-2 sm:grid-cols-3" role="group" aria-label={m.browse_quick_presets()}>
									{#each presetChoices as preset}
										{@const active = store.applyPlan.merge?.source_preset === preset.value}
										<button type="button" aria-pressed={active} class="rounded-lg border p-3 text-left transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-1 focus-visible:ring-offset-background {active ? 'border-primary-strong bg-primary-soft shadow-sm' : 'border-border hover:border-primary-soft hover:bg-accent-soft'}" onclick={() => store.choosePreset(preset.value)}>
											<span class="block text-sm font-semibold">{preset.name}</span>
											<span class="mt-0.5 block text-xs text-muted-foreground">{preset.desc}</span>
											<span class="mt-2 block font-mono text-[0.6875rem] tracking-tight text-muted-foreground opacity-80">{preset.mapping}</span>
										</button>
									{/each}
								</div>
								<div class="grid gap-3 sm:grid-cols-2">
									<label class="block text-sm font-medium">{m.browse_scalar_fields()}<select class="mt-1.5 h-10 w-full rounded-md border border-input bg-background px-3 text-sm focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring" value={store.applyPlan.merge.scalar_strategy} onchange={(e) => store.chooseScalar(e.currentTarget.value as ScalarMergeStrategy)}><option value="prefer-nfo">{m.browse_prefer_nfo()}</option><option value="prefer-scraper">{m.browse_prefer_scraped()}</option><option value="preserve-existing">{m.browse_preserve_existing()}</option><option value="fill-missing-only">{m.browse_fill_missing_only()}</option></select></label>
									<label class="block text-sm font-medium">{m.browse_array_fields()}<select class="mt-1.5 h-10 w-full rounded-md border border-input bg-background px-3 text-sm focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring" value={store.applyPlan.merge.array_strategy} onchange={(e) => store.chooseArray(e.currentTarget.value as ArrayMergeStrategy)}><option value="merge">{m.browse_merge()}</option><option value="replace">{m.browse_replace()}</option></select></label>
								</div>
							</div>
						</div>
					{/if}

					<div class="grid gap-3 sm:grid-cols-[1.75rem_minmax(0,1fr)] sm:gap-5">
						<div class="hidden sm:flex sm:flex-col sm:items-center" aria-hidden="true">
							<span class="grid h-5 w-5 place-items-center rounded border border-primary-soft bg-primary-soft text-primary"><ListChecks class="h-3 w-3" /></span>
						</div>
						<div class="min-w-0">
							<div class="rounded-lg border border-dashed border-primary-soft bg-primary-faint p-4" aria-live="polite">
								<div class="flex items-center gap-2">
									<ListChecks class="h-4 w-4 shrink-0 text-primary" aria-hidden="true" />
									<h3 class="font-mono text-xs font-semibold uppercase tracking-[0.14em]">{m.browse_plan_summary_title()}</h3>
								</div>
								<ul class="mt-3 space-y-1.5 font-mono text-[0.8125rem] leading-relaxed text-foreground">
									{#each store.planSummary as line}<li class="flex gap-2"><span class="shrink-0 text-primary" aria-hidden="true">✓</span><span class="min-w-0 break-words">{line}</span></li>{/each}
								</ul>
							</div>
						</div>
					</div>
				{/if}

				{#if store.planErrors.length > 0}
						<div class="rounded-lg border border-destructive-soft bg-destructive-faint px-4 py-3">
							<ul id="apply-plan-errors" class="space-y-1 text-sm text-destructive" role="alert">
								{#each store.planErrors as error}<li class="flex items-start gap-2"><CircleAlert class="mt-0.5 h-4 w-4 shrink-0" aria-hidden="true" /><span class="min-w-0">{error}</span></li>{/each}
							</ul>
						</div>
					{/if}
				</div>
			{/if}
		</Card>

	{#if store.selectedFiles.length > 0}
		<div transition:fade|local={{ duration: 180 }}>
		<Card class="overflow-hidden">
				<div class="flex items-center justify-between gap-3 border-b border-border bg-muted-faint px-4 py-3">
					<div class="flex min-w-0 items-center gap-2">
						<div class="plan-motion w-2 h-2 rounded-full bg-primary animate-pulse"></div>
						<h3 class="truncate text-sm font-semibold">
							{m.browse_selected_for_scraping({ count: store.selectedFiles.length })}
						</h3>
					</div>
					<Button
						variant="ghost"
						size="sm"
						onclick={store.clearSelection}
					>
						{#snippet children()}
							{m.browse_clear_all()}
						{/snippet}
					</Button>
				</div>

				<div class="max-h-60 overflow-y-auto space-y-1 p-2">
					{#each store.selectedFiles as filePath (filePath)}
					{@const fileName = filePath.split(/[\\/]/).pop()}
					{@const dirPath = filePath.substring(0, Math.max(filePath.lastIndexOf('/'), filePath.lastIndexOf('\\')))}
						<div animate:flip={{ duration: 220, easing: quintOut }}>
							<div
								class="flex items-center justify-between rounded-md border border-border bg-background px-3 py-2 transition-colors hover:border-primary-soft group"
							>
								<div class="flex-1 min-w-0">
									<div class="truncate font-mono text-[0.8125rem] font-medium" title={fileName}>{fileName}</div>
									<div class="truncate font-mono text-xs text-muted-foreground" title={dirPath}>
										{dirPath}
									</div>
								</div>
								<button
									onclick={(e) => {
										e.stopPropagation();
										store.selectedFiles = store.selectedFiles.filter((f) => f !== filePath);
									}}
									class="ml-2 grid h-11 w-11 shrink-0 place-items-center rounded text-destructive transition-colors hover:bg-destructive-soft focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
									title={m.browse_remove_file()}
								>
									<X class="h-4 w-4" aria-hidden="true" />
								</button>
							</div>
						</div>
					{/each}
				</div>
			</Card>
		</div>
		{/if}

		{#if store.pathInitialized || store.activeInitialBrowse}
			{#key store.browserReset}
				<FileBrowser
					showEntryFilter={true}
					initialPath={store.initialPath}
					bind:selectedFiles={store.selectedFiles}
					onFileSelect={store.handleFileSelect}
					onPathChange={store.handleBrowserPathChange}
					multiSelect={true}
					onScan={store.handleScan}
					bind:recursiveScan={store.recursiveScan}
					bind:selectedFolders={store.selectedFolders}
					triggerScan={store.triggerScan}
					whitelistPaths={store.config?.api?.security?.allowed_directories ?? []}
					initialData={store.activeInitialBrowse ?? undefined}
				/>
			{/key}
		{/if}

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
				<div class="flex items-center gap-2">
					<label class="flex items-center gap-1.5 text-xs cursor-pointer">
						<input
							type="checkbox"
							bind:checked={store.recursiveScan}
							class="h-3.5 w-3.5 rounded border-input text-primary focus:ring-1 focus:ring-primary"
						/>
						<span class="text-muted-foreground hidden sm:inline">{m.browse_recursive()}</span>
					</label>
					<Button
						variant="outline"
						size="sm"
						onclick={() => store.triggerScan++}
						disabled={store.scanning}
						title={store.recursiveScan ? m.browse_scan_title_recursive() : m.browse_scan_title_current()}
					>
						{#snippet children()}
							{#if store.scanning}
								<LoaderCircle class="h-3.5 w-3.5 mr-1.5 animate-spin" />
							{:else}
								<Scan class="h-3.5 w-3.5 mr-1.5" />
							{/if}
							{store.scanning ? m.browse_scanning() : m.browse_scan_button()}
						{/snippet}
					</Button>
				</div>

				<div class="h-6 w-px bg-border"></div>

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
	@media (prefers-reduced-motion: reduce) {
		.plan-motion {
			animation: none !important;
			transition: none !important;
		}
	}
</style>
