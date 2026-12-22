<script module lang="ts">
	import * as m from '$lib/paraglide/messages';

	export function sharedReplacementLabels() {
		return {
			exportButton: m.common_export(),
			importButton: m.common_import(),
			originalLabel: m.replacements_original(),
			replacementLabel: m.replacements_replacement(),
			addButton: m.common_add(),
			bothFieldsRequired: m.replacements_both_fields_required(),
			bothFieldsRequiredEdit: m.replacements_both_fields_required_edit(),
			importComplete: (imported: number, skipped: number, errors: number) =>
				m.common_import_complete({ imported, skipped, errors }),
			expectedJsonArray: m.common_expected_json_array(),
			noValidInFile: m.replacements_no_valid_in_file(),
			invalidJson: (error: string) => m.common_invalid_json({ error }),
			searchPlaceholder: m.replacements_search_ph(),
			clearSearch: m.common_clear_search(),
			toggleSort: m.replacements_toggle_sort(),
			colOriginal: m.replacements_original(),
			colReplacement: m.replacements_replacement(),
			colActions: m.common_actions(),
			noMatchSearch: (query: string) => m.replacements_no_match_search({ query }),
			save: m.common_save(),
			cancel: m.common_cancel(),
			edit: m.common_edit(),
			delete: m.common_delete(),
			showingOf: (shown: number, total: number) => m.replacements_showing_of({ shown, total }),
			configuredCount: (count: number) => m.replacements_configured_count({ count }),
			pageOf: (current: number, total: number) => m.actresses_page_of({ current, total }),
			nextScrapeNote: m.replacements_next_scrape_note(),
		};
	}
</script>

