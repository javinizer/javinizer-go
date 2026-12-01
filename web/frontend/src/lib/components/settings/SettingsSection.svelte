<script lang="ts">
	import { ChevronDown, ChevronRight } from 'lucide-svelte';
	import { cubicOut } from 'svelte/easing';
	import { fade, fly, slide } from 'svelte/transition';
	import type { Snippet } from 'svelte';

	interface Props {
		title: string;
		description?: string;
		defaultExpanded?: boolean;
		badgeText?: string;
		headerActions?: Snippet;
		children: Snippet;
	}

	let {
		title,
		description,
		defaultExpanded = false,
		badgeText,
		headerActions,
		children
	}: Props = $props();

	let expanded = $state(false);
	let initialized = $state(false);

	// Initialize expanded state from prop only once
	$effect(() => {
		if (!initialized) {
			expanded = defaultExpanded;
			initialized = true;
		}
	});

	function toggle() {
		expanded = !expanded;
	}
</script>

<section
	class="settings-section mb-6 border border-border rounded-lg bg-card overflow-hidden"
	in:fly|local={{ y: 10, duration: 240, easing: cubicOut }}
>
	<div class="flex items-center justify-between gap-2 hover:bg-accent/50 transition-colors {expanded ? 'border-b border-border' : ''}">
		<button
			type="button"
			class="section-header flex-1 flex items-start gap-3 p-4 cursor-pointer text-left"
			onclick={toggle}
			aria-expanded={expanded}
		>
			<div class="chevron mt-0.5 text-muted-foreground">
				{#if expanded}
					<ChevronDown class="h-5 w-5" />
				{:else}
					<ChevronRight class="h-5 w-5" />
				{/if}
			</div>
			<div class="header-content flex-1">
				<h3 class="text-lg font-semibold text-foreground">{title}</h3>
				{#if description}
					<p class="text-sm text-muted-foreground mt-1">{description}</p>
				{/if}
			</div>
		</button>

		{#if badgeText || headerActions}
			<div class="flex items-center gap-2 pr-4 shrink-0">
				{#if badgeText}
					<span class="inline-flex items-center rounded-full border border-primary/30 bg-primary/10 px-2.5 py-0.5 text-xs font-medium text-primary">
						{badgeText}
					</span>
				{/if}
				{@render headerActions?.()}
			</div>
		{/if}
	</div>

	{#if expanded}
		<div class="section-collapse" transition:slide|local={{ duration: 220, easing: cubicOut }}>
			<div class="section-content p-4" in:fade|local={{ duration: 180 }}>
				{@render children()}
			</div>
		</div>
	{/if}
</section>
