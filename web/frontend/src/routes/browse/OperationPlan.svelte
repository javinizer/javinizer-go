<script lang="ts">
	import * as m from '$lib/paraglide/messages';
	import { fade, slide } from 'svelte/transition';
	import { cubicOut } from 'svelte/easing';
	import { MediaQuery } from 'svelte/reactivity';
	import {
		ChevronDown,
		CircleAlert,
		Download,
		FileText,
		FileX,
		FolderOpen,
		ImageOff,
		ListChecks,
		Replace,
		TriangleAlert,
	} from 'lucide-svelte';
	import PathInput from '$lib/components/PathInput.svelte';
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
	import type { createBrowseStore } from './browse-store.svelte';
	import VideoOperationSelector from './VideoOperationSelector.svelte';

	let {
		store,
		ready = true,
	}: {
		store: ReturnType<typeof createBrowseStore>;
		ready?: boolean;
	} = $props();

	const reducedMotion = new MediaQuery('(prefers-reduced-motion: reduce)');
	const ms = (duration: number) => (reducedMotion.current ? 0 : duration);

	const plan = $derived(store.applyPlan as BatchApplyPlan | null);
	const errorId = $derived(store.planErrors.length > 0 ? 'apply-plan-errors' : undefined);

	const nfoChoices = [
		{ value: 'write' as NFOOutputPolicy, label: m.browse_plan_nfo_write(), icon: FileText, destructive: false },
		{ value: 'skip' as NFOOutputPolicy, label: m.browse_plan_nfo_skip(), icon: FileX, destructive: false },
	];
	const mediaChoices = $derived([
		{ value: 'missing' as MediaPolicy, label: m.browse_plan_media_missing(), icon: Download, destructive: false },
		...(plan?.video_operation === 'leave-in-place'
			? [{ value: 'replace' as MediaPolicy, label: m.browse_plan_media_replace(), icon: Replace, destructive: true }]
			: []),
		{ value: 'skip' as MediaPolicy, label: m.browse_plan_media_skip(), icon: ImageOff, destructive: false },
	]);
	const presetChoices = [
		{ value: 'conservative' as MergePreset, name: m.browse_plan_preset_conservative(), desc: m.browse_preset_conservative_desc(), mapping: `${scalarStrategyLabel('preserve-existing')} · ${arrayStrategyLabel('merge')}` },
		{ value: 'gap-fill' as MergePreset, name: m.browse_plan_preset_gap_fill(), desc: m.browse_preset_gap_fill_desc(), mapping: `${scalarStrategyLabel('fill-missing-only')} · ${arrayStrategyLabel('merge')}` },
		{ value: 'aggressive' as MergePreset, name: m.browse_plan_preset_aggressive(), desc: m.browse_preset_aggressive_desc(), mapping: `${scalarStrategyLabel('prefer-scraper')} · ${arrayStrategyLabel('replace')}` },
	];

	const fieldLabel = 'mb-1.5 block text-xs font-medium text-muted-foreground';
	const segmentTrack = 'flex rounded-md border border-border bg-muted-soft p-0.5';
	const segmentItem =
		'seg flex h-8 cursor-pointer select-none items-center justify-center gap-1.5 whitespace-nowrap rounded px-2.5 text-[0.8125rem] font-medium peer-focus-visible:ring-2 peer-focus-visible:ring-ring peer-focus-visible:ring-offset-1 peer-focus-visible:ring-offset-background';
	const segmentOn = 'bg-background text-foreground shadow-sm ring-1 ring-primary-soft';
	const segmentDanger = 'bg-destructive-soft text-destructive shadow-sm ring-1 ring-destructive-soft';
	const segmentOff = 'text-muted-foreground hover:bg-canvas-soft hover:text-foreground';
	const selectClass =
		'h-9 w-full rounded-md border border-input bg-background px-2.5 text-sm focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring';
</script>

