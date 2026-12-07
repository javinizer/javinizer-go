<script lang="ts">
	import * as m from '$lib/paraglide/messages';
	import { MediaQuery, SvelteSet } from 'svelte/reactivity';
	import { slide } from 'svelte/transition';
	import { ChevronRight, Film, Folder, FolderCheck, ListChecks, LoaderCircle, SquareCheck, WandSparkles, X } from 'lucide-svelte';
	import { baseName, dirName } from '$lib/components/file-browser/file-browser-utils';

	interface Props {
		files: string[];
		movieIds: ReadonlyMap<string, string>;
		pendingFolders?: number;
		onRemove: (paths: string[]) => void;
		onClear: () => void;
		class?: string;
	}

	let { files, movieIds, pendingFolders = 0, onRemove, onClear, class: className = '' }: Props = $props();

	const reducedMotion = new MediaQuery('(prefers-reduced-motion: reduce)');
	const ms = (duration: number) => (reducedMotion.current ? 0 : duration);

	const collator = new Intl.Collator(undefined, { numeric: true, sensitivity: 'base' });

	const groups = $derived.by(() => {
		const byDir = new Map<string, string[]>();
		for (const file of files) {
			const dir = dirName(file);
			const list = byDir.get(dir);
			if (list) list.push(file);
			else byDir.set(dir, [file]);
		}
		return [...byDir.entries()]
			.sort(([a], [b]) => collator.compare(a, b))
			.map(([dir, list]) => ({
				dir,
				name: baseName(dir) || dir,
				files: list.sort((a, b) => collator.compare(baseName(a), baseName(b))),
			}));
	});

	const COLLAPSE_OVER = 12;
	const toggled = new SvelteSet<string>();
	function isCollapsed(dir: string, count: number) {
		const byDefault = groups.length > 1 && count > COLLAPSE_OVER;
		return toggled.has(dir) ? !byDefault : byDefault;
	}
	function toggleGroup(dir: string) {
		if (toggled.has(dir)) toggled.delete(dir);
		else toggled.add(dir);
	}
</script>