<script lang="ts">
	import { untrack, type Snippet } from 'svelte';
	import { cubicOut } from 'svelte/easing';
	import { fade, fly } from 'svelte/transition';
	import { createMutation, useQueryClient } from '@tanstack/svelte-query';
	import type { ImportResponse } from '$lib/api/types';
	import { toastStore } from '$lib/stores/toast';
	import { confirmDialog } from '$lib/stores/dialog.svelte';
	import { saveJsonFile } from '$lib/utils/download';
	import { getErrorMessage } from '$lib/utils';
	import {
		Trash2,
		Plus,
		Loader2,
		Search,
		X,
		Check,
		Pencil,
		ArrowDownUp,
		ChevronsDownUp,
		ArrowLeft,
		Download,
		Upload,
		ChevronLeft,
		ChevronRight,
	} from 'lucide-svelte';
	import Button from '$lib/components/ui/Button.svelte';
	import Card from '$lib/components/ui/Card.svelte';

	export interface ReplacementRule {
		id: number;
		original: string;
		replacement: string;
		match_mode?: 'literal' | 'wildcard';
	}

	export interface ReplacementRuleInput {
		original: string;
		replacement: string;
		match_mode?: 'literal' | 'wildcard';
	}

	export interface ReplacementPageData {
		replacements: ReplacementRule[];
		total: number;
	}

	export interface ReplacementQueryState {
		data?: ReplacementPageData;
		isPending: boolean;
		error: Error | null;
	}

	export interface ReplacementLabels {
		title: string;
		subtitle: string;
		exportButton: string;
		importButton: string;
		loadFailed: (error: string) => string;
		addHeading: string;
		originalLabel: string;
		originalPlaceholder: string;
		replacementLabel: string;
		replacementPlaceholder: string;
		modeLabel?: string;
		modeLiteral?: string;
		modeWildcard?: string;
		modeBadgeWildcard?: string;
		addButton: string;
		bothFieldsRequired: string;
		bothFieldsRequiredEdit: string;
		added: (original: string, replacement: string) => string;
		addFailed: string;
		updated: (original: string, replacement: string) => string;
		updateFailed: string;
		removed: string;
		deleteFailed: string;
		exported: (count: number) => string;
		exportFailed: string;
		importComplete: (imported: number, skipped: number, errors: number) => string;
		importFailed: string;
		expectedJsonArray: string;
		noValidInFile: string;
		importConfirm: (count: number) => string;
		importDefaultsConfirm?: string;
		invalidJson: (error: string) => string;
		loadingReplacements: string;
		noneConfigured: string;
		searchPlaceholder: string;
		clearSearch: string;
		toggleSort: string;
		colOriginal: string;
		colReplacement: string;
		colActions: string;
		noMatchSearch: (query: string) => string;
		save: string;
		cancel: string;
		edit: string;
		delete: string;
		showingOf: (shown: number, total: number) => string;
		configuredCount: (count: number) => string;
		pageOf: (current: number, total: number) => string;
		nextScrapeNote: string;
	}

	interface Props {
		idPrefix: string;
		pageSize: number;
		queryKey: string;
		exportFilename: string;
		showMatchMode?: boolean;
		icon: Snippet;
		labels: ReplacementLabels;
		createListQuery: (
			params: () => { limit: number; offset: number },
		) => ReplacementQueryState;
		onCreate: (input: ReplacementRuleInput) => Promise<ReplacementRule | void>;
		onUpdate: (input: ReplacementRuleInput) => Promise<unknown>;
		onDelete: (id: number) => Promise<unknown>;
		onExport: () => Promise<ReplacementRuleInput[]>;
		onImport: (
			replacements: ReplacementRuleInput[],
			includeDefaults: boolean,
		) => Promise<ImportResponse>;
		beforeRules?: Snippet;
	}

	let {
		idPrefix,
		pageSize,
		queryKey,
		exportFilename,
		showMatchMode = false,
		icon,
		labels,
		createListQuery,
		onCreate,
		onUpdate,
		onDelete,
		onExport,
		onImport,
		beforeRules,
	}: Props = $props();

	const queryClient = useQueryClient();

	let currentPage = $state(1);

	const replacementsQuery = untrack(() => createListQuery)(() => ({
		limit: pageSize,
		offset: (currentPage - 1) * pageSize,
	}));
	let replacements = $derived<ReplacementRule[]>(
		replacementsQuery.data?.replacements ?? [],
	);
	let totalReplacements = $derived(
		replacementsQuery.data?.total ?? replacements.length,
	);
	let totalPages = $derived(Math.max(1, Math.ceil(totalReplacements / pageSize)));
	let loading = $derived(replacementsQuery.isPending);
	let error = $derived<string | null>(replacementsQuery.error?.message ?? null);

	$effect(() => {
		if (replacementsQuery.data && currentPage > totalPages) {
			currentPage = totalPages;
		}
	});

	let adding = $state(false);
	let newOriginal = $state('');
	let newReplacement = $state('');
	let newMatchMode = $state<'literal' | 'wildcard'>('literal');
	let searchQuery = $state('');
	let sortDirection = $state<'asc' | 'desc'>('asc');
	let importFile = $state<HTMLInputElement | null>(null);

	let filteredAndSorted = $derived.by(() => {
		let result = replacements;
		if (searchQuery.trim()) {
			const q = searchQuery.trim().toLowerCase();
			result = result.filter(
				(r) =>
					r.original.toLowerCase().includes(q) ||
					r.replacement.toLowerCase().includes(q),
			);
		}
		result = [...result].sort((a, b) => {
			return sortDirection === 'asc'
				? a.original.localeCompare(b.original)
				: b.original.localeCompare(a.original);
		});
		return result;
	});

	let editingId = $state<number | null>(null);
	let editReplacement = $state('');
	let editMatchMode = $state<'literal' | 'wildcard'>('literal');

	const addMutation = createMutation(() => ({
		mutationFn: (vars: {
			original: string;
			replacement: string;
			match_mode: 'literal' | 'wildcard';
		}) =>
			onCreate({
				original: vars.original.trim(),
				replacement: vars.replacement.trim(),
				...(showMatchMode ? { match_mode: vars.match_mode } : {}),
			}),
		onSuccess: (data, { original, replacement, match_mode }) => {
			if (
				newOriginal === original &&
				newReplacement === replacement &&
				(!showMatchMode || newMatchMode === match_mode)
			) {
				newOriginal = '';
				newReplacement = '';
				if (showMatchMode) {
					newMatchMode = 'literal';
				}
			}
			const trimmedOriginal = original.trim();
			const trimmedReplacement = replacement.trim();
			const unchangedExisting =
				data &&
				((data.replacement !== undefined &&
					data.replacement !== trimmedReplacement) ||
					(showMatchMode &&
						data.match_mode !== undefined &&
						data.match_mode !== match_mode));
			if (unchangedExisting) {
				toastStore.warning(
					`"${data.original || trimmedOriginal}" already exists with replacement "${data.replacement ?? ''}". Edit the existing rule to change it.`,
					5000,
				);
			} else {
				toastStore.success(
					labels.added(trimmedOriginal, trimmedReplacement),
					3000,
				);
			}
			void queryClient.invalidateQueries({ queryKey: [queryKey] });
		},
		onError: (err: Error) => {
			toastStore.error(err.message || labels.addFailed, 4000);
		},
		onSettled: () => {
			adding = false;
		},
	}));

	const updateMutation = createMutation(() => ({
		mutationFn: (req: ReplacementRuleInput) => onUpdate(req),
		onSuccess: (_data, { original, replacement }) => {
			editingId = null;
			toastStore.success(labels.updated(original, replacement), 3000);
			void queryClient.invalidateQueries({ queryKey: [queryKey] });
		},
		onError: (err: Error) => {
			toastStore.error(err.message || labels.updateFailed, 4000);
		},
	}));

	const deleteMutation = createMutation(() => ({
		mutationFn: (id: number) => onDelete(id),
		onSuccess: () => {
			toastStore.success(labels.removed, 3000);
			void queryClient.invalidateQueries({ queryKey: [queryKey] });
		},
		onError: (err: Error) => {
			toastStore.error(err.message || labels.deleteFailed, 4000);
		},
	}));

	const exportMutation = createMutation(() => ({
		mutationFn: async () => {
			const data = await onExport();
			const result = await saveJsonFile(exportFilename, data);
			return { count: data.length, saved: result.saved, path: result.path };
		},
		onSuccess: (res) => {
			if (!res.saved) return;
			const msg = labels.exported(res.count);
			toastStore.success(res.path ? `${msg} — ${res.path}` : msg, 3000);
		},
		onError: (err: Error) => {
			toastStore.error(err.message || labels.exportFailed, 4000);
		},
	}));

	const importMutation = createMutation(() => ({
		mutationFn: (payload: {
			replacements: ReplacementRuleInput[];
			includeDefaults: boolean;
		}) => onImport(payload.replacements, payload.includeDefaults),
		onSuccess: (res: ImportResponse) => {
			toastStore.success(
				labels.importComplete(res.imported, res.skipped, res.errors),
				5000,
			);
			void queryClient.invalidateQueries({ queryKey: [queryKey] });
		},
		onError: (err: Error) => {
			toastStore.error(err.message || labels.importFailed, 4000);
		},
	}));

	function handleAdd() {
		if (adding) return;
		const original = newOriginal.trim();
		const replacement = newReplacement.trim();
		if (!original || !replacement) {
			toastStore.error(labels.bothFieldsRequired, 4000);
			return;
		}
		adding = true;
		addMutation.mutate({
			original: newOriginal,
			replacement: newReplacement,
			match_mode: newMatchMode,
		});
	}

	function handleDelete(id: number) {
		deleteMutation.mutate(id);
	}

	function startEdit(rep: ReplacementRule) {
		editingId = rep.id;
		editReplacement = rep.replacement;
		editMatchMode = rep.match_mode === 'wildcard' ? 'wildcard' : 'literal';
	}

	function cancelEdit() {
		editingId = null;
		editReplacement = '';
	}

	function saveEdit(rep: ReplacementRule) {
		const r = editReplacement.trim();
		if (!r) {
			toastStore.error(labels.bothFieldsRequiredEdit, 4000);
			return;
		}
		updateMutation.mutate({
			original: rep.original,
			replacement: r,
			...(showMatchMode ? { match_mode: editMatchMode } : {}),
		});
	}

	function toggleSort() {
		sortDirection = sortDirection === 'asc' ? 'desc' : 'asc';
	}

	function clearSearch() {
		searchQuery = '';
	}

	function handleAddKeydown(e: KeyboardEvent) {
		if (e.key === 'Enter') {
			e.preventDefault();
			handleAdd();
		}
	}

	function handleEditKeydown(e: KeyboardEvent) {
		if (e.key === 'Enter') {
			e.preventDefault();
			const rep = replacements.find((r) => r.id === editingId);
			if (rep) saveEdit(rep);
		} else if (e.key === 'Escape') {
			cancelEdit();
		}
	}

	function handleExport() {
		exportMutation.mutate();
	}

	function handleImportClick() {
		importFile?.click();
	}

	async function handleImportChange(e: Event) {
		const target = e.target as HTMLInputElement;
		const file = target.files?.[0];
		if (!file) return;

		try {
			const text = await file.text();
			const parsed: ReplacementRule[] = JSON.parse(text);
			if (!Array.isArray(parsed)) throw new Error(labels.expectedJsonArray);

			const parsedReplacements = parsed
				.filter((r) => r.original && r.original.trim())
				.map((r) => ({
					original: r.original.trim(),
					replacement: (r.replacement || '').trim(),
					...(showMatchMode && r.match_mode
						? { match_mode: String(r.match_mode) as 'literal' | 'wildcard' }
						: {}),
				}));

			if (parsedReplacements.length === 0) {
				toastStore.error(labels.noValidInFile, 4000);
				return;
			}

			let includeDefaults = false;
			if (labels.importDefaultsConfirm) {
				includeDefaults = await confirmDialog(
					labels.importButton,
					labels.importDefaultsConfirm,
				);
			}

			if (
				!(await confirmDialog(
					labels.importButton,
					labels.importConfirm(parsedReplacements.length),
				))
			)
				return;

			importMutation.mutate({
				replacements: parsedReplacements,
				includeDefaults,
			});
		} catch (err) {
			toastStore.error(
				labels.invalidJson(getErrorMessage(err, String(err))),
				4000,
			);
		} finally {
			target.value = '';
		}
	}
