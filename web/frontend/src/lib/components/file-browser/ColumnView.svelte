<script lang="ts">
	import { tick, type Snippet } from 'svelte';
	import type { FileInfo } from '$lib/api/types';
	import { formatBytes } from '$lib/utils';
	import { ChevronRight, Check, LoaderCircle } from 'lucide-svelte';
	import * as m from '$lib/paraglide/messages';
	import FileIcon from './FileIcon.svelte';
	import FileThumbnail from './FileThumbnail.svelte';
	import SelectBox from './SelectBox.svelte';
	import { ariaChecked, DIMMED, fileKind, formatFullDate, isVideoFile, selectionTone, type AncestorColumn, type ItemActions } from './file-browser-utils';

	interface Props {
		ancestors: AncestorColumn[];
		currentPath: string;
		items: FileInfo[];
		actions: ItemActions;
		previewItem: FileInfo | null;
		onPreview: (item: FileInfo | null) => void;
		onNavigate: (path: string) => void;
		placeholder?: Snippet;
	}

	let { ancestors, currentPath, items, actions, previewItem, onPreview, onNavigate, placeholder }: Props = $props();

	let scroller: HTMLDivElement | undefined = $state();

	$effect(() => {
		void ancestors.length;
		void currentPath;
		void previewItem;
		tick().then(() => {
			if (scroller) scroller.scrollLeft = scroller.scrollWidth;
		});
	});

	function revealIfActive(node: HTMLElement, active: boolean) {
		const reveal = (isActive: boolean) => {
			if (!isActive) return;
			const column = node.closest<HTMLElement>('[data-fb-column]');
			if (!column) return;
			const top = node.offsetTop;
			const bottom = top + node.offsetHeight;
			if (top < column.scrollTop || bottom > column.scrollTop + column.clientHeight) {
				column.scrollTop = Math.max(0, top - column.clientHeight / 2);
			}
		};
		reveal(active);
		return { update: reveal };
	}

	function handleCurrentClick(item: FileInfo, event: MouseEvent) {
		if (!item.is_dir) onPreview(item);
		if (actions.isInteractive(item)) actions.onClick(item, event);
	}

	function handleAncestorClick(item: FileInfo, event: MouseEvent) {
		if (item.is_dir) onNavigate(item.path);
		else if (actions.isInteractive(item)) actions.onClick(item, event);
	}
</script>

