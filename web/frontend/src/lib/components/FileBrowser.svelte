<script lang="ts">
	import { onDestroy, tick, untrack } from 'svelte';
	import { SvelteMap } from 'svelte/reactivity';
	import { apiClient } from '$lib/api/client';
	import { getErrorMessage } from '$lib/utils';
	import { pruneStaleFileSelections } from '$lib/utils/file-selection';
	import { buildPathUp, isRootPath } from '$lib/utils/path';
	import type { FileInfo, BrowseResponse } from '$lib/api/types';
	import {
		Folder,
		HardDrive,
		RefreshCw,
		Square,
		SquareCheck,
		WandSparkles,
		Search,
		X,
		ArrowLeft,
		ArrowRight,
		ArrowUp,
		ArrowDown,
		ChevronRight,
		Pencil,
		LoaderCircle,
		List,
		Columns3,
		LayoutGrid,
		ImageIcon
	} from 'lucide-svelte';
	import Button from './ui/Button.svelte';
	import Card from './ui/Card.svelte';
	import PathInput from './PathInput.svelte';
	import ListView from './file-browser/ListView.svelte';
	import ColumnView from './file-browser/ColumnView.svelte';
	import GridView from './file-browser/GridView.svelte';
	import {
		breadcrumbsFor,
		isVideoFile,
		type AutoSelectRequest,
		type FolderSelection,
		type SelectState,
		sortForColumn,
		type AncestorColumn,
		type ItemActions,
		type SortDirection,
		type SortField,
		type ViewMode
	} from './file-browser/file-browser-utils';
	import * as m from '$lib/paraglide/messages';

	interface Props {
		initialPath?: string;
		selectedFiles?: string[];
		onFileSelect?: (files: string[]) => void;
		onPathChange?: (path: string) => void;
		multiSelect?: boolean;
		folderOnly?: boolean;
		showEntryFilter?: boolean;
		folderSelection?: FolderSelection;
		onAutoSelect?: (request: AutoSelectRequest) => void;
		autoSelecting?: boolean;
		includeSubfolders?: boolean;
		onItemsLoad?: (items: FileInfo[]) => void;
		whitelistPaths?: string[];
		scope?: 'operation' | 'configure';
		initialData?: BrowseResponse;
	}

	let {
		initialPath = '',
		selectedFiles: externalSelectedFiles = $bindable([]),
		onFileSelect,
		onPathChange,
		multiSelect = true,
		folderOnly = false,
		showEntryFilter = false,
		folderSelection,
		onAutoSelect,
		autoSelecting = false,
		includeSubfolders = $bindable(false),
		onItemsLoad,
		whitelistPaths = [],
		scope = 'operation',
		initialData,
	}: Props = $props();

	let currentPath = $state(untrack(() => initialData?.current_path ?? initialPath));
	let parentPath = $state(untrack(() => initialData?.parent_path ?? ''));
	let items: FileInfo[] = $state(untrack(() => initialData?.items ?? []));

	let selectedFilesSet = $derived(new Set(externalSelectedFiles));
	let loading = $state(untrack(() => initialData === undefined && initialPath !== ''));
	let error = $state<string | null>(null);
	let filterText = $state('');
	const ENTRY_FILTER_STORAGE_KEY = 'javinizer_filebrowser_entry_filter';
	let entryFilter = $state<'all' | 'files' | 'folders'>(untrack(() => loadEntryFilter()));

	function loadEntryFilter(): 'all' | 'files' | 'folders' {
		if (!showEntryFilter) return 'all';
		try {
			const stored = localStorage.getItem(ENTRY_FILTER_STORAGE_KEY);
			if (stored === 'files' || stored === 'folders') return stored;
		} catch {}
		return 'all';
	}

	$effect(() => {
		if (!showEntryFilter) return;
		try { localStorage.setItem(ENTRY_FILTER_STORAGE_KEY, entryFilter); } catch {}
	});

	let pathInputValue = $state(untrack(() => initialData?.current_path ?? initialPath));
	let skipInitialBrowse = untrack(() => initialData !== undefined);
	let editingPath = $state(false);
	let addressEl: HTMLDivElement | undefined = $state();
	let crumbsEl: HTMLDivElement | undefined = $state();
	let listEl: HTMLDivElement | undefined = $state();
	const showPathInput = $derived(!folderOnly || editingPath || !currentPath);

	let backStack = $state<string[]>([]);
	let forwardStack = $state<string[]>([]);
	type NavKind = 'push' | 'back' | 'forward' | 'none';

	const VIEW_STORAGE_KEY = untrack(() => folderOnly ? 'javinizer_filebrowser_view_picker' : 'javinizer_filebrowser_view');
	const TILE_STORAGE_KEY = 'javinizer_filebrowser_tile_size';
	const TILE_MIN = 96;
	const TILE_MAX = 240;
	const availableViews = $derived<ViewMode[]>(folderOnly ? ['list', 'columns'] : ['list', 'columns', 'grid']);
	let viewMode = $state<ViewMode>(untrack(() => loadViewMode()));
	let tileSize = $state(untrack(() => loadTileSize()));
	let previewItem = $state<FileInfo | null>(null);

	function loadViewMode(): ViewMode {
		try {
			const stored = localStorage.getItem(VIEW_STORAGE_KEY);
			if (stored === 'list' || stored === 'columns' || (stored === 'grid' && !folderOnly)) return stored;
		} catch {}
		return 'list';
	}

	function loadTileSize(): number {
		try {
			const stored = Number(localStorage.getItem(TILE_STORAGE_KEY));
			if (stored >= TILE_MIN && stored <= TILE_MAX) return stored;
		} catch {}
		return 144;
	}

	function setViewMode(mode: ViewMode) {
		viewMode = mode;
		previewItem = null;
		try { localStorage.setItem(VIEW_STORAGE_KEY, mode); } catch {}
	}

	function setTileSize(size: number) {
		tileSize = size;
		try { localStorage.setItem(TILE_STORAGE_KEY, String(size)); } catch {}
	}

	$effect(() => {
		if (!initialData) return;
		const pruned = pruneStaleFileSelections(
			externalSelectedFiles, initialData.current_path, initialData.items
		);
		if (pruned.length !== externalSelectedFiles.length) {
			untrack(() => {
				externalSelectedFiles = pruned;
				onFileSelect?.(pruned);
			});
		}
	});

	// Sync path state when initialPath changes
	$effect(() => {
		if (initialPath && !currentPath) {
			currentPath = initialPath;
			pathInputValue = initialPath;
		}
	});

	let anchorFilePath: string | null = $state(null);

	// Sort state
	const SORT_STORAGE_KEY = 'javinizer_filebrowser_sort';
	let sortField = $state<SortField>('name');
	let sortDirection = $state<SortDirection>('asc');

	function loadSortFromStorage() {
		try {
			const stored = sessionStorage.getItem(SORT_STORAGE_KEY);
			if (stored) {
				const parsed = JSON.parse(stored);
				if (parsed.field === 'name' || parsed.field === 'mod_time' || parsed.field === 'size') {
					sortField = parsed.field;
				}
				if (parsed.direction === 'asc' || parsed.direction === 'desc') {
					sortDirection = parsed.direction;
				}
			}
		} catch {}
	}

	function saveSortToStorage() {
		try {
			sessionStorage.setItem(SORT_STORAGE_KEY, JSON.stringify({ field: sortField, direction: sortDirection }));
		} catch {}
	}

	loadSortFromStorage();

	let currentPage = $state(1);
	const PAGE_SIZE = 100;

	// Filter and sort items
	const sortedAndFilteredItems = $derived.by(() => {
		let result = items.filter((item) =>
			!showEntryFilter || folderOnly || entryFilter === 'all' ||
			(entryFilter === 'folders' ? item.is_dir : !item.is_dir)
		);
		if (filterText.trim()) {
			const search = filterText.toLowerCase();
			result = result.filter((item) => item.name.toLowerCase().includes(search));
		}

		return [...result].sort((a, b) => {
			if (a.is_dir && !b.is_dir) return -1;
			if (!a.is_dir && b.is_dir) return 1;

			let comparison = 0;
			switch (sortField) {
				case 'name':
					comparison = a.name.localeCompare(b.name, undefined, { numeric: true, sensitivity: 'base' });
					break;
				case 'mod_time':
					comparison = new Date(a.mod_time).getTime() - new Date(b.mod_time).getTime();
					break;
				case 'size':
					comparison = a.size - b.size;
					break;
			}

			return sortDirection === 'asc' ? comparison : -comparison;
		});
	});

	const pagedItems = $derived.by(() => {
		const start = (currentPage - 1) * PAGE_SIZE;
		return sortedAndFilteredItems.slice(start, start + PAGE_SIZE);
	});

	const totalPages = $derived(Math.max(1, Math.ceil(sortedAndFilteredItems.length / PAGE_SIZE)));

	$effect(() => {
		filterText;
		entryFilter;
		currentPage = 1;
	});

	function toggleSort(field: SortField) {
		if (sortField === field) {
			sortDirection = sortDirection === 'asc' ? 'desc' : 'asc';
		} else {
			sortField = field;
			sortDirection = field === 'name' ? 'asc' : 'desc';
		}
		saveSortToStorage();
	}

	function autoSelect() {
		if (!currentPath) return;
		const visibleFiles = sortedAndFilteredItems.filter((f) => !f.is_dir);
		onAutoSelect?.({ path: currentPath, recursive: includeSubfolders, visibleFiles, filter: filterText });
	}

	untrack(() => { if (initialData) onItemsLoad?.(initialData.items); });

	// Watch for changes to initialPath and browse when it's set
	$effect(() => {
		if (!initialPath) return;
		if (skipInitialBrowse) {
			skipInitialBrowse = false;
			return;
		}
		const path = initialPath;
		untrack(() => browse(path, 'none'));
	});

	let browseRequest = 0;
	onDestroy(() => { browseRequest++; });

	async function browse(path: string, nav: NavKind = 'push') {
		const request = ++browseRequest;
		const from = currentPath;
		loading = true;
		error = null;
		filterText = '';
		try {
			const response: BrowseResponse = await apiClient.browse({ path: path || '/', scope });
			if (request !== browseRequest) return;
			if (nav === 'back') {
				backStack = backStack.slice(0, -1);
				if (from) forwardStack = [...forwardStack, from];
			} else if (nav === 'forward') {
				forwardStack = forwardStack.slice(0, -1);
				if (from) backStack = [...backStack, from];
			} else if (nav === 'push' && from && response.current_path !== from) {
				backStack = [...backStack, from];
				forwardStack = [];
			}
			currentPath = response.current_path;
			parentPath = response.parent_path || '';
			pathInputValue = response.current_path;
			onPathChange?.(currentPath);
			items = response.items;
			onItemsLoad?.(response.items);
			currentPage = 1;
			previewItem = null;
			resetScroll();

			const pruned = pruneStaleFileSelections(
				externalSelectedFiles, response.current_path, items
			);
			if (pruned.length !== externalSelectedFiles.length) {
				externalSelectedFiles = pruned;
				onFileSelect?.(externalSelectedFiles);
			}
		} catch (e) {
			if (request !== browseRequest) return;
			const msg = getErrorMessage(e, m.filebrowser_browse_failed());
			if (scope === 'operation' && (msg.includes('allowed directories') || msg.includes('403'))) {
				error = m.common_path_outside_allowed();
			} else {
				error = msg;
			}
		} finally {
			if (request === browseRequest) loading = false;
		}
	}

	function goBack() {
		const target = backStack.at(-1);
		if (target) browse(target, 'back');
	}

	function goForward() {
		const target = forwardStack.at(-1);
		if (target) browse(target, 'forward');
	}

	function goUp() {
		browse(buildPathUp(currentPath, parentPath));
	}

	function refresh() {
		clearColumnCache();
		browse(currentPath, 'none');
	}

	function resetScroll() {
		listEl?.querySelectorAll<HTMLElement>('[data-fb-scroll]').forEach((el) => { el.scrollTop = 0; });
	}

	function openFolder(item: FileInfo) {
		browse(item.path);
	}

	const crumbs = $derived(breadcrumbsFor(currentPath));

	$effect(() => {
		void crumbs;
		void showPathInput;
		tick().then(() => {
			if (crumbsEl) crumbsEl.scrollLeft = crumbsEl.scrollWidth;
		});
	});

	async function startEditingPath() {
		pathInputValue = currentPath;
		editingPath = true;
		await tick();
		const input = addressEl?.querySelector('input');
		input?.focus();
		input?.select();
	}

	function stopEditingPath() {
		editingPath = false;
		pathInputValue = currentPath;
	}

	function handleAddressNavigate(path: string) {
		if (!path) return;
		browse(path);
		if (!/[\\/]$/.test(path)) editingPath = false;
	}

	function handleAddressFocusOut(event: FocusEvent) {
		const next = event.relatedTarget as Node | null;
		if (next && addressEl?.contains(next)) return;
		// Browsers also fire focusout (relatedTarget = null) when the focused pencil button is
		// removed while swapping in the input, so judge by where focus actually lands.
		setTimeout(() => {
			if (!editingPath) return;
			const active = document.activeElement;
			if (active && active !== document.body && addressEl?.contains(active)) return;
			stopEditingPath();
		}, 0);
	}

	function handleAddressKeydown(event: KeyboardEvent) {
		if (event.key === 'Escape' && editingPath) {
			stopEditingPath();
		}
	}

	function getFilePathsSorted(): string[] {
		return sortedAndFilteredItems
			.filter((i) => !i.is_dir && isVideoFile(i.name))
			.map((i) => i.path);
	}

	const canSelectFolders = $derived(!!folderSelection && !folderOnly);

	function handleItemClick(item: FileInfo, event: MouseEvent) {
		if (item.is_dir) {
			const modified = event.shiftKey || event.ctrlKey || event.metaKey;
			if (modified && canSelectFolders) folderSelection!.toggle(item);
			else openFolder(item);
			return;
		}
		selectVideo(item, event);
	}

	function handleItemToggle(item: FileInfo, event: MouseEvent | KeyboardEvent) {
		if (item.is_dir) {
			if (canSelectFolders) folderSelection!.toggle(item);
			return;
		}
		selectVideo(item, event);
	}

	function selectVideo(item: FileInfo, event: MouseEvent | KeyboardEvent) {
		if (folderOnly || !isVideoFile(item.name)) return;
		if (multiSelect && event.shiftKey && anchorFilePath !== null) {
			const filePaths = getFilePathsSorted();
			const anchorIdx = filePaths.indexOf(anchorFilePath);
			const clickedIdx = filePaths.indexOf(item.path);
			if (anchorIdx >= 0 && clickedIdx >= 0) {
				const rangePaths = filePaths.slice(Math.min(anchorIdx, clickedIdx), Math.max(anchorIdx, clickedIdx) + 1);
				externalSelectedFiles = [...new Set([...externalSelectedFiles, ...rangePaths])];
				onFileSelect?.(externalSelectedFiles);
			} else {
				toggleFileSelection(item.path);
			}
		} else {
			toggleFileSelection(item.path);
		}
		anchorFilePath = item.path;
	}

	function toggleFileSelection(path: string) {
		if (multiSelect) {
			if (selectedFilesSet.has(path)) {
				externalSelectedFiles = externalSelectedFiles.filter(f => f !== path);
			} else {
				externalSelectedFiles = [...externalSelectedFiles, path];
			}
		} else {
			externalSelectedFiles = [path];
		}
		onFileSelect?.(externalSelectedFiles);
	}

	function selectAll() {
		const allFiles = getFilePathsSorted();
		externalSelectedFiles = [...new Set([...externalSelectedFiles, ...allFiles])];
		if (allFiles.length > 0) anchorFilePath = allFiles[0];
		onFileSelect?.(externalSelectedFiles);
	}

	function selectNone() {
		const visiblePaths = new Set(getFilePathsSorted());
		externalSelectedFiles = externalSelectedFiles.filter(f => !visiblePaths.has(f));
		anchorFilePath = null;
		onFileSelect?.(externalSelectedFiles);
	}

	// Derived state for file counts (based on filtered items)
	const fileCount = $derived(sortedAndFilteredItems.filter((item) => !item.is_dir).length);
	const folderCount = $derived(sortedAndFilteredItems.filter((item) => item.is_dir).length);

	const selectableFileCount = $derived(sortedAndFilteredItems.filter((i) => !i.is_dir && isVideoFile(i.name)).length);

	const visibleSelectedCount = $derived(
		sortedAndFilteredItems.filter((i) => !i.is_dir && isVideoFile(i.name) && selectedFilesSet.has(i.path)).length
	);
	const allVisibleSelected = $derived(selectableFileCount > 0 && visibleSelectedCount >= selectableFileCount);

	function toggleSelectAllVisible() {
		if (allVisibleSelected) selectNone();
		else selectAll();
	}

	function clearFilter() {
		filterText = '';
		entryFilter = 'all';
		currentPage = 1;
	}

	function focusRow(index: number) {
		const rows = listEl ? Array.from(listEl.querySelectorAll<HTMLElement>('[data-fb-main]')) : [];
		if (rows.length === 0) return;
		rows[Math.max(0, Math.min(rows.length - 1, index))].focus();
	}

	function gridColumnCount(rows: HTMLElement[]): number {
		if (rows.length === 0) return 1;
		const top = rows[0].getBoundingClientRect().top;
		const perRow = rows.findIndex((row) => row.getBoundingClientRect().top !== top);
		return perRow > 0 ? perRow : rows.length;
	}

	function handleListKeydown(event: KeyboardEvent) {
		const target = event.target as HTMLElement;
		const main = target.closest<HTMLElement>('[data-fb-row]')?.querySelector<HTMLElement>('[data-fb-main]');
		const rows = listEl ? Array.from(listEl.querySelectorAll<HTMLElement>('[data-fb-main]')) : [];
		const index = main ? rows.indexOf(main) : -1;
		const path = main?.dataset.path;
		const item = path ? sortedAndFilteredItems.find((i) => i.path === path) : undefined;
		const step = viewMode === 'grid' ? gridColumnCount(rows) : 1;
		switch (event.key) {
			case 'ArrowDown':
				event.preventDefault();
				focusRow(index + step);
				break;
			case 'ArrowUp':
				event.preventDefault();
				focusRow(index - step);
				break;
			case 'ArrowRight':
				if (viewMode === 'grid') {
					event.preventDefault();
					focusRow(index + 1);
				} else if (viewMode === 'columns' && item?.is_dir) {
					event.preventDefault();
					openFolder(item);
				}
				break;
			case 'ArrowLeft':
				if (viewMode === 'grid') {
					event.preventDefault();
					focusRow(index - 1);
				} else if (viewMode === 'columns' && !isRootPath(currentPath)) {
					event.preventDefault();
					goUp();
				}
				break;
			case 'Home':
				event.preventDefault();
				focusRow(0);
				break;
			case 'End':
				event.preventDefault();
				focusRow(rows.length - 1);
				break;
			case ' ':
				if (item && itemActions.selectable && itemActions.canSelect(item)) {
					event.preventDefault();
					handleItemToggle(item, event);
				}
				break;
			case 'Enter': {
				if (item?.is_dir && !folderOnly) {
					event.preventDefault();
					openFolder(item);
				}
				break;
			}
			case 'Backspace':
				if (!isRootPath(currentPath)) {
					event.preventDefault();
					goUp();
				}
				break;
		}
	}

	function handleRootKeydown(event: KeyboardEvent) {
		if (!event.altKey) return;
		const target = event.target as HTMLElement;
		if (target.tagName === 'INPUT' || target.tagName === 'SELECT' || target.tagName === 'TEXTAREA') return;
		if (event.key === 'ArrowLeft' && backStack.length > 0) {
			event.preventDefault();
			goBack();
		} else if (event.key === 'ArrowRight' && forwardStack.length > 0) {
			event.preventDefault();
			goForward();
		} else if (event.key === 'ArrowUp' && !isRootPath(currentPath)) {
			event.preventDefault();
			goUp();
		}
	}

	const selectable = $derived(!folderOnly);

	const itemActions: ItemActions = {
		get selectable() { return selectable; },
		canSelect: (item) => (item.is_dir ? canSelectFolders : !folderOnly && isVideoFile(item.name)),
		selectState: (item): SelectState => {
			if (item.is_dir) return canSelectFolders ? folderSelection!.state(item.path) : 'none';
			return selectedFilesSet.has(item.path) ? 'all' : 'none';
		},
		isInteractive: (item) => item.is_dir || (!folderOnly && isVideoFile(item.name)),
		onClick: (item, event) => handleItemClick(item, event),
		onToggle: (item, event) => handleItemToggle(item, event),
		onOpen: (item) => openFolder(item),
	};

	const MAX_ANCESTOR_COLUMNS = 6;
	type CachedColumn = { status: 'loading' | 'ready' | 'error'; items: FileInfo[] };
	const columnCache = new SvelteMap<string, CachedColumn>();

	const ancestorPaths = $derived.by(() => {
		if (viewMode !== 'columns') return [] as string[];
		return crumbs.slice(0, -1).map((c) => c.path).slice(-MAX_ANCESTOR_COLUMNS);
	});

	const pendingColumns = new Set<string>();
	const refreshedStaleColumns = new Set<string>();
	$effect(() => {
		const missing = ancestorPaths.filter((path) => !columnCache.has(path));
		const stale = ancestorPaths.filter((path, i) => {
			const entry = columnCache.get(path);
			const next = ancestorPaths[i + 1] ?? currentPath;
			return entry?.status === 'ready' && !refreshedStaleColumns.has(path) && !entry.items.some((it) => it.path === next);
		});
		untrack(() => {
			stale.forEach((path) => refreshedStaleColumns.add(path));
			[...missing, ...stale].forEach((path) => void loadColumn(path));
		});
	});

	async function loadColumn(path: string) {
		if (pendingColumns.has(path)) return;
		pendingColumns.add(path);
		const generation = columnGeneration;
		try {
			const response = await apiClient.browse({ path, scope });
			if (generation === columnGeneration) columnCache.set(path, { status: 'ready', items: sortForColumn(response.items) });
		} catch {
			if (generation === columnGeneration) columnCache.set(path, { status: 'error', items: [] });
		} finally {
			pendingColumns.delete(path);
		}
	}

	let columnGeneration = 0;
	function clearColumnCache() {
		columnGeneration++;
		pendingColumns.clear();
		refreshedStaleColumns.clear();
		columnCache.clear();
	}

	const ancestorColumns = $derived.by((): AncestorColumn[] => {
		const columns: AncestorColumn[] = [];
		for (let i = ancestorPaths.length - 1; i >= 0; i--) {
			const path = ancestorPaths[i];
			const entry = columnCache.get(path);
			if (entry?.status === 'error') break;
			columns.unshift({
				path,
				status: entry?.status === 'ready' ? 'ready' : 'loading',
				items: entry?.items ?? [],
				activePath: ancestorPaths[i + 1] ?? currentPath,
			});
		}
		return columns;
	});

	const refreshing = $derived(loading && items.length > 0);
	const showStatusMessage = $derived(loading ? items.length === 0 : !!error || sortedAndFilteredItems.length === 0);
	const visibleItems = $derived(viewMode === 'columns' ? sortedAndFilteredItems : pagedItems);
	const viewOptions = $derived(
		availableViews.map((mode) => ({
			mode,
			label: mode === 'list' ? m.filebrowser_view_list() : mode === 'columns' ? m.filebrowser_view_columns() : m.filebrowser_view_thumbnails(),
		}))
	);
	const toolButton =
		'grid h-8 w-8 shrink-0 place-items-center rounded-md text-muted-foreground transition-colors hover:bg-accent hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:pointer-events-none disabled:opacity-35';