</script>

<div class="w-full px-4 py-8 lg:px-6">
	<div class="space-y-6">
		<div
			class="flex flex-wrap items-center justify-between gap-3"
			in:fly|local={{ y: -10, duration: 240, easing: cubicOut }}
		>
			<div class="flex items-center gap-3">
				<a href="/settings">
					<Button variant="ghost" size="icon">
						{#snippet children()}
							<ArrowLeft class="h-5 w-5" />
						{/snippet}
					</Button>
				</a>
				<div>
					<div class="flex items-center gap-2">
						{@render icon()}
						<h1 class="text-3xl font-bold">{labels.title}</h1>
					</div>
					<p class="text-muted-foreground mt-1">
						{labels.subtitle}
					</p>
				</div>
			</div>
			<div class="flex items-center gap-2">
				<input
					type="file"
					accept=".json"
					bind:this={importFile}
					onchange={handleImportChange}
					class="hidden"
				/>
				<Button
					variant="outline"
					size="sm"
					onclick={handleExport}
					disabled={exportMutation.isPending}
				>
					{#if exportMutation.isPending}
						<Loader2 class="h-4 w-4 animate-spin mr-1" />
					{:else}
						<Download class="h-4 w-4 mr-1" />
					{/if}
					{labels.exportButton}
				</Button>
				<Button
					variant="outline"
					size="sm"
					onclick={handleImportClick}
					disabled={importMutation.isPending}
				>
					{#if importMutation.isPending}
						<Loader2 class="h-4 w-4 animate-spin mr-1" />
					{:else}
						<Upload class="h-4 w-4 mr-1" />
					{/if}
					{labels.importButton}
				</Button>
			</div>
		</div>

		{#if beforeRules}
			{@render beforeRules()}
		{/if}

		{#if error}
			<div in:fly|local={{ y: 8, duration: 180 }}>
				<Card class="p-4 border-destructive bg-destructive/10 text-destructive">
					{labels.loadFailed(error)}
				</Card>
			</div>
		{:else}
			<div in:fly|local={{ y: 8, duration: 180, delay: 60 }}>
				<Card class="p-5">
					<p class="text-sm font-medium mb-3">{labels.addHeading}</p>
					<div class="flex flex-col sm:flex-row items-start gap-3">
						<div class="flex-1 w-full sm:w-auto">
							<label
								for="{idPrefix}-original"
								class="block text-xs font-medium text-muted-foreground mb-1"
								>{labels.originalLabel}</label
							>
							<input
								id="{idPrefix}-original"
								type="text"
								bind:value={newOriginal}
								placeholder={labels.originalPlaceholder}
								onkeydown={handleAddKeydown}
								class="w-full rounded-md border border-input bg-background px-3 py-2 text-sm placeholder:text-muted-foreground focus:outline-none focus:ring-2 focus:ring-ring"
							/>
						</div>
						<div class="flex-1 w-full sm:w-auto">
							<label
								for="{idPrefix}-replacement"
								class="block text-xs font-medium text-muted-foreground mb-1"
								>{labels.replacementLabel}</label
							>
							<input
								id="{idPrefix}-replacement"
								type="text"
								bind:value={newReplacement}
								placeholder={labels.replacementPlaceholder}
								onkeydown={handleAddKeydown}
								class="w-full rounded-md border border-input bg-background px-3 py-2 text-sm placeholder:text-muted-foreground focus:outline-none focus:ring-2 focus:ring-ring"
							/>
						</div>
						{#if showMatchMode}
							<div class="w-full sm:w-auto sm:min-w-[12rem]">
								<label
									for="{idPrefix}-match-mode"
									class="block text-xs font-medium text-muted-foreground mb-1"
									>{labels.modeLabel}</label
								>
								<select
									id="{idPrefix}-match-mode"
									bind:value={newMatchMode}
									class="w-full rounded-md border border-input bg-background px-3 py-2 text-sm focus:outline-none focus:ring-2 focus:ring-ring"
								>
									<option value="literal">{labels.modeLiteral}</option>
									<option value="wildcard">{labels.modeWildcard}</option>
								</select>
							</div>
						{/if}
						<div class="flex items-end">
							<Button
								type="button"
								size="sm"
								onclick={handleAdd}
								disabled={adding ||
									!newOriginal.trim() ||
									!newReplacement.trim()}
							>
								{#if adding}
									<Loader2 class="h-4 w-4 animate-spin mr-1" />
								{:else}
									<Plus class="h-4 w-4 mr-1" />
								{/if}
								{labels.addButton}
							</Button>
						</div>
					</div>
				</Card>
			</div>

			<div in:fade|local={{ duration: 240, delay: 120 }}>
				{#if loading}
					<Card class="p-8 text-center text-muted-foreground">
						<Loader2 class="h-5 w-5 animate-spin mx-auto mb-2" />
						{labels.loadingReplacements}
					</Card>
				{:else if replacements.length === 0}
					<Card class="p-8 text-center">
						<p class="text-muted-foreground">{labels.noneConfigured}</p>
					</Card>
				{:else}
					<div
						class="flex flex-col sm:flex-row items-start sm:items-center gap-3 mb-3"
					>
						<div class="relative flex-1">
							<Search
								class="absolute left-3 top-1/2 -translate-y-1/2 h-4 w-4 text-muted-foreground"
							/>
							<input
								type="text"
								bind:value={searchQuery}
								placeholder={labels.searchPlaceholder}
								class="w-full pl-9 pr-8 rounded-md border border-input bg-background py-2 text-sm placeholder:text-muted-foreground focus:outline-none focus:ring-2 focus:ring-ring"
							/>
							{#if searchQuery}
								<button
									type="button"
									class="absolute right-2 top-1/2 -translate-y-1/2 text-muted-foreground hover:text-foreground p-0.5"
									onclick={clearSearch}
									title={labels.clearSearch}
								>
									<X class="h-3.5 w-3.5" />
								</button>
							{/if}
						</div>
						<button
							type="button"
							class="inline-flex items-center gap-1 px-2.5 py-2 text-sm border border-input rounded-md bg-background hover:bg-accent transition-colors text-muted-foreground hover:text-foreground"
							onclick={toggleSort}
							title={labels.toggleSort}
						>
							{#if sortDirection === 'asc'}
								<ArrowDownUp class="h-4 w-4" />
							{:else}
								<ChevronsDownUp class="h-4 w-4" />
							{/if}
							<span class="text-xs"
								>{sortDirection === 'asc' ? 'A-Z' : 'Z-A'}</span
							>
						</button>
					</div>

					<div class="rounded-lg border bg-card overflow-hidden">
						<div class="relative" style="max-height: 560px; overflow-y: auto;">
							<div class="sticky top-0 z-10">
								<div
									class="grid grid-cols-[1fr_1fr_auto] gap-0 text-sm py-3 px-4 font-medium text-muted-foreground border-b border-border bg-card/95 backdrop-blur"
								>
									<div>{labels.colOriginal}</div>
									<div>{labels.colReplacement}</div>
									<div class="w-20 text-center">{labels.colActions}</div>
								</div>
							</div>
							<div class="min-h-0">
								{#if filteredAndSorted.length === 0 && searchQuery.trim()}
									<div
										class="py-12 text-center text-muted-foreground text-sm"
									>
										{labels.noMatchSearch(searchQuery)}
									</div>
								{:else}
									{#each filteredAndSorted as rep (rep.id)}
										<div
											class="grid grid-cols-[1fr_1fr_auto] gap-0 text-sm border-b border-border/50 last:border-b-0 hover:bg-accent/30 transition-colors"
										>
											{#if editingId === rep.id}
												<div class="py-2 px-4">
													<input
														type="text"
														value={rep.original}
														disabled
														class="w-full rounded border border-input bg-muted/50 px-2 py-1 text-sm font-mono text-muted-foreground cursor-not-allowed"
													/>
												</div>
												<div class="py-2 px-4 space-y-1">
													<input
														type="text"
														bind:value={editReplacement}
														onkeydown={handleEditKeydown}
														class="w-full rounded border border-input bg-background px-2 py-1 text-sm font-mono focus:outline-none focus:ring-2 focus:ring-ring"
													/>
													{#if showMatchMode}
														<select
															bind:value={editMatchMode}
															aria-label={labels.modeLabel}
															class="w-full rounded border border-input bg-background px-2 py-1 text-sm focus:outline-none focus:ring-2 focus:ring-ring"
														>
															<option value="literal"
																>{labels.modeLiteral}</option
															>
															<option value="wildcard"
																>{labels.modeWildcard}</option
															>
														</select>
													{/if}
													<div class="flex gap-1">
														<button
															type="button"
															class="inline-flex items-center gap-0.5 px-2.5 py-1 text-xs bg-primary text-primary-foreground rounded-md hover:bg-primary/90"
															onclick={() => saveEdit(rep)}
															disabled={updateMutation.isPending}
														>
															{#if updateMutation.isPending}
																<Loader2 class="h-3 w-3 animate-spin" />
															{:else}
																<Check class="h-3 w-3" />
															{/if}
															{labels.save}
														</button>
														<button
															type="button"
															class="inline-flex items-center gap-0.5 px-2.5 py-1 text-xs border border-input rounded-md hover:bg-accent transition-colors"
															onclick={cancelEdit}
														>
															<X class="h-3 w-3" />
															{labels.cancel}
														</button>
													</div>
												</div>
												<div class="py-2 px-4"></div>
											{:else}
												<div
													class="py-2.5 px-4 font-mono text-sm whitespace-nowrap overflow-hidden text-ellipsis max-w-[200px]"
													title={rep.original}
												>
													{rep.original}
												</div>
												<div
													class="py-2.5 px-4 font-mono text-sm whitespace-nowrap overflow-hidden text-ellipsis max-w-[200px]"
													title={rep.replacement}
												>
													{rep.replacement}
													{#if showMatchMode && rep.match_mode === 'wildcard'}
														<span
															class="ml-1 inline-flex items-center rounded border border-primary/40 bg-primary/10 px-1 py-0.5 text-[10px] font-sans text-primary"
															>{labels.modeBadgeWildcard}</span
														>
													{/if}
												</div>
												<div
													class="py-2.5 px-4 flex items-center justify-center gap-0.5"
												>
													<button
														type="button"
														class="text-muted-foreground hover:text-foreground transition-colors p-1 rounded"
														title={labels.edit}
														onclick={() => startEdit(rep)}
													>
														<Pencil class="h-4 w-4" />
													</button>
													<button
														type="button"
														class="text-muted-foreground hover:text-destructive transition-colors p-1 rounded"
														title={labels.delete}
														onclick={() => handleDelete(rep.id)}
													>
														<Trash2 class="h-4 w-4" />
													</button>
												</div>
											{/if}
										</div>
									{/each}
								{/if}
							</div>
						</div>
					</div>

					<div class="flex flex-wrap items-center justify-between gap-2 pt-2">
						{#if searchQuery.trim()}
							<p class="text-xs text-muted-foreground">
								{labels.showingOf(
									filteredAndSorted.length,
									totalReplacements,
								)}
							</p>
						{:else}
							<p class="text-xs text-muted-foreground">
								{labels.configuredCount(totalReplacements)}
							</p>
						{/if}

						{#if totalPages > 1}
							<div class="flex items-center gap-2">
								<span class="text-xs text-muted-foreground">
									{labels.pageOf(currentPage, totalPages)}
								</span>
								<Button
									variant="outline"
									size="sm"
									onclick={() => (currentPage = Math.max(1, currentPage - 1))}
									disabled={currentPage <= 1}
									aria-label="Previous page"
								>
									<ChevronLeft class="h-4 w-4" />
								</Button>
								<Button
									variant="outline"
									size="sm"
									onclick={() =>
										(currentPage = Math.min(totalPages, currentPage + 1))}
									disabled={currentPage >= totalPages}
									aria-label="Next page"
								>
									<ChevronRight class="h-4 w-4" />
								</Button>
							</div>
						{/if}
					</div>
				{/if}
			</div>

			<div class="rounded-lg border border-border/60 bg-muted/20 px-4 py-3">
				<p class="text-xs text-muted-foreground">
					{labels.nextScrapeNote}
				</p>
			</div>
		{/if}
	</div>
</div>