{#snippet row(item: FileInfo, opts: { current: boolean; active: boolean })}
	{@const state = actions.selectState(item)}
	{@const selectable = actions.selectable && actions.canSelect(item)}
	{@const clickable = item.is_dir || actions.isInteractive(item) || opts.current}
	{@const dimmed = !item.is_dir && !actions.isInteractive(item)}
	{@const previewing = opts.current && previewItem?.path === item.path}
	<div
		data-fb-row
		use:revealIfActive={opts.active}
		class="mx-1 flex h-7 items-stretch rounded transition-colors
			{opts.active ? 'bg-accent text-accent-foreground' : state !== 'none' && actions.selectable ? selectionTone(state) : previewing ? 'bg-accent text-accent-foreground' : clickable ? 'hover:bg-accent-soft' : ''}
			{previewing && state !== 'none' ? 'ring-1 ring-inset ring-primary-soft' : ''}"
	>
		{#if actions.selectable}
			{#if selectable}
				<button
					type="button"
					role="checkbox"
					aria-checked={ariaChecked(state)}
					aria-busy={state === 'loading'}
					aria-label={item.is_dir ? m.filebrowser_select_folder({ name: item.name }) : m.filebrowser_select_item({ name: item.name })}
					title={item.is_dir ? m.filebrowser_select_folder_hint() : undefined}
					onclick={(e) => actions.onToggle(item, e)}
					class="group/check grid w-7 shrink-0 place-items-center rounded-l focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring"
				>
					<SelectBox {state} />
				</button>
			{:else}
				<span class="w-7 shrink-0" aria-hidden="true"></span>
			{/if}
		{/if}
		<button
			type="button"
			data-fb-main={opts.current ? '' : undefined}
			data-path={item.path}
			aria-current={opts.active ? 'location' : undefined}
			disabled={!clickable}
			onclick={(e) => (opts.current ? handleCurrentClick(item, e) : handleAncestorClick(item, e))}
			title={item.name}
			class="flex min-w-0 flex-1 cursor-default select-none items-center gap-2 rounded text-left text-[0.8125rem] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring
				{actions.selectable ? 'pl-1 pr-2' : 'px-2'} {dimmed ? DIMMED : ''}"
		>
			<FileIcon {item} class="h-4 w-4" />
			<span class="min-w-0 flex-1 truncate {item.is_dir ? 'font-medium' : ''}">{item.name}</span>
			{#if item.is_dir}
				<ChevronRight class="h-3.5 w-3.5 shrink-0 opacity-60" aria-hidden="true" />
			{/if}
		</button>
	</div>
{/snippet}

<div bind:this={scroller} data-fb-scroll class="flex h-[min(70vh,34rem)] min-h-72 overflow-x-auto overflow-y-hidden">
	{#each ancestors as column (column.path)}
		<div data-fb-column class="relative flex w-56 shrink-0 flex-col overflow-y-auto border-r py-1 sm:w-60" aria-label={column.path}>
			{#if column.status === 'loading'}
				<div class="grid flex-1 place-items-center text-muted-foreground">
					<LoaderCircle class="h-5 w-5 animate-spin" />
				</div>
			{:else}
				<div class="fb-enter">
					{#each column.items as item (item.path)}
						{@render row(item, { current: false, active: item.path === column.activePath })}
					{/each}
				</div>
			{/if}
		</div>
	{/each}

	<div data-fb-column class="relative flex w-56 shrink-0 flex-col overflow-y-auto border-r py-1 sm:w-64" aria-label={currentPath}>
		{#if placeholder}
			{@render placeholder()}
		{:else}
			<div class="fb-enter">
				{#each items as item (item.path)}
					{@render row(item, { current: true, active: false })}
				{/each}
			</div>
		{/if}
	</div>

	{#if previewItem}
		{@const selected = actions.selectState(previewItem) === 'all'}
		{@const canSelect = actions.selectable && actions.canSelect(previewItem)}
		<div class="flex w-72 shrink-0 flex-col gap-4 overflow-y-auto p-4" aria-label={previewItem.name}>
			<div class="relative aspect-[4/3] w-full rounded-lg bg-muted-faint">
				<div class="absolute inset-2">
					{#key previewItem.path}
						<FileThumbnail item={previewItem} size={512} iconClass="h-16 w-16" />
					{/key}
				</div>
			</div>
			<div class="min-w-0">
				<p class="break-words text-sm font-semibold leading-snug">{previewItem.name}</p>
				<p class="mt-0.5 text-xs text-muted-foreground">{fileKind(previewItem)} · {formatBytes(previewItem.size)}</p>
			</div>
			<dl class="grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-1.5 text-xs">
				<dt class="text-muted-foreground">{m.filebrowser_sort_modified()}</dt>
				<dd class="text-right">{formatFullDate(previewItem.mod_time)}</dd>
				{#if previewItem.movie_id}
					<dt class="text-muted-foreground">{m.filebrowser_movie_id()}</dt>
					<dd class="text-right font-mono font-medium text-emerald-700 dark:text-emerald-400">{previewItem.movie_id}</dd>
				{/if}
			</dl>
			{#if canSelect && isVideoFile(previewItem.name)}
				<button
					type="button"
					onclick={(e) => actions.onToggle(previewItem!, e)}
					aria-pressed={selected}
					class="inline-flex h-8 items-center justify-center gap-1.5 rounded-md border text-sm font-medium transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring
						{selected ? 'border-primary bg-primary text-primary-foreground hover:bg-primary/90' : 'border-input hover:bg-accent'}"
				>
					{#if selected}<Check class="h-4 w-4" />{m.filebrowser_preview_selected()}{:else}{m.filebrowser_preview_select()}{/if}
				</button>
			{/if}
		</div>
	{/if}
</div>
