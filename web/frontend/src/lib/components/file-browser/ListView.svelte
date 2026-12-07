<script lang="ts">
	import type { Snippet } from 'svelte';
	import type { FileInfo } from '$lib/api/types';
	import { formatBytes } from '$lib/utils';
	import { ArrowUp, ArrowDown, ChevronRight } from 'lucide-svelte';
	import * as m from '$lib/paraglide/messages';
	import FileIcon from './FileIcon.svelte';
	import SelectBox from './SelectBox.svelte';
	import {
		ariaChecked,
		DIMMED,
		selectionTone,
		fileKind,
		formatFileDate,
		formatFullDate,
		type ItemActions,
		type SortDirection,
		type SortField
	} from './file-browser-utils';

	interface Props {
		items: FileInfo[];
		actions: ItemActions;
		sortField: SortField;
		sortDirection: SortDirection;
		onSort: (field: SortField) => void;
		headerChecked: boolean | 'mixed';
		headerDisabled: boolean;
		onHeaderToggle: () => void;
		placeholder?: Snippet;
	}

	let {
		items,
		actions,
		sortField,
		sortDirection,
		onSort,
		headerChecked,
		headerDisabled,
		onHeaderToggle,
		placeholder
	}: Props = $props();
</script>

{#snippet sortHeader(field: SortField, label: string, align: 'left' | 'right' = 'left')}
	<button
		type="button"
		onclick={() => onSort(field)}
		class="group/sort flex h-full w-full min-w-0 items-center gap-1 px-2 transition-colors hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring
			{align === 'right' ? 'justify-end text-right' : ''}
			{sortField === field ? 'text-foreground' : ''}"
	>
		<span class="truncate">{label}</span>
		{#if sortField === field}
			{#if sortDirection === 'asc'}
				<ArrowUp class="h-3 w-3 shrink-0 text-primary" />
			{:else}
				<ArrowDown class="h-3 w-3 shrink-0 text-primary" />
			{/if}
		{:else}
			<ArrowUp class="h-3 w-3 shrink-0 opacity-0 transition-opacity group-hover/sort:opacity-40" />
		{/if}
	</button>
{/snippet}

<div data-fb-scroll class="fb-grid relative max-h-[70vh] overflow-y-auto {actions.selectable ? '' : 'fb-picker'}">
	<div class="fb-row sticky top-0 z-10 h-8 border-b bg-card text-xs font-medium text-muted-foreground">
		{#if actions.selectable}
			<button
				type="button"
				role="checkbox"
				aria-checked={headerChecked === 'mixed' ? 'mixed' : headerChecked ? 'true' : 'false'}
				aria-label={m.filebrowser_select_visible()}
				title={m.filebrowser_select_visible()}
				disabled={headerDisabled}
				onclick={onHeaderToggle}
				class="group/check grid h-full place-items-center disabled:opacity-40"
			>
				<SelectBox state={headerChecked === 'mixed' ? 'partial' : headerChecked ? 'all' : 'none'} />
			</button>
		{/if}
		<div class="fb-main h-full">
			{@render sortHeader('name', m.filebrowser_sort_name())}
			<div class="hidden h-full sm:block">{@render sortHeader('mod_time', m.filebrowser_sort_modified())}</div>
			<div class="hidden h-full sm:block">{@render sortHeader('size', m.filebrowser_sort_size(), 'right')}</div>
			<div class="hidden h-full items-center px-2 sm:flex">{m.filebrowser_col_kind()}</div>
		</div>
		{#if actions.selectable}<span></span>{/if}
	</div>

	{#if placeholder}
		{@render placeholder()}
	{:else}
		<div class="fb-enter py-0.5">
			{#each items as item (item.path)}
				{@const interactive = actions.isInteractive(item)}
				{@const state = actions.selectState(item)}
				<div
					data-fb-row
					class="fb-row group/row mx-1 min-h-10 select-none rounded-md transition-colors sm:min-h-9
						{state !== 'none' && actions.selectable ? selectionTone(state) : interactive ? 'hover:bg-accent-soft' : ''}
						{interactive ? '' : DIMMED}"
				>
					{#if actions.selectable}
						{#if actions.canSelect(item)}
							<button
								type="button"
								role="checkbox"
								aria-checked={ariaChecked(state)}
								aria-busy={state === 'loading'}
								aria-label={item.is_dir ? m.filebrowser_select_folder({ name: item.name }) : m.filebrowser_select_item({ name: item.name })}
								title={item.is_dir ? m.filebrowser_select_folder_hint() : undefined}
								onclick={(e) => actions.onToggle(item, e)}
								class="group/check grid h-full min-h-10 place-items-center rounded-l-md focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring sm:min-h-9"
							>
								<SelectBox {state} />
							</button>
						{:else}
							<span></span>
						{/if}
					{/if}

					{#snippet cells()}
						<span class="flex min-w-0 items-center gap-2.5 px-2 py-1.5">
							<FileIcon {item} />
							<span class="min-w-0 flex-1">
								<span class="flex min-w-0 items-center gap-2">
									<span class="truncate text-sm {item.is_dir ? 'font-medium' : ''}" title={item.name}>{item.name}</span>
									{#if item.movie_id}
										<span class="shrink-0 rounded border border-emerald-500/30 bg-emerald-500/10 px-1.5 py-px font-mono text-[0.6875rem] font-medium text-emerald-700 dark:text-emerald-400">{item.movie_id}</span>
									{/if}
								</span>
								<span class="block truncate text-xs text-muted-foreground sm:hidden">
									{item.is_dir ? '' : `${formatBytes(item.size)} · `}{formatFileDate(item.mod_time)}
								</span>
							</span>
						</span>
						<span class="hidden truncate px-2 text-xs tabular-nums text-muted-foreground sm:block" title={formatFullDate(item.mod_time)}>{formatFileDate(item.mod_time)}</span>
						<span class="hidden truncate px-2 text-right text-xs tabular-nums text-muted-foreground sm:block">{item.is_dir ? '—' : formatBytes(item.size)}</span>
						<span class="hidden truncate px-2 text-xs text-muted-foreground sm:block">{fileKind(item)}</span>
					{/snippet}

					{#if interactive}
						<button
							type="button"
							data-fb-main
							data-path={item.path}
							onclick={(e) => actions.onClick(item, e)}
							class="fb-main h-full cursor-default text-left focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring {actions.selectable ? '' : 'rounded-md'}"
						>
							{@render cells()}
						</button>
					{:else}
						<div class="fb-main h-full">
							{@render cells()}
						</div>
					{/if}

					{#if actions.selectable}
						{#if item.is_dir}
							<button
								type="button"
								onclick={() => actions.onOpen(item)}
								aria-label={m.filebrowser_open_folder()}
								title={m.filebrowser_open_folder()}
								class="grid h-full min-h-10 place-items-center rounded-r-md text-muted-foreground opacity-60 transition-opacity hover:bg-accent hover:text-foreground hover:opacity-100 focus-visible:opacity-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring group-hover/row:opacity-100 sm:min-h-9"
							>
								<ChevronRight class="h-4 w-4" />
							</button>
						{:else}
							<span></span>
						{/if}
					{/if}
				</div>
			{/each}
		</div>
	{/if}
</div>

<style>
	.fb-grid {
		--fb-cols: 2.5rem minmax(0, 1fr) 2.25rem;
	}
	.fb-grid.fb-picker {
		--fb-cols: minmax(0, 1fr);
	}
	@media (min-width: 640px) {
		.fb-grid {
			--fb-cols: 2.5rem minmax(0, 1fr) 8.5rem 5.5rem 5.5rem 2.25rem;
		}
		.fb-grid.fb-picker {
			--fb-cols: minmax(0, 1fr) 8.5rem 5.5rem 5.5rem;
		}
	}
	.fb-grid :global(.fb-row) {
		display: grid;
		grid-template-columns: var(--fb-cols);
		align-items: stretch;
	}
	.fb-grid :global(.fb-main) {
		display: grid;
		grid-column: 2 / -2;
		grid-template-columns: subgrid;
		align-items: center;
	}
	.fb-grid.fb-picker :global(.fb-main) {
		grid-column: 1 / -1;
	}
</style>
