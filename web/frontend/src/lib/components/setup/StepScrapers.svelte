<script lang="ts">
	import { Sparkles, Loader2 } from 'lucide-svelte';
	import ScraperSelector from '$lib/components/ScraperSelector.svelte';
	import type { Scraper } from '$lib/api/types';
	import * as m from '$lib/paraglide/messages';

	let {
		selected = $bindable(),
		scrapers = [] as Scraper[],
		loading = false,
		error = null as string | null,
		submitting = false,
	}: {
		selected: string[];
		scrapers: Scraper[];
		loading?: boolean;
		error?: string | null;
		submitting?: boolean;
	} = $props();

	let hasScrapers = $derived(scrapers.length > 0);
	let selectedCount = $derived(selected.length);
</script>

<div class="mb-6">
	<div class="mb-[0.85rem] inline-flex h-11 w-11 items-center justify-center rounded-xl bg-primary/12 text-primary">
		<Sparkles class="h-5 w-5" />
	</div>
	<h1 class="text-[1.6rem] leading-[1.15] font-bold tracking-[-0.02em]">{m.setup_scrapers_title()}</h1>
	<p class="mt-[0.4rem] text-[0.92rem] leading-normal text-muted-foreground">{m.setup_scrapers_sub()}</p>
</div>

{#if error}
	<div class="mb-4 rounded-lg border border-destructive/40 bg-destructive/10 px-3 py-[0.55rem] text-[0.85rem] text-destructive" role="alert">
		{error}
	</div>
{/if}

{#if loading}
	<div class="flex flex-col items-center gap-2 px-4 py-10 text-center text-[0.9rem] text-muted-foreground">
		<Loader2 class="h-5 w-5 animate-spin" />
		<span>{m.setup_scrapers_loading()}</span>
	</div>
{:else if !hasScrapers}
	<div class="flex flex-col items-center gap-2 px-4 py-10 text-center text-[0.9rem] text-muted-foreground">
		<p>{m.setup_scrapers_none()}</p>
		<p class="text-[0.8rem]">{m.setup_scrapers_none_hint()}</p>
	</div>
{:else}
	<div class={submitting ? 'pointer-events-none opacity-60' : ''}>
		<ScraperSelector {scrapers} bind:selected disabled={submitting} showAll={true} />
	</div>

	<div class="mt-4 flex items-center gap-[0.55rem] rounded-lg bg-muted/50 px-[0.8rem] py-[0.6rem] text-[0.82rem] text-muted-foreground">
		<span
			class="h-2 w-2 rounded-full {selectedCount > 0
				? 'bg-[hsl(142_71%_45%)] shadow-[0_0_8px_hsl(142_71%_45%/0.6)]'
				: 'bg-muted-foreground/50'}"
			data-on={selectedCount > 0}
		></span>
		{#if selectedCount === 0}
			<span>{m.setup_scrapers_none_selected()}</span>
		{:else}
			<span>{m.setup_scrapers_selected_count({ count: selectedCount })}</span>
		{/if}
	</div>
{/if}