<section aria-labelledby="selection-title" class="flex min-h-0 flex-col overflow-hidden rounded-lg border bg-card shadow-sm {className}">
	<header class="flex items-center gap-2 border-b bg-muted-faint px-3 py-2.5">
		<ListChecks class="h-4 w-4 shrink-0 text-primary" aria-hidden="true" />
		<h2 id="selection-title" class="text-sm font-semibold">{m.browse_selection_title()}</h2>
		{#if files.length > 0}
			<span class="rounded-full bg-primary px-2 py-px text-[0.6875rem] font-semibold tabular-nums text-primary-foreground" aria-live="polite">
				{m.browse_selection_count({ count: files.length })}
			</span>
			<button
				type="button"
				onclick={onClear}
				class="ml-auto rounded px-2 py-1 text-xs font-medium text-muted-foreground transition-colors hover:bg-destructive-soft hover:text-destructive focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
			>
				{m.browse_clear_all()}
			</button>
		{/if}
	</header>

	{#if pendingFolders > 0}
		<p role="status" class="flex items-center gap-2 border-b bg-primary-faint px-3 py-2 text-xs text-muted-foreground" transition:slide={{ duration: ms(150) }}>
			<LoaderCircle class="h-3.5 w-3.5 shrink-0 animate-spin text-primary" aria-hidden="true" />
			{m.browse_selection_searching({ count: pendingFolders })}
		</p>
	{/if}

	{#if files.length === 0}
		<div class="px-4 py-6">
			<p class="text-sm font-medium">{m.browse_selection_empty_title()}</p>
			<ul class="mt-3 space-y-2.5 text-xs text-muted-foreground">
				<li class="flex gap-2.5"><SquareCheck class="mt-px h-4 w-4 shrink-0 text-primary" aria-hidden="true" /><span>{m.browse_selection_hint_files()}</span></li>
				<li class="flex gap-2.5"><FolderCheck class="mt-px h-4 w-4 shrink-0 text-primary" aria-hidden="true" /><span>{m.browse_selection_hint_folders()}</span></li>
				<li class="flex gap-2.5"><WandSparkles class="mt-px h-4 w-4 shrink-0 text-primary" aria-hidden="true" /><span>{m.browse_selection_hint_auto()}</span></li>
			</ul>
		</div>
	{:else}
		<ul class="min-h-0 flex-1 overflow-y-auto py-1" aria-label={m.browse_selection_title()}>
			{#each groups as group (group.dir)}
				{@const collapsed = isCollapsed(group.dir, group.files.length)}
				<li class="group/folder">
					<div class="flex items-center gap-1 px-1.5 pt-1">
						<button
							type="button"
							onclick={() => toggleGroup(group.dir)}
							aria-expanded={!collapsed}
							title={group.dir}
							class="flex min-w-0 flex-1 items-center gap-1.5 rounded px-1 py-1 text-left transition-colors hover:bg-accent-soft focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
						>
							<ChevronRight class="h-3.5 w-3.5 shrink-0 text-muted-foreground transition-transform {collapsed ? '' : 'rotate-90'}" aria-hidden="true" />
							<Folder class="h-4 w-4 shrink-0 text-amber-500" aria-hidden="true" />
							<span class="min-w-0 flex-1">
								<span class="block truncate text-[0.8125rem] font-medium">{group.name}</span>
								<span class="sel-path block truncate font-mono text-[0.6875rem] text-muted-foreground"><bdi>{group.dir}</bdi></span>
							</span>
							<span class="shrink-0 rounded bg-muted px-1.5 text-[0.6875rem] tabular-nums text-muted-foreground">{group.files.length}</span>
						</button>
						<button
							type="button"
							onclick={() => onRemove(group.files)}
							aria-label={m.browse_selection_remove_folder({ count: group.files.length, folder: group.name })}
							title={m.browse_selection_remove_folder({ count: group.files.length, folder: group.name })}
							class="sel-remove grid h-8 w-8 shrink-0 place-items-center rounded text-muted-foreground transition-colors hover:bg-destructive-soft hover:text-destructive focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
						>
							<X class="h-3.5 w-3.5" aria-hidden="true" />
						</button>
					</div>
					{#if !collapsed}
						<ul class="pb-1 pl-6 pr-1.5" transition:slide={{ duration: ms(140) }}>
							{#each group.files as file (file)}
								{@const id = movieIds.get(file)}
								<li class="group/file flex items-center gap-2 rounded py-0.5 pl-2 pr-0.5 hover:bg-accent-soft">
									<Film class="h-3.5 w-3.5 shrink-0 text-muted-foreground" aria-hidden="true" />
									<span class="min-w-0 flex-1 truncate text-[0.8125rem]" title={file}>{baseName(file)}</span>
									{#if id}
										<span class="shrink-0 rounded border border-emerald-500/30 bg-emerald-500/10 px-1.5 py-px font-mono text-[0.625rem] font-medium text-emerald-700 dark:text-emerald-400">{id}</span>
									{/if}
									<button
										type="button"
										onclick={() => onRemove([file])}
										aria-label={m.browse_selection_remove_file({ name: baseName(file) })}
										title={m.browse_remove_file()}
										class="sel-remove grid h-7 w-7 shrink-0 place-items-center rounded text-muted-foreground transition-colors hover:bg-destructive-soft hover:text-destructive focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
									>
										<X class="h-3.5 w-3.5" aria-hidden="true" />
									</button>
								</li>
							{/each}
						</ul>
					{/if}
				</li>
			{/each}
		</ul>
	{/if}
</section>

<style>
	/* Truncate long folder paths from the left so the meaningful tail stays visible. */
	.sel-path {
		direction: rtl;
		text-align: left;
	}
	.sel-path bdi {
		direction: ltr;
		unicode-bidi: isolate;
	}
	@media (hover: hover) and (pointer: fine) {
		.sel-remove {
			opacity: 0;
		}
		:global(.group\/folder:hover) > div > .sel-remove,
		:global(.group\/file:hover) > .sel-remove,
		.sel-remove:focus-visible {
			opacity: 1;
		}
	}
</style>
