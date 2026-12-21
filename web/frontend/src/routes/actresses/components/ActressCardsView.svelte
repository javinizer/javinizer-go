<script lang="ts">
	import { flip } from 'svelte/animate';
	import { quintOut } from 'svelte/easing';
	import { fly } from 'svelte/transition';
	import { ImageOff } from 'lucide-svelte';
	import Card from '$lib/components/ui/Card.svelte';
	import ActressRowActions from './ActressRowActions.svelte';
	import type { ActressViewProps } from './actress-view-props';
	import * as m from '$lib/paraglide/messages';

	let {
		actresses,
		selectedIds,
		itemDelay,
		getDisplayName,
		isSelected,
		onToggleSelection,
		onStartEdit,
		onRemoveActress,
		deletePending
	}: ActressViewProps & { selectedIds: number[] } = $props();

	// Reactive per-image error state — reset when the list changes so a
	// refreshed (same-URL) image re-fetches instead of staying hidden by a
	// stale onerror display:none from a prior failed load.
	let actressImgErrors = $state<Set<string | undefined>>(new Set());
	$effect(() => { actresses; actressImgErrors = new Set(); });
</script>

<div class="grid grid-cols-1 md:grid-cols-2 gap-3">
	{#each actresses as actress, index (`${actress.id ?? 'na'}-${index}`)}
		<div animate:flip={{ duration: 220, easing: quintOut }} in:fly|local={{ y: 10, duration: 220, delay: itemDelay(index), easing: quintOut }}>
			<Card class="p-3 h-full {isSelected(actress) ? 'ring-2 ring-primary' : ''}">
				<div class="flex items-start gap-3 h-full">
					<div class="pt-1">
						<input
							type="checkbox"
							checked={isSelected(actress)}
							disabled={!actress.id}
							onchange={() => onToggleSelection(actress)}
							aria-label={m.actresses_select_for_merge_aria()}
							class="rounded border-input"
						/>
					</div>
					{#if actress.thumb_url}
						<!-- [hidden] attr: a Tailwind 'block'/'flex' utility on this <img>
						     would override [hidden]; keep display utilities off this element -->
						<img
							src={actress.thumb_url}
							alt={getDisplayName(actress)}
							class="w-20 h-24 rounded object-cover border" hidden={actressImgErrors.has(actress.thumb_url)}
							onerror={() => { actressImgErrors = new Set([...actressImgErrors, actress.thumb_url]); }}
						/>
					{:else}
						<div class="w-20 h-24 rounded border bg-muted flex items-center justify-center text-muted-foreground">
							<ImageOff class="h-4 w-4" />
						</div>
					{/if}

					<div class="flex-1 min-w-0">
						<div class="flex flex-wrap items-center gap-2">
							<h3 class="font-semibold truncate">{getDisplayName(actress)}</h3>
							{#if actress.id}
								<span class="text-xs rounded bg-muted px-2 py-0.5">#{actress.id}</span>
							{/if}
							{#if actress.dmm_id && actress.dmm_id > 0}
								<span class="text-xs rounded bg-muted px-2 py-0.5">DMM {actress.dmm_id}</span>
							{/if}
						</div>
						{#if actress.japanese_name}
							<p class="text-sm text-muted-foreground truncate">{actress.japanese_name}</p>
						{/if}
						{#if actress.aliases}
							<p class="text-xs text-muted-foreground line-clamp-2 mt-1">{m.actresses_aliases({ aliases: actress.aliases })}</p>
						{/if}
						<ActressRowActions
							{actress}
							{deletePending}
							{onStartEdit}
							{onRemoveActress}
							showLabels={true}
							class="mt-3"
						/>
					</div>
				</div>
			</Card>
		</div>
	{/each}
</div>
