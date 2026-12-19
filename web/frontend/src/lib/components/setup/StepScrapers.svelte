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

<div class="step-head">
	<div class="step-badge"><Sparkles class="h-5 w-5" /></div>
	<h1 class="step-title">{m.setup_scrapers_title()}</h1>
	<p class="step-sub">
		{m.setup_scrapers_sub()}
	</p>
</div>

{#if error}
	<div class="alert" role="alert">{error}</div>
{/if}

{#if loading}
	<div class="state">
		<Loader2 class="h-5 w-5 animate-spin" />
		<span>{m.setup_scrapers_loading()}</span>
	</div>
{:else if !hasScrapers}
	<div class="state">
		<p>{m.setup_scrapers_none()}</p>
		<p class="state-hint">{m.setup_scrapers_none_hint()}</p>
	</div>
{:else}
	<div class="selector-wrap" class:disabled={submitting}>
		<ScraperSelector scrapers={scrapers} bind:selected={selected} disabled={submitting} showAll={true} />
	</div>

	<div class="summary">
		<span class="summary-dot" data-on={selectedCount > 0}></span>
		{#if selectedCount === 0}
			<span>{m.setup_scrapers_none_selected()}</span>
		{:else}
			<span>{m.setup_scrapers_selected_count({ count: selectedCount })}</span>
		{/if}
	</div>
{/if}

<style>
	.alert {
		margin-bottom: 1rem;
	}

	.state {
		display: flex;
		flex-direction: column;
		align-items: center;
		gap: 0.5rem;
		padding: 2.5rem 1rem;
		text-align: center;
		color: hsl(var(--muted-foreground));
		font-size: 0.9rem;
	}

	.state-hint {
		font-size: 0.8rem;
	}

	.selector-wrap.disabled {
		opacity: 0.6;
		pointer-events: none;
	}

	.summary {
		margin-top: 1rem;
		display: flex;
		align-items: center;
		gap: 0.55rem;
		padding: 0.6rem 0.8rem;
		border-radius: 0.5rem;
		background: hsl(var(--muted) / 0.5);
		font-size: 0.82rem;
		color: hsl(var(--muted-foreground));
	}

	.summary-dot {
		width: 8px;
		height: 8px;
		border-radius: 9999px;
		background: hsl(var(--muted-foreground) / 0.5);
	}

	.summary-dot[data-on='true'] {
		background: hsl(142 71% 45%);
		box-shadow: 0 0 8px hsl(142 71% 45% / 0.6);
	}
</style>