</script>

{#snippet statusMessage()}
	{#if loading}
		<div class="space-y-1 px-3 py-2 *:animate-pulse motion-reduce:*:animate-none" role="status" aria-busy="true">
			<span class="sr-only">{m.common_loading()}</span>
			{#each [62, 48, 71, 55, 40, 66, 52, 45] as width, i (i)}
				<div class="flex h-8 items-center gap-3 px-1" aria-hidden="true" style="animation-delay: {i * 60}ms">
					<span class="h-4 w-4 shrink-0 rounded bg-muted"></span>
					<span class="h-3 rounded bg-muted" style="width: {width}%"></span>
				</div>
			{/each}
		</div>
	{:else if error}
		<div class="px-4 py-12 text-center text-sm text-destructive">
			<p>{error}</p>
		</div>
	{:else if items.length === 0}
		<div class="flex flex-col items-center gap-2 py-12 text-sm text-muted-foreground">
			<Folder class="h-8 w-8 opacity-40" />
			<p>{m.filebrowser_empty_dir()}</p>
		</div>
	{:else}
		<div class="px-4 py-12 text-center text-sm text-muted-foreground">
			<p>{filterText ? m.filebrowser_no_match({ filter: filterText }) : m.filebrowser_no_type_match()}</p>
			<button type="button" onclick={clearFilter} class="mt-2 text-sm text-primary hover:underline">
				{m.filebrowser_filter_clear()}
			</button>
		</div>
	{/if}
{/snippet}

<!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
<div role="region" aria-label={m.filebrowser_list_label()} data-current-path={currentPath} onkeydown={handleRootKeydown}>
<Card class="overflow-hidden p-0">
	<div class="flex flex-wrap items-start gap-2 border-b bg-muted-faint px-2 py-2 sm:flex-nowrap">
		<div class="flex shrink-0 items-center">
			<button type="button" class={toolButton} onclick={goBack} disabled={backStack.length === 0 || loading} title={m.filebrowser_back()} aria-label={m.filebrowser_back()}>
				<ArrowLeft class="h-4 w-4" />
			</button>
			<button type="button" class={toolButton} onclick={goForward} disabled={forwardStack.length === 0 || loading} title={m.filebrowser_forward()} aria-label={m.filebrowser_forward()}>
				<ArrowRight class="h-4 w-4" />
			</button>
			<button type="button" class={toolButton} onclick={goUp} disabled={!currentPath || isRootPath(currentPath)} title={m.filebrowser_go_up()} aria-label={m.filebrowser_go_up()}>
				<ArrowUp class="h-4 w-4" />
			</button>
			<button type="button" class={toolButton} onclick={refresh} title={m.common_refresh()} aria-label={m.common_refresh()}>
				<RefreshCw class="h-4 w-4 {loading ? 'animate-spin' : ''}" />
			</button>
		</div>

		<!-- svelte-ignore a11y_no_static_element_interactions -->
		<div
			bind:this={addressEl}
			class="order-last min-w-0 basis-full items-center gap-x-2 sm:order-none sm:basis-auto sm:flex-1
				{folderOnly ? 'flex' : 'grid grid-cols-[minmax(0,1fr)_auto] gap-y-1'}"
			onfocusout={handleAddressFocusOut}
			onkeydown={handleAddressKeydown}
		>
			{#if showPathInput}
				<PathInput
					bind:value={pathInputValue}
					class="h-8"
					onchange={(v) => { pathInputValue = v; }}
					escapeValue={currentPath}
					onnavigate={handleAddressNavigate}
					showNavigateButton={true}
					navigateDisabled={!pathInputValue.trim() || loading}
					{loading}
					{whitelistPaths}
					drillOnSelect={true}
					{scope}
				/>
			{/if}
			{#if currentPath && !editingPath}
				<div class={folderOnly
					? 'flex h-8 min-w-0 flex-1 items-center rounded-md border border-input bg-background pl-1 pr-0.5 transition-colors focus-within:ring-2 focus-within:ring-ring hover:border-primary-soft'
					: 'col-span-full min-w-0'}>
					<nav aria-label={m.browse_selected_path()} class="min-w-0 flex-1">
						<div bind:this={crumbsEl} class="fb-crumbs flex items-center overflow-x-auto whitespace-nowrap">
							{#each crumbs as crumb, i (crumb.path)}
								{@const isLast = i === crumbs.length - 1}
								{#if i > 0}
									<ChevronRight class="h-3.5 w-3.5 shrink-0 text-muted-foreground/60" aria-hidden="true" />
								{/if}
								<button
									type="button"
									onclick={() => { if (!isLast) browse(crumb.path); }}
									aria-current={isLast ? 'location' : undefined}
									title={crumb.root ? m.filebrowser_go_root() : crumb.path}
									class="flex h-6 shrink-0 items-center gap-1 rounded px-1.5 font-mono text-[0.8125rem] transition-colors hover:bg-accent focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring
										{isLast ? 'font-semibold text-foreground' : 'text-muted-foreground hover:text-foreground'}"
								>
									{#if crumb.root}
										<HardDrive class="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
										{#if crumb.label !== '/'}<span>{crumb.label}</span>{:else}<span class="sr-only">/</span>{/if}
									{:else}
										<span>{crumb.label}</span>
									{/if}
								</button>
							{/each}
						</div>
					</nav>
					{#if folderOnly}
						<button
							type="button"
							onclick={startEditingPath}
							class="group/edit flex h-7 min-w-8 shrink-0 items-center justify-end self-stretch rounded px-1.5 text-muted-foreground hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
							title={m.filebrowser_edit_path()}
							aria-label={m.filebrowser_edit_path()}
						>
							<Pencil class="h-3.5 w-3.5 opacity-60 group-hover/edit:opacity-100" />
						</button>
					{/if}
				</div>
			{/if}
		</div>

		<div role="group" aria-label={m.filebrowser_view_mode()} class="flex h-8 shrink-0 items-center rounded-md border border-input bg-background p-0.5">
			{#each viewOptions as option (option.mode)}
				<button
					type="button"
					onclick={() => setViewMode(option.mode)}
					aria-pressed={viewMode === option.mode}
					title={option.label}
					aria-label={option.label}
					class="grid h-6 w-7 place-items-center rounded text-muted-foreground transition-colors hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring
						{viewMode === option.mode ? 'bg-accent text-foreground shadow-sm' : ''}"
				>
					{#if option.mode === 'list'}
						<List class="h-4 w-4" />
					{:else if option.mode === 'columns'}
						<Columns3 class="h-4 w-4" />
					{:else}
						<LayoutGrid class="h-4 w-4" />
					{/if}
				</button>
			{/each}
		</div>

		<div class="relative ml-auto min-w-0 flex-1 sm:w-56 sm:flex-none">
			<Search class="pointer-events-none absolute left-2.5 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-muted-foreground" />
			<input
				type="text"
				bind:value={filterText}
				disabled={items.length === 0}
				placeholder={m.filebrowser_filter_placeholder()}
				class="h-8 w-full rounded-md border border-input bg-background pl-8 pr-8 text-sm transition-colors placeholder:text-muted-foreground/70 focus:outline-none focus:ring-2 focus:ring-ring disabled:opacity-50"
			/>
			{#if filterText}
				<button
					type="button"
					onclick={clearFilter}
					class="absolute right-1.5 top-1/2 grid h-5 w-5 -translate-y-1/2 place-items-center rounded text-muted-foreground transition-colors hover:bg-accent hover:text-foreground"
					title={m.filebrowser_filter_clear()}
				>
					<X class="h-3.5 w-3.5" />
				</button>
			{/if}
		</div>
	</div>

	{#if selectable && (items.length > 0 || (showEntryFilter && entryFilter !== 'all'))}
		<div class="flex flex-wrap items-center gap-x-1 gap-y-1.5 border-b px-2 py-1.5">
			{#if onAutoSelect}
				<div class="flex items-center gap-1 rounded-md border border-primary-soft bg-primary-faint p-0.5 pr-2">
					<Button
						size="sm"
						class="h-7"
						onclick={autoSelect}
						disabled={autoSelecting || !currentPath || loading}
						title={includeSubfolders ? m.filebrowser_auto_select_title_recursive() : m.filebrowser_auto_select_title()}
					>
						{#snippet children()}
							{#if autoSelecting}
								<LoaderCircle class="mr-1.5 h-3.5 w-3.5 animate-spin" />
							{:else}
								<WandSparkles class="mr-1.5 h-3.5 w-3.5" />
							{/if}
							{autoSelecting ? m.filebrowser_auto_selecting() : m.filebrowser_auto_select()}
						{/snippet}
					</Button>
					<label class="flex cursor-pointer select-none items-center gap-1.5 pl-1.5 text-xs text-muted-foreground hover:text-foreground">
						<input type="checkbox" bind:checked={includeSubfolders} class="h-3.5 w-3.5 rounded border-input accent-primary" />
						{m.filebrowser_include_subfolders()}
					</label>
				</div>
				<span class="mx-1 hidden h-5 w-px bg-border sm:block" aria-hidden="true"></span>
			{/if}
			<Button variant="ghost" size="sm" onclick={selectAll} disabled={selectableFileCount === 0 || allVisibleSelected}>
				{#snippet children()}
					<SquareCheck class="mr-1.5 h-3.5 w-3.5" />
					{m.filebrowser_select_all()}
				{/snippet}
			</Button>
			<Button variant="ghost" size="sm" onclick={selectNone} disabled={visibleSelectedCount === 0}>
				{#snippet children()}
					<Square class="mr-1.5 h-3.5 w-3.5" />
					{m.common_clear()}
				{/snippet}
			</Button>

			<div class="ml-auto flex flex-wrap items-center gap-2">
			{#if viewMode !== 'list'}
				<label class="flex items-center gap-2 text-xs text-muted-foreground">
					{m.filebrowser_sort_by()}
					<select
						value={sortField}
						onchange={(e) => toggleSort((e.currentTarget as HTMLSelectElement).value as SortField)}
						class="h-8 rounded-md border border-input bg-background px-2 text-sm text-foreground"
					>
						<option value="name">{m.filebrowser_sort_name()}</option>
						<option value="mod_time">{m.filebrowser_sort_modified()}</option>
						<option value="size">{m.filebrowser_sort_size()}</option>
					</select>
				</label>
				<button
					type="button"
					class={toolButton}
					onclick={() => toggleSort(sortField)}
					title={m.filebrowser_sort_direction()}
					aria-label={m.filebrowser_sort_direction()}
				>
					{#if sortDirection === 'asc'}<ArrowUp class="h-4 w-4" />{:else}<ArrowDown class="h-4 w-4" />{/if}
				</button>
			{/if}
			{#if showEntryFilter}
				<label class="flex items-center gap-2 text-xs text-muted-foreground">
					{m.filebrowser_entry_type()}
					<select bind:value={entryFilter} class="h-8 rounded-md border border-input bg-background px-2 text-sm text-foreground">
						<option value="all">{m.filebrowser_entry_all()}</option>
						<option value="files">{m.filebrowser_entry_files()}</option>
						<option value="folders">{m.filebrowser_entry_folders()}</option>
					</select>
				</label>
			{/if}
			</div>
		</div>
	{/if}

	<!-- svelte-ignore a11y_no_static_element_interactions -->
	<div bind:this={listEl} class="fb-body relative" class:fb-refreshing={refreshing} aria-busy={loading} onkeydown={handleListKeydown}>
		{#if refreshing}
			<div class="fb-progress pointer-events-none absolute inset-x-0 top-0 z-20 h-0.5 overflow-hidden" aria-hidden="true"><span></span></div>
		{/if}
		{#if viewMode === 'columns'}
			<ColumnView
				ancestors={ancestorColumns}
				{currentPath}
				items={visibleItems}
				actions={itemActions}
				{previewItem}
				onPreview={(item) => (previewItem = item)}
				onNavigate={(path) => browse(path)}
				placeholder={showStatusMessage ? statusMessage : undefined}
			/>
		{:else if viewMode === 'grid'}
			<GridView items={visibleItems} actions={itemActions} {tileSize} placeholder={showStatusMessage ? statusMessage : undefined} />
		{:else}
			<ListView
				items={visibleItems}
				actions={itemActions}
				{sortField}
				{sortDirection}
				onSort={toggleSort}
				headerChecked={allVisibleSelected ? true : visibleSelectedCount > 0 ? 'mixed' : false}
				headerDisabled={selectableFileCount === 0}
				onHeaderToggle={toggleSelectAllVisible}
				placeholder={showStatusMessage ? statusMessage : undefined}
			/>
		{/if}
	</div>

	<div class="flex min-h-9 flex-wrap items-center justify-between gap-x-4 gap-y-1 border-t bg-muted-faint px-3 py-1.5 text-xs text-muted-foreground">
		<div class="flex min-w-0 flex-wrap items-center gap-x-2">
			{#if filterText && items.length > 0}
				<span class="truncate">{m.filebrowser_filter_summary({ folders: m.common_folder_count({ count: folderCount }), files: m.common_file_count({ count: fileCount }), filter: filterText })}</span>
			{:else}
				<span>{m.common_folder_count({ count: folderCount })}</span>
				<span aria-hidden="true">·</span>
				<span>{m.common_file_count({ count: fileCount })}</span>
			{/if}
			{#if selectable && visibleSelectedCount > 0}
				<span aria-hidden="true">·</span>
				<span class="font-medium text-primary">{m.filebrowser_selected_count({ count: visibleSelectedCount })}</span>
			{/if}
		</div>
		<div class="flex flex-wrap items-center gap-x-4 gap-y-1">
		{#if viewMode === 'grid'}
			<label class="flex items-center gap-2" title={m.filebrowser_thumbnail_size()}>
				<ImageIcon class="h-3 w-3" aria-hidden="true" />
				<input
					type="range"
					min={TILE_MIN}
					max={TILE_MAX}
					step="8"
					value={tileSize}
					oninput={(e) => setTileSize(Number((e.currentTarget as HTMLInputElement).value))}
					aria-label={m.filebrowser_thumbnail_size()}
					class="h-1 w-28 cursor-pointer accent-primary"
				/>
				<ImageIcon class="h-4 w-4" aria-hidden="true" />
			</label>
		{/if}
		{#if viewMode !== 'columns' && items.length > 0 && totalPages > 1}
			<div class="flex items-center gap-1">
				<span class="mr-1 tabular-nums">
					{m.filebrowser_page_of({ current: currentPage, total: totalPages, items: m.filebrowser_items_count({ count: sortedAndFilteredItems.length }) })}
				</span>
				<button type="button" class={toolButton + ' h-6 w-6'} onclick={() => currentPage = 1} disabled={currentPage === 1}>&laquo;</button>
				<button type="button" class={toolButton + ' h-6 w-6'} onclick={() => currentPage--} disabled={currentPage === 1}>&lsaquo;</button>
				<button type="button" class={toolButton + ' h-6 w-6'} onclick={() => currentPage++} disabled={currentPage === totalPages}>&rsaquo;</button>
				<button type="button" class={toolButton + ' h-6 w-6'} onclick={() => currentPage = totalPages} disabled={currentPage === totalPages}>&raquo;</button>
			</div>
		{/if}
		</div>
	</div>
</Card>
</div>

<style>
	.fb-body {
		transition: opacity 200ms ease;
	}
	.fb-refreshing {
		opacity: 0.55;
		pointer-events: none;
	}
	.fb-body :global(.fb-enter) {
		animation: fb-fade-in 240ms ease-out;
	}
	@keyframes fb-fade-in {
		from {
			opacity: 0;
		}
	}
	.fb-progress span {
		position: absolute;
		inset-block: 0;
		width: 35%;
		background: hsl(var(--primary));
		animation: fb-progress 1s ease-in-out infinite;
	}
	@keyframes fb-progress {
		from {
			left: -35%;
		}
		to {
			left: 100%;
		}
	}
	@media (prefers-reduced-motion: reduce) {
		.fb-body,
		.fb-body :global(.fb-enter),
		.fb-progress span {
			transition: none;
			animation: none;
		}
	}
	.fb-crumbs {
		scrollbar-width: none;
	}
	.fb-crumbs::-webkit-scrollbar {
		display: none;
	}
</style>