{#snippet segmented(name: string, legend: string, choices: { value: string; label: string; icon: typeof FileText; destructive: boolean }[], current: string | undefined, onpick: (value: string) => void)}
	<fieldset class="shrink-0">
		<legend class={fieldLabel}>{legend}</legend>
		<div class={segmentTrack}>
			{#each choices as choice (choice.value)}
				{@const active = current === choice.value}
				<label class="flex-1">
					<input type="radio" {name} class="peer sr-only" checked={active} onchange={() => onpick(choice.value)} />
					<span class="{segmentItem} {active ? (choice.destructive ? segmentDanger : segmentOn) : segmentOff}">
						<choice.icon class="h-3.5 w-3.5 shrink-0 {active ? (choice.destructive ? 'text-destructive' : 'text-primary') : ''}" aria-hidden="true" />
						<span>{choice.label}</span>
					</span>
				</label>
			{/each}
		</div>
	</fieldset>
{/snippet}

<section class="overflow-hidden rounded-lg border bg-card text-card-foreground shadow-sm">
	<header class="flex min-h-12 items-center gap-3 px-4 py-2 sm:px-5">
		<h2 id="apply-plan-title" class="shrink-0 font-mono text-[0.6875rem] font-semibold uppercase tracking-[0.18em] text-muted-foreground">{m.browse_plan_eyebrow()}</h2>
		<div class="relative min-w-0 flex-1">
			{#if !store.planExpanded}
				<p class="flex min-w-0 items-center gap-2 font-mono text-xs leading-5 text-muted-foreground" in:fade={{ duration: ms(200), delay: ms(80) }}>
					<ListChecks class="h-3.5 w-3.5 shrink-0 text-primary" aria-hidden="true" />
					<span class="truncate" title={store.planDigest}>{store.planDigest}</span>
				</p>
			{/if}
		</div>
		{#if !store.planExpanded && store.planErrors.length > 0}
			<span role="status" class="flex shrink-0 items-center gap-1.5 rounded border border-destructive-soft bg-destructive-faint px-1.5 py-0.5 font-mono text-[0.6875rem] text-destructive" aria-label={store.planErrors.join('. ')}>
				<CircleAlert class="h-3 w-3" aria-hidden="true" />
				<span class="tabular-nums">{store.planErrors.length}</span>
			</span>
		{/if}
		<button
			type="button"
			class="flex h-8 shrink-0 items-center gap-1 rounded-md px-2 text-xs font-medium text-muted-foreground transition-colors hover:bg-accent hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
			aria-expanded={store.planExpanded}
			aria-controls="apply-plan-body"
			onclick={() => (store.planExpanded = !store.planExpanded)}
		>
			{store.planExpanded ? m.browse_plan_collapse() : m.browse_plan_expand()}
			<ChevronDown class="chevron h-4 w-4 {store.planExpanded ? 'rotate-180' : ''}" aria-hidden="true" />
		</button>
	</header>

	{#if store.planMigrationWarning}
		<div class="border-t border-amber-500/30 bg-amber-500/10 px-5 py-2.5 text-sm" role="alert">
			<span class="flex items-start gap-2"><TriangleAlert class="mt-0.5 h-4 w-4 shrink-0 text-amber-600 dark:text-amber-400" aria-hidden="true" /><span class="min-w-0">{store.planMigrationWarning}</span></span>
		</div>
	{/if}

	{#if store.planExpanded}
		<div
			id="apply-plan-body"
			role="region"
			aria-labelledby="apply-plan-title"
			class="space-y-4 border-t px-4 pb-4 pt-3.5 sm:px-5"
			transition:slide={{ duration: ms(260), easing: cubicOut }}
		>
			{#if ready && store.planReady}
				<div in:fade={{ duration: ms(220) }}>
					<VideoOperationSelector
						bind:value={store.selectedVideoOperation}
						{errorId}
						renameFile={store.selectedProfile?.overrides?.output?.rename_file ?? store.config?.output?.rename_file}
					/>
				</div>
			{:else}
				<div class="space-y-4 *:animate-pulse motion-reduce:*:animate-none" role="status" aria-busy="true">
					<span class="sr-only">{m.common_loading()}</span>
					<div class="grid h-[2.875rem] grid-cols-2 gap-1 rounded-lg border border-border bg-muted-soft p-1 lg:grid-cols-5" aria-hidden="true">
						{#each Array(5) as _, i (i)}<span class="rounded-md bg-muted {i > 1 ? 'hidden lg:block' : ''}"></span>{/each}
					</div>
					<div class="h-3 w-2/5 rounded bg-muted" aria-hidden="true"></div>
					<div class="flex gap-5" aria-hidden="true">
						<span class="h-[3.25rem] flex-[1_1_22rem] rounded-md bg-muted/70"></span>
						<span class="h-[3.25rem] w-52 rounded-md bg-muted/70"></span>
						<span class="h-[3.25rem] w-60 rounded-md bg-muted/70"></span>
					</div>
				</div>
			{/if}

			{#if plan}
				<div class="space-y-4" in:fade={{ duration: ms(220) }}>
					<div class="flex flex-wrap items-end gap-x-5 gap-y-3">
						{#if plan.video_operation === 'organize'}
							<div class="min-w-[min(100%,18rem)] flex-[1_1_22rem]" in:fade={{ duration: ms(200) }}>
								<label class={fieldLabel} for="apply-destination">{m.browse_output_destination()}</label>
								<div class="flex gap-2">
									<PathInput
										id="apply-destination"
										bind:value={store.destinationPath}
										onchange={(v) => saveStoredPath(STORAGE_KEY_OUTPUT, v)}
										placeholder={m.browse_destination_placeholder()}
										whitelistPaths={store.config?.api?.security?.allowed_directories ?? []}
										ariaDescribedby={errorId}
										ariaInvalid={store.planErrors.some((error) => error.toLowerCase().includes('destination'))}
										required={true}
										class="h-9 px-3"
									/>
									<button
										type="button"
										onclick={store.openDestinationBrowser}
										class="flex h-9 shrink-0 items-center gap-1.5 rounded-md border border-input bg-background px-3 text-sm font-medium transition-colors hover:bg-accent focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
									>
										<FolderOpen class="h-4 w-4" aria-hidden="true" />
										{m.browse_browse_button()}
									</button>
								</div>
							</div>
						{:else if plan.video_operation === 'leave-in-place' && plan.merge}
							<div class="min-w-0 flex-[1_1_22rem]" role="group" aria-label={m.browse_quick_presets()} in:fade={{ duration: ms(200) }}>
								<span class={fieldLabel} title={m.browse_merge_strategy_desc()}>{m.browse_plan_existing_merge()}</span>
								<div class={segmentTrack}>
									{#each presetChoices as preset (preset.value)}
										{@const active = plan.merge.source_preset === preset.value}
										<button
											type="button"
											aria-pressed={active}
											title={`${preset.desc} (${preset.mapping})`}
											class="{segmentItem} flex-1 {active ? segmentOn : segmentOff}"
											onclick={() => store.choosePreset(preset.value)}
										>
											{preset.name}
										</button>
									{/each}
								</div>
							</div>
						{/if}

						{@render segmented('nfo-output', m.browse_plan_nfo_output(), nfoChoices, plan.nfo_output, (v) => store.setNFOOutput(v as NFOOutputPolicy))}
						{@render segmented('media-policy', m.browse_plan_media_policy(), mediaChoices, plan.media_policy, (v) => store.setMediaPolicy(v as MediaPolicy))}
					</div>

					{#if plan.video_operation === 'leave-in-place' && plan.merge}
						<div class="grid gap-3 sm:grid-cols-2" transition:slide={{ duration: ms(200), easing: cubicOut }}>
							<label class="block text-xs font-medium text-muted-foreground">{m.browse_scalar_fields()}<select class="{selectClass} mt-1.5 text-foreground" value={plan.merge.scalar_strategy} onchange={(e) => store.chooseScalar(e.currentTarget.value as ScalarMergeStrategy)}><option value="prefer-nfo">{m.browse_prefer_nfo()}</option><option value="prefer-scraper">{m.browse_prefer_scraped()}</option><option value="preserve-existing">{m.browse_preserve_existing()}</option><option value="fill-missing-only">{m.browse_fill_missing_only()}</option></select></label>
							<label class="block text-xs font-medium text-muted-foreground">{m.browse_array_fields()}<select class="{selectClass} mt-1.5 text-foreground" value={plan.merge.array_strategy} onchange={(e) => store.chooseArray(e.currentTarget.value as ArrayMergeStrategy)}><option value="merge">{m.browse_merge()}</option><option value="replace">{m.browse_replace()}</option></select></label>
						</div>
					{/if}

					{#if store.destinationMatchesSource}
						<p class="flex items-start gap-2 text-sm text-amber-700 dark:text-amber-300" role="status" transition:slide={{ duration: ms(180) }}><TriangleAlert class="mt-0.5 h-4 w-4 shrink-0" aria-hidden="true" /><span class="min-w-0">{m.browse_plan_same_source_warning()}</span></p>
					{/if}

					<div class="flex items-start gap-2 border-t border-dashed pt-3" aria-live="polite">
						<ListChecks class="mt-0.5 h-3.5 w-3.5 shrink-0 text-primary" aria-hidden="true" />
						<h3 class="sr-only">{m.browse_plan_summary_title()}</h3>
						<ul class="flex min-w-0 flex-wrap gap-x-4 gap-y-1 font-mono text-xs leading-5 text-muted-foreground">
							{#each store.planSummary as line (line)}
								<li class="min-w-0 break-words" in:fade={{ duration: ms(200) }}>{line}</li>
							{/each}
						</ul>
					</div>
				</div>
			{/if}

			{#if store.planErrors.length > 0}
				<ul id="apply-plan-errors" class="space-y-1 rounded-md border border-destructive-soft bg-destructive-faint px-3 py-2 text-sm text-destructive" role="alert" transition:slide={{ duration: ms(180) }}>
					{#each store.planErrors as error}<li class="flex items-start gap-2"><CircleAlert class="mt-0.5 h-4 w-4 shrink-0" aria-hidden="true" /><span class="min-w-0">{error}</span></li>{/each}
				</ul>
			{/if}
		</div>
	{/if}
</section>

<style>
	:global(.seg) {
		transition:
			background-color 180ms ease,
			color 180ms ease,
			box-shadow 180ms ease;
	}
	.chevron {
		transition: transform 220ms ease;
	}
	@media (prefers-reduced-motion: reduce) {
		:global(.seg),
		.chevron {
			transition: none;
			animation: none;
		}
	}
</style>
