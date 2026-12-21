<script lang="ts">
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

<Card class="overflow-hidden">
	<div class="overflow-x-auto">
		<table class="w-full text-sm">
			<thead class="bg-muted/50">
				<tr class="text-left border-b">
					<th class="px-3 py-2 font-medium w-10">{m.actresses_col_sel()}</th>
					<th class="px-3 py-2 font-medium">{m.actresses_col_id()}</th>
					<th class="px-3 py-2 font-medium">{m.actresses_col_name()}</th>
					<th class="px-3 py-2 font-medium">{m.actresses_col_japanese_name()}</th>
					<th class="px-3 py-2 font-medium">{m.actresses_col_dmm_id()}</th>
					<th class="px-3 py-2 font-medium">{m.actresses_col_aliases()}</th>
					<th class="px-3 py-2 font-medium text-right">{m.common_actions()}</th>
				</tr>
			</thead>
			<tbody>
				{#each actresses as actress, index (`${actress.id ?? 'na'}-${index}`)}
					<tr class="border-b last:border-b-0 {isSelected(actress) ? 'bg-primary/5' : ''}" in:fly|local={{ y: 6, duration: 170, delay: itemDelay(index), easing: quintOut }}>
						<td class="px-3 py-2 text-muted-foreground">
							<input
								type="checkbox"
								checked={isSelected(actress)}
								disabled={!actress.id}
								onchange={() => onToggleSelection(actress)}
								aria-label={m.actresses_select_for_merge_aria()}
								class="rounded border-input"
							/>
						</td>
						<td class="px-3 py-2 text-muted-foreground">{actress.id ?? '-'}</td>
						<td class="px-3 py-2 font-medium max-w-44 truncate">{getDisplayName(actress)}</td>
						<td class="px-3 py-2 text-muted-foreground max-w-44 truncate">{actress.japanese_name || '-'}</td>
						<td class="px-3 py-2 text-muted-foreground">{actress.dmm_id && actress.dmm_id > 0 ? actress.dmm_id : '-'}</td>
						<td class="px-3 py-2 text-muted-foreground max-w-52 truncate">{actress.aliases || '-'}</td>
						<td class="px-3 py-2">
							<ActressRowActions
								{actress}
								{deletePending}
								{onStartEdit}
								{onRemoveActress}
								class="justify-end"
							/>
						</td>
					</tr>
				{/each}
			</tbody>
		</table>
	</div>
</Card>
