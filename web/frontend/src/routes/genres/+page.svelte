<script lang="ts">
	import * as m from '$lib/paraglide/messages';
	import { cubicOut } from 'svelte/easing';
	import { fade, fly } from 'svelte/transition';
	import { createMutation, useQueryClient } from '@tanstack/svelte-query';
	import { apiClient } from '$lib/api/client';
	import type { GenreReplacement, GenreReplacementUpdateRequest, ImportResponse } from '$lib/api/types';
	import { toastStore } from '$lib/stores/toast';
	import { confirmDialog } from '$lib/stores/dialog.svelte';
	import { saveJsonFile } from '$lib/utils/download';
	import { Trash2, Plus, Loader2, Search, X, Check, Pencil, ArrowDownUp, ChevronsDownUp, ArrowLeft, Tags, Download, Upload, Ban, Star, ChevronLeft, ChevronRight } from 'lucide-svelte';
	import Button from '$lib/components/ui/Button.svelte';
	import Card from '$lib/components/ui/Card.svelte';
	import { createGenreReplacementsQuery, createIgnoredGenresQuery, createFavoriteGenresQuery } from '$lib/query/queries';

	const queryClient = useQueryClient();

	const pageSize = 500;
	let currentPage = $state(1);

	const replacementsQuery = createGenreReplacementsQuery(() => ({
		limit: pageSize,
		offset: (currentPage - 1) * pageSize,
	}));
	let replacements = $derived<GenreReplacement[]>(replacementsQuery.data?.replacements ?? []);
	let totalReplacements = $derived(replacementsQuery.data?.total ?? replacements.length);
	let totalPages = $derived(Math.max(1, Math.ceil(totalReplacements / pageSize)));
	let loading = $derived(replacementsQuery.isPending);
	let error = $derived<string | null>(replacementsQuery.error?.message ?? null);

	$effect(() => {
		if (replacementsQuery.data && currentPage > totalPages) {
			currentPage = totalPages;
		}
	});

	let newOriginal = $state('');
	let newReplacement = $state('');
	let searchQuery = $state('');
	let sortDirection = $state<'asc' | 'desc'>('asc');
	let importFile = $state<HTMLInputElement | null>(null);

	let filteredAndSorted = $derived.by(() => {
		let result = replacements;
		if (searchQuery.trim()) {
			const q = searchQuery.trim().toLowerCase();
			result = result.filter(
				r => r.original.toLowerCase().includes(q) || r.replacement.toLowerCase().includes(q)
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
	let editOriginal = $state('');
	let editReplacement = $state('');

	const ignoredQuery = createIgnoredGenresQuery();
	let ignoredGenres = $derived<string[]>(ignoredQuery.data?.ignored_genres ?? []);
	let ignoredLoading = $derived(ignoredQuery.isPending);
	let ignoredError = $derived<string | null>(ignoredQuery.error?.message ?? null);
	let newIgnored = $state('');

	const favoritesQuery = createFavoriteGenresQuery();
	let favoriteGenres = $derived<string[]>(favoritesQuery.data?.favorites ?? []);
	let favoritesLoading = $derived(favoritesQuery.isPending);
	let favoritesError = $derived<string | null>(favoritesQuery.error?.message ?? null);
	let newFavorite = $state('');
	let bulkFavorites = $state('');

	const addMutation = createMutation(() => ({
		mutationFn: ({ original, replacement }: { original: string; replacement: string }) =>
			apiClient.createGenreReplacement({ original, replacement }),
		onSuccess: (data, { original, replacement }) => {
			newOriginal = '';
			newReplacement = '';
			if (data && data.replacement !== undefined && data.replacement !== replacement) {
				toastStore.warning(
					`"${data.original || original}" already exists with replacement "${data.replacement}". Edit the existing rule to change it.`,
					5000,
				);
			} else {
				toastStore.success(m.genres_added({ original, replacement }), 3000);
			}
			void queryClient.invalidateQueries({ queryKey: ['genre-replacements'] });
		},
		onError: (err: Error) => {
			toastStore.error(err.message || m.genres_add_failed(), 4000);
		}
	}));

	const updateMutation = createMutation(() => ({
		mutationFn: (req: GenreReplacementUpdateRequest) => apiClient.updateGenreReplacement(req),
		onSuccess: (_data, { original, replacement }) => {
			editingId = null;
			toastStore.success(m.genres_updated({ original, replacement }), 3000);
			void queryClient.invalidateQueries({ queryKey: ['genre-replacements'] });
		},
		onError: (err: Error) => {
			toastStore.error(err.message || m.genres_update_failed(), 4000);
		}
	}));

		const deleteMutation = createMutation(() => ({
		mutationFn: (id: number) => apiClient.deleteGenreReplacement(id),
		onSuccess: () => {
			toastStore.success(m.genres_removed(), 3000);
			void queryClient.invalidateQueries({ queryKey: ['genre-replacements'] });
		},
		onError: (err: Error) => {
			toastStore.error(err.message || m.genres_delete_failed(), 4000);
		}
	}));

	const exportMutation = createMutation(() => ({
		mutationFn: async () => {
			const data = await apiClient.exportGenreReplacements();
			const result = await saveJsonFile('genre-replacements.json', data);
			return { count: data.length, saved: result.saved, path: result.path };
		},
		onSuccess: (res) => {
			if (!res.saved) return;
			const msg = m.genres_exported({ count: res.count });
			toastStore.success(res.path ? `${msg} — ${res.path}` : msg, 3000);
		},
		onError: (err: Error) => {
			toastStore.error(err.message || m.genres_export_failed(), 4000);
		}
	}));

	const importMutation = createMutation(() => ({
		mutationFn: (payload: { replacements: { original: string; replacement: string }[] }) =>
			apiClient.importGenreReplacements(payload),
		onSuccess: (res: ImportResponse) => {
			toastStore.success(m.genres_import_complete({ imported: res.imported, skipped: res.skipped, errors: res.errors }), 5000);
			void queryClient.invalidateQueries({ queryKey: ['genre-replacements'] });
		},
		onError: (err: Error) => {
			toastStore.error(err.message || m.genres_import_failed(), 4000);
		}
	}));

	const addIgnoredMutation = createMutation(() => ({
		mutationFn: (genre: string) => apiClient.addIgnoredGenre({ genre }),
		onSuccess: () => {
			newIgnored = '';
			void queryClient.invalidateQueries({ queryKey: ['genre-ignored'] });
			void queryClient.invalidateQueries({ queryKey: ['config'] });
		},
		onError: (err: Error) => {
			toastStore.error(err.message || m.genres_ignore_failed(), 4000);
		}
	}));

	const deleteIgnoredMutation = createMutation(() => ({
		mutationFn: (genre: string) => apiClient.deleteIgnoredGenre(genre),
		onSuccess: () => {
			void queryClient.invalidateQueries({ queryKey: ['genre-ignored'] });
			void queryClient.invalidateQueries({ queryKey: ['config'] });
		},
		onError: (err: Error) => {
			toastStore.error(err.message || m.genres_remove_ignored_failed(), 4000);
		}
	}));

	const addFavoriteMutation = createMutation(() => ({
		mutationFn: (genre: string) => apiClient.addFavoriteGenre({ genre }),
		onSuccess: () => {
			newFavorite = '';
			void queryClient.invalidateQueries({ queryKey: ['genre-favorites'] });
			void queryClient.invalidateQueries({ queryKey: ['config'] });
		},
		onError: (err: Error) => {
			toastStore.error(err.message || m.genres_add_favorite_failed(), 4000);
		}
	}));

	const deleteFavoriteMutation = createMutation(() => ({
		mutationFn: (genre: string) => apiClient.deleteFavoriteGenre(genre),
		onSuccess: () => {
			void queryClient.invalidateQueries({ queryKey: ['genre-favorites'] });
			void queryClient.invalidateQueries({ queryKey: ['config'] });
		},
		onError: (err: Error) => {
			toastStore.error(err.message || m.genres_remove_favorite_failed(), 4000);
		}
	}));

	const replaceFavoritesMutation = createMutation(() => ({
		mutationFn: (genres: string[]) => apiClient.replaceFavoriteGenres({ genres }),
		onSuccess: (res) => {
			bulkFavorites = '';
			toastStore.success(m.genres_favorites_saved({ count: res.count }), 3000);
			void queryClient.invalidateQueries({ queryKey: ['genre-favorites'] });
			void queryClient.invalidateQueries({ queryKey: ['config'] });
		},
		onError: (err: Error) => {
			toastStore.error(err.message || m.genres_save_favorites_failed(), 4000);
		}
	}));

	function handleAdd() {
		const original = newOriginal.trim();
		const replacement = newReplacement.trim();
		if (!original || !replacement) {
			toastStore.error(m.genres_both_fields_required(), 4000);
			return;
		}
		addMutation.mutate({ original, replacement });
	}

	function handleDelete(id: number) {
		deleteMutation.mutate(id);
	}

	function startEdit(rep: GenreReplacement) {
		editingId = rep.id;
		editOriginal = rep.original;
		editReplacement = rep.replacement;
	}

	function cancelEdit() {
		editingId = null;
		editOriginal = '';
		editReplacement = '';
	}

	function saveEdit(rep: GenreReplacement) {
		const r = editReplacement.trim();
		if (!r) {
			toastStore.error(m.genres_both_fields_required_edit(), 4000);
			return;
		}
		updateMutation.mutate({ original: rep.original, replacement: r });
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
			const rep = replacements.find(r => r.id === editingId);
			if (rep) saveEdit(rep);
		} else if (e.key === 'Escape') {
			cancelEdit();
		}
	}

	function handleAddIgnored() {
		const genre = newIgnored.trim();
		if (!genre) {
			toastStore.error(m.genres_enter_to_ignore(), 3000);
			return;
		}
		addIgnoredMutation.mutate(genre);
	}

	function handleAddFavorite() {
		const genre = newFavorite.trim();
		if (!genre) {
			toastStore.error(m.genres_enter_to_favorite(), 3000);
			return;
		}
		addFavoriteMutation.mutate(genre);
	}

	function parseBulkGenres(input: string): string[] {
		return input
			.split(/[\n,]+/)
			.map((s) => s.trim())
			.filter((s) => s.length > 0);
	}

	function handleBulkAddFavorites() {
		const added = parseBulkGenres(bulkFavorites);
		if (added.length === 0) {
			toastStore.error(m.genres_enter_genres_to_add(), 3000);
			return;
		}
		const merged: string[] = [];
		for (const g of [...favoriteGenres, ...added]) {
			if (!merged.includes(g)) merged.push(g);
		}
		replaceFavoritesMutation.mutate(merged);
	}

	function handleAddIgnoredKeydown(e: KeyboardEvent) {
		if (e.key === 'Enter') {
			e.preventDefault();
			handleAddIgnored();
		}
	}

	function handleAddFavoriteKeydown(e: KeyboardEvent) {
		if (e.key === 'Enter') {
			e.preventDefault();
			handleAddFavorite();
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
			const parsed: GenreReplacement[] = JSON.parse(text);
			if (!Array.isArray(parsed)) throw new Error(m.genres_expected_json_array());

			const replacements = parsed
				.filter(r => r.original && r.original.trim())
				.map(r => ({ original: r.original.trim(), replacement: (r.replacement || '').trim() }));

			if (replacements.length === 0) {
				toastStore.error(m.genres_no_valid_in_file(), 4000);
				return;
			}

			if (!(await confirmDialog(m.genres_import(), m.genres_import_confirm({ count: replacements.length })))) return;

			importMutation.mutate({ replacements });
		} catch (err) {
			toastStore.error(m.genres_invalid_json({ error: err instanceof Error ? err.message : String(err) }), 4000);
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
						<Tags class="h-6 w-6 text-primary" />
						<h1 class="text-3xl font-bold">{m.genres_title()}</h1>
					</div>
					<p class="text-muted-foreground mt-1">
						{m.genres_subtitle()}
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
					{m.genres_export()}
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
					{m.genres_import()}
				</Button>
			</div>
		</div>

		<div in:fly|local={{ y: 8, duration: 180, delay: 40 }}>
			<Card class="p-5">
				<div class="flex items-center gap-2 mb-1">
					<Ban class="h-4 w-4 text-primary" />
					<h2 class="text-lg font-semibold">{m.genres_ignored_heading()}</h2>
					<span class="text-xs text-muted-foreground">{m.genres_ignored_excluded({ count: ignoredGenres.length })}</span>
				</div>
				<p class="text-xs text-muted-foreground mb-3">
					{m.genres_ignored_desc()}
				</p>
				{#if ignoredError}
					<p class="text-sm text-destructive mb-2">{m.genres_load_failed({ error: ignoredError })}</p>
				{:else if ignoredLoading}
					<div class="flex items-center gap-2 text-sm text-muted-foreground">
						<Loader2 class="h-4 w-4 animate-spin" /> {m.genres_loading()}
					</div>
				{:else}
					<div class="flex flex-wrap gap-2 mb-3">
						{#if ignoredGenres.length === 0}
							<span class="text-sm text-muted-foreground">{m.genres_ignored_empty()}</span>
						{:else}
							{#each ignoredGenres as genre (genre)}
								<span class="inline-flex items-center gap-1 rounded-full border border-border bg-muted/40 py-1 pl-3 pr-1 text-sm">
									{genre}
									<button
										type="button"
										class="ml-0.5 rounded-full p-0.5 text-muted-foreground hover:text-destructive hover:bg-destructive/10 transition-colors"
										title={m.genres_stop_ignoring()}
										onclick={() => deleteIgnoredMutation.mutate(genre)}
										disabled={deleteIgnoredMutation.isPending}
									>
										<X class="h-3.5 w-3.5" />
									</button>
								</span>
							{/each}
						{/if}
					</div>
					<div class="flex items-center gap-2">
						<input
							type="text"
							bind:value={newIgnored}
							placeholder={m.genres_genre_to_ignore_ph()}
							onkeydown={handleAddIgnoredKeydown}
							class="flex-1 rounded-md border border-input bg-background px-3 py-2 text-sm placeholder:text-muted-foreground focus:outline-none focus:ring-2 focus:ring-ring"
						/>
						<Button
							type="button"
							size="sm"
							onclick={handleAddIgnored}
							disabled={addIgnoredMutation.isPending || !newIgnored.trim()}
						>
							{#if addIgnoredMutation.isPending}
								<Loader2 class="h-4 w-4 animate-spin mr-1" />
							{:else}
								<Plus class="h-4 w-4 mr-1" />
							{/if}
							{m.genres_ignore()}
						</Button>
					</div>
				{/if}
			</Card>
		</div>

		<div in:fly|local={{ y: 8, duration: 180, delay: 80 }}>
			<Card class="p-5">
				<div class="flex items-center gap-2 mb-1">
					<Star class="h-4 w-4 text-primary" />
					<h2 class="text-lg font-semibold">{m.genres_favorites_heading()}</h2>
					<span class="text-xs text-muted-foreground">{m.genres_favorites_saved({ count: favoriteGenres.length })}</span>
				</div>
				<p class="text-xs text-muted-foreground mb-3">
					{m.genres_favorites_desc()}
				</p>
				{#if favoritesError}
					<p class="text-sm text-destructive mb-2">{m.genres_load_failed({ error: favoritesError })}</p>
				{:else if favoritesLoading}
					<div class="flex items-center gap-2 text-sm text-muted-foreground">
						<Loader2 class="h-4 w-4 animate-spin" /> {m.genres_loading()}
					</div>
				{:else}
					<div class="flex flex-wrap gap-2 mb-3">
						{#if favoriteGenres.length === 0}
							<span class="text-sm text-muted-foreground">{m.genres_favorites_empty()}</span>
						{:else}
							{#each favoriteGenres as genre (genre)}
								<span class="inline-flex items-center gap-1 rounded-full border border-border bg-primary/10 py-1 pl-3 pr-1 text-sm">
									{genre}
									<button
										type="button"
										class="ml-0.5 rounded-full p-0.5 text-muted-foreground hover:text-destructive hover:bg-destructive/10 transition-colors"
										title={m.genres_remove_favorite()}
										onclick={() => deleteFavoriteMutation.mutate(genre)}
										disabled={deleteFavoriteMutation.isPending}
									>
										<X class="h-3.5 w-3.5" />
									</button>
								</span>
							{/each}
						{/if}
					</div>
					<div class="flex items-center gap-2 mb-3">
						<input
							type="text"
							bind:value={newFavorite}
							placeholder={m.genres_favorite_ph()}
							onkeydown={handleAddFavoriteKeydown}
							class="flex-1 rounded-md border border-input bg-background px-3 py-2 text-sm placeholder:text-muted-foreground focus:outline-none focus:ring-2 focus:ring-ring"
						/>
						<Button
							type="button"
							size="sm"
							onclick={handleAddFavorite}
							disabled={addFavoriteMutation.isPending || !newFavorite.trim()}
						>
							{#if addFavoriteMutation.isPending}
								<Loader2 class="h-4 w-4 animate-spin mr-1" />
							{:else}
								<Plus class="h-4 w-4 mr-1" />
							{/if}
							{m.common_add()}
						</Button>
					</div>
					<div class="rounded-md border border-border/60 bg-muted/20 p-3">
						<p class="text-xs font-medium text-muted-foreground mb-2">{m.genres_bulk_heading()}</p>
						<textarea
							bind:value={bulkFavorites}
							placeholder={m.genres_bulk_ph()}
							rows="2"
							class="w-full rounded border border-input bg-background px-3 py-2 text-sm placeholder:text-muted-foreground focus:outline-none focus:ring-2 focus:ring-ring resize-y"
						></textarea>
						<div class="flex justify-end mt-2">
							<Button
								type="button"
								size="sm"
								onclick={handleBulkAddFavorites}
								disabled={replaceFavoritesMutation.isPending || !bulkFavorites.trim()}
							>
								{#if replaceFavoritesMutation.isPending}
									<Loader2 class="h-4 w-4 animate-spin mr-1" />
								{:else}
									<Check class="h-4 w-4 mr-1" />
								{/if}
								{m.genres_save_favorites()}
							</Button>
						</div>
					</div>
				{/if}
			</Card>
		</div>

		{#if error}
			<div in:fly|local={{ y: 8, duration: 180 }}>
				<Card class="p-4 border-destructive bg-destructive/10 text-destructive">
					{m.genres_load_failed_replacements({ error })}
				</Card>
			</div>
		{:else}
			<div in:fly|local={{ y: 8, duration: 180, delay: 60 }}>
				<Card class="p-5">
					<p class="text-sm font-medium mb-3">{m.genres_add_rule_heading()}</p>
					<div class="flex flex-col sm:flex-row items-start gap-3">
						<div class="flex-1 w-full sm:w-auto">
							<label for="genre-original" class="block text-xs font-medium text-muted-foreground mb-1">{m.genres_original_label()}</label>
							<input
								id="genre-original"
								type="text"
								bind:value={newOriginal}
								placeholder={m.genres_original_ph()}
								onkeydown={handleAddKeydown}
								class="w-full rounded-md border border-input bg-background px-3 py-2 text-sm placeholder:text-muted-foreground focus:outline-none focus:ring-2 focus:ring-ring"
							/>
						</div>
						<div class="flex-1 w-full sm:w-auto">
							<label for="genre-replacement" class="block text-xs font-medium text-muted-foreground mb-1">{m.genres_replacement_label()}</label>
							<input
								id="genre-replacement"
								type="text"
								bind:value={newReplacement}
								placeholder={m.genres_replacement_ph()}
								onkeydown={handleAddKeydown}
								class="w-full rounded-md border border-input bg-background px-3 py-2 text-sm placeholder:text-muted-foreground focus:outline-none focus:ring-2 focus:ring-ring"
							/>
						</div>
						<div class="flex items-end">
							<Button
								type="button"
								size="sm"
								onclick={handleAdd}
								disabled={addMutation.isPending || !newOriginal.trim() || !newReplacement.trim()}
							>
								{#if addMutation.isPending}
									<Loader2 class="h-4 w-4 animate-spin mr-1" />
								{:else}
									<Plus class="h-4 w-4 mr-1" />
								{/if}
								{m.common_add()}
							</Button>
						</div>
					</div>
				</Card>
			</div>

			<div in:fade|local={{ duration: 240, delay: 120 }}>
				{#if loading}
					<Card class="p-8 text-center text-muted-foreground">
						<Loader2 class="h-5 w-5 animate-spin mx-auto mb-2" />
						{m.genres_loading_replacements()}
					</Card>
				{:else if replacements.length === 0}
					<Card class="p-8 text-center">
						<p class="text-muted-foreground">{m.genres_none_configured()}</p>
					</Card>
				{:else}
					<div class="flex flex-col sm:flex-row items-start sm:items-center gap-3 mb-3">
						<div class="relative flex-1">
							<Search class="absolute left-3 top-1/2 -translate-y-1/2 h-4 w-4 text-muted-foreground" />
							<input
								type="text"
								bind:value={searchQuery}
								placeholder={m.genres_search_ph()}
								class="w-full pl-9 pr-8 rounded-md border border-input bg-background py-2 text-sm placeholder:text-muted-foreground focus:outline-none focus:ring-2 focus:ring-ring"
							/>
							{#if searchQuery}
								<button
									type="button"
									class="absolute right-2 top-1/2 -translate-y-1/2 text-muted-foreground hover:text-foreground p-0.5"
									onclick={clearSearch}
									title={m.genres_clear_search()}
								>
									<X class="h-3.5 w-3.5" />
								</button>
							{/if}
						</div>
						<button
							type="button"
							class="inline-flex items-center gap-1 px-2.5 py-2 text-sm border border-input rounded-md bg-background hover:bg-accent transition-colors text-muted-foreground hover:text-foreground"
							onclick={toggleSort}
							title={m.genres_toggle_sort()}
						>
							{#if sortDirection === 'asc'}
								<ArrowDownUp class="h-4 w-4" />
							{:else}
								<ChevronsDownUp class="h-4 w-4" />
							{/if}
							<span class="text-xs">{sortDirection === 'asc' ? 'A-Z' : 'Z-A'}</span>
						</button>
					</div>

					<div class="rounded-lg border bg-card overflow-hidden">
						<div class="relative" style="max-height: 560px; overflow-y: auto;">
							<div class="sticky top-0 z-10">
								<div class="grid grid-cols-[1fr_1fr_auto] gap-0 text-sm py-3 px-4 font-medium text-muted-foreground border-b border-border bg-card/95 backdrop-blur">
									<div>{m.genres_col_original()}</div>
									<div>{m.genres_col_replacement()}</div>
									<div class="w-20 text-center">{m.genres_col_actions()}</div>
								</div>
							</div>
							<div class="min-h-0">
								{#if filteredAndSorted.length === 0 && searchQuery.trim()}
									<div class="py-12 text-center text-muted-foreground text-sm">
										{m.genres_no_match_search({ query: searchQuery })}
									</div>
								{:else}
									{#each filteredAndSorted as rep (rep.id)}
										<div class="grid grid-cols-[1fr_1fr_auto] gap-0 text-sm border-b border-border/50 last:border-b-0 hover:bg-accent/30 transition-colors">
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
															{m.genres_save()}
														</button>
														<button
															type="button"
															class="inline-flex items-center gap-0.5 px-2.5 py-1 text-xs border border-input rounded-md hover:bg-accent transition-colors"
															onclick={cancelEdit}
														>
															<X class="h-3 w-3" />
															{m.common_cancel()}
														</button>
													</div>
												</div>
												<div class="py-2 px-4"></div>
											{:else}
												<div class="py-2.5 px-4 font-mono text-sm whitespace-nowrap overflow-hidden text-ellipsis max-w-[200px]" title={rep.original}>
													{rep.original}
												</div>
												<div class="py-2.5 px-4 font-mono text-sm whitespace-nowrap overflow-hidden text-ellipsis max-w-[200px]" title={rep.replacement}>
													{rep.replacement}
												</div>
												<div class="py-2.5 px-4 flex items-center justify-center gap-0.5">
													<button
														type="button"
														class="text-muted-foreground hover:text-foreground transition-colors p-1 rounded"
														title={m.genres_edit()}
														onclick={() => startEdit(rep)}
													>
														<Pencil class="h-4 w-4" />
													</button>
													<button
														type="button"
														class="text-muted-foreground hover:text-destructive transition-colors p-1 rounded"
														title={m.genres_delete()}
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
								{m.genres_showing_of({ shown: filteredAndSorted.length, total: totalReplacements })}
							</p>
						{:else}
							<p class="text-xs text-muted-foreground">
								{m.genres_replacements_configured({ count: totalReplacements })}
							</p>
						{/if}

						{#if totalPages > 1}
							<div class="flex items-center gap-2">
								<span class="text-xs text-muted-foreground">
									{m.actresses_page_of({ current: currentPage, total: totalPages })}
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
									onclick={() => (currentPage = Math.min(totalPages, currentPage + 1))}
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
					{m.genres_next_scrape_note()}
				</p>
			</div>
		{/if}
	</div>
</div>