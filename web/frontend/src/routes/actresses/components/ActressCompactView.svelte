<script lang="ts">
	import { flip } from 'svelte/animate';
	import { quintOut } from 'svelte/easing';
	import { fly } from 'svelte/transition';
	import Card from '$lib/components/ui/Card.svelte';
	import ActressRowActions from './ActressRowActions.svelte';
	import type { ActressViewProps } from './actress-view-props';
	import * as m from '$lib/paraglide/messages';

	let {
		actresses,
		itemDelay,
		getDisplayName,
		isSelected,
		onToggleSelection,
		onStartEdit,
		onRemoveActress,
		deletePending
	}: ActressViewProps = $props();
</script>

<div class="space-y-2">
	{#each actresses as actress, index (`${actress.id ?? 'na'}-${index}`)}
		<div animate:flip={{ duration: 220, easing: quintOut }} in:fly|local={{ y: 8, duration: 190, delay: itemDelay(index), easing: quintOut }}>
			<Card class="p-3 {isSelected(actress) ? 'ring-2 ring-primary' : ''}">
				<div class="flex items-center gap-3">
					<input
						type="checkbox"
						checked={isSelected(actress)}
						disabled={!actress.id}
						onchange={() => onToggleSelection(actress)}
						aria-label={m.actresses_select_for_merge_aria()}
						class="rounded border-input"
					/>
					<div class="flex-1 min-w-0">
						<div class="flex items-center gap-2 min-w-0">
							<p class="font-medium truncate">{getDisplayName(actress)}</p>
							{#if actress.id}
								<span class="text-xs rounded bg-muted px-2 py-0.5">#{actress.id}</span>
							{/if}
							{#if actress.dmm_id && actress.dmm_id > 0}
								<span class="text-xs rounded bg-muted px-2 py-0.5">DMM {actress.dmm_id}</span>
							{/if}
						</div>
						<p class="text-xs text-muted-foreground truncate">
							{actress.japanese_name || '-'}
						</p>
					</div>
					<ActressRowActions {actress} {deletePending} {onStartEdit} {onRemoveActress} />
				</div>
			</Card>
		</div>
	{/each}
</div>
