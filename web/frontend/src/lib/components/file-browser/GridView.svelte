<script lang="ts">
	import type { Snippet } from 'svelte';
	import type { FileInfo } from '$lib/api/types';
	import { formatBytes } from '$lib/utils';
	import * as m from '$lib/paraglide/messages';
	import FileThumbnail from './FileThumbnail.svelte';
	import SelectBox from './SelectBox.svelte';
	import { ariaChecked, DIMMED, formatFullDate, thumbnailBucket, type ItemActions } from './file-browser-utils';

	interface Props {
		items: FileInfo[];
		actions: ItemActions;
		tileSize: number;
		placeholder?: Snippet;
	}

	let { items, actions, tileSize, placeholder }: Props = $props();

	const requestSize = $derived(thumbnailBucket(tileSize));
</script>

<div data-fb-scroll class="max-h-[70vh] overflow-y-auto">
	{#if placeholder}
		{@render placeholder()}
	{:else}
		<div
			data-fb-grid
			class="fb-enter grid gap-x-1 gap-y-2 p-3"
			style="grid-template-columns: repeat(auto-fill, minmax({tileSize}px, 1fr));"
		>
			{#each items as item (item.path)}
				{@const interactive = actions.isInteractive(item)}
				{@const state = actions.selectState(item)}
				{@const tone = actions.selectable ? state : 'none'}
				<div data-fb-row class="group/tile relative min-w-0">
					{#snippet tile()}
						<span
							class="relative block aspect-square w-full rounded-lg transition-colors
								{tone === 'all' ? 'bg-primary-tint ring-2 ring-primary' : tone === 'partial' ? 'bg-primary-faint ring-1 ring-primary-soft' : interactive ? 'group-hover/tile:bg-accent-soft' : ''}"
						>
							<span class="absolute inset-1.5">
								<FileThumbnail {item} size={requestSize} iconClass="h-[46%] w-[46%]" />
							</span>
						</span>
						<span class="mt-1.5 flex w-full flex-col items-center gap-1 px-0.5">
							<span
								class="fb-tile-name max-w-full rounded px-1.5 py-px text-center text-xs leading-snug
									{item.is_dir ? 'font-medium' : ''}"
								title={item.name}
							>
								{item.name}
							</span>
							{#if item.movie_id}
								<span class="max-w-full truncate rounded border border-emerald-500/30 bg-emerald-500/10 px-1.5 py-px font-mono text-[0.625rem] font-medium text-emerald-700 dark:text-emerald-400">{item.movie_id}</span>
							{:else if !item.is_dir}
								<span class="text-[0.6875rem] tabular-nums text-muted-foreground" title={formatFullDate(item.mod_time)}>{formatBytes(item.size)}</span>
							{/if}
						</span>
					{/snippet}

					{#if interactive}
						<button
							type="button"
							data-fb-main
							data-path={item.path}
							onclick={(e) => actions.onClick(item, e)}
							title={item.name}
							class="flex w-full cursor-default select-none flex-col items-center rounded-lg p-1 text-left focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
						>
							{@render tile()}
						</button>
						{#if actions.canSelect(item)}
							<button
								type="button"
								role="checkbox"
								aria-checked={ariaChecked(state)}
								aria-busy={state === 'loading'}
								aria-label={item.is_dir ? m.filebrowser_select_folder({ name: item.name }) : m.filebrowser_select_item({ name: item.name })}
								title={item.is_dir ? m.filebrowser_select_folder_hint() : undefined}
								onclick={(e) => actions.onToggle(item, e)}
								class="group/check absolute left-2.5 top-2.5 grid h-6 w-6 place-items-center rounded-md bg-background/90 shadow-sm focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
							>
								<SelectBox {state} />
							</button>
						{/if}
					{:else}
						<div class="flex w-full select-none flex-col items-center p-1 {actions.selectable ? DIMMED : ''}" title={item.name}>
							{@render tile()}
						</div>
					{/if}
				</div>
			{/each}
		</div>
	{/if}
</div>

<style>
	.fb-tile-name {
		display: -webkit-box;
		-webkit-line-clamp: 2;
		line-clamp: 2;
		-webkit-box-orient: vertical;
		overflow: hidden;
		word-break: break-word;
	}
</style>
