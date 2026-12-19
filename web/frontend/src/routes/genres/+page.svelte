<script lang="ts">
	import * as m from '$lib/paraglide/messages';
	import { fly } from 'svelte/transition';
	import { createMutation, useQueryClient } from '@tanstack/svelte-query';
	import { apiClient } from '$lib/api/client';
	import { toastStore } from '$lib/stores/toast';
	import { Plus, Loader2, X, Check, Tags, Ban, Star } from 'lucide-svelte';
	import Button from '$lib/components/ui/Button.svelte';
	import Card from '$lib/components/ui/Card.svelte';
	import ReplacementRulesManager, {
		type ReplacementLabels,
		type ReplacementRuleInput,
	} from '$lib/components/ReplacementRulesManager.svelte';
	import {
		createGenreReplacementsQuery,
		createIgnoredGenresQuery,
		createFavoriteGenresQuery,
	} from '$lib/query/queries';

	const queryClient = useQueryClient();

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

	const addIgnoredMutation = createMutation(() => ({
		mutationFn: (genre: string) => apiClient.addIgnoredGenre({ genre }),
		onSuccess: () => {
			newIgnored = '';
			void queryClient.invalidateQueries({ queryKey: ['genre-ignored'] });
			void queryClient.invalidateQueries({ queryKey: ['config'] });
		},
		onError: (err: Error) => {
			toastStore.error(err.message || m.genres_ignore_failed(), 4000);
		},
	}));

	const deleteIgnoredMutation = createMutation(() => ({
		mutationFn: (genre: string) => apiClient.deleteIgnoredGenre(genre),
		onSuccess: () => {
			void queryClient.invalidateQueries({ queryKey: ['genre-ignored'] });
			void queryClient.invalidateQueries({ queryKey: ['config'] });
		},
		onError: (err: Error) => {
			toastStore.error(err.message || m.genres_remove_ignored_failed(), 4000);
		},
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
		},
	}));

	const deleteFavoriteMutation = createMutation(() => ({
		mutationFn: (genre: string) => apiClient.deleteFavoriteGenre(genre),
		onSuccess: () => {
			void queryClient.invalidateQueries({ queryKey: ['genre-favorites'] });
			void queryClient.invalidateQueries({ queryKey: ['config'] });
		},
		onError: (err: Error) => {
			toastStore.error(err.message || m.genres_remove_favorite_failed(), 4000);
		},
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
		},
	}));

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

	const labels: ReplacementLabels = {
		title: m.genres_title(),
		subtitle: m.genres_subtitle(),
		exportButton: m.genres_export(),
		importButton: m.genres_import(),
		loadFailed: (error) => m.genres_load_failed_replacements({ error }),
		addHeading: m.genres_add_rule_heading(),
		originalLabel: m.genres_original_label(),
		originalPlaceholder: m.genres_original_ph(),
		replacementLabel: m.genres_replacement_label(),
		replacementPlaceholder: m.genres_replacement_ph(),
		addButton: m.common_add(),
		bothFieldsRequired: m.genres_both_fields_required(),
		bothFieldsRequiredEdit: m.genres_both_fields_required_edit(),
		added: (original, replacement) => m.genres_added({ original, replacement }),
		addFailed: m.genres_add_failed(),
		updated: (original, replacement) => m.genres_updated({ original, replacement }),
		updateFailed: m.genres_update_failed(),
		removed: m.genres_removed(),
		deleteFailed: m.genres_delete_failed(),
		exported: (count) => m.genres_exported({ count }),
		exportFailed: m.genres_export_failed(),
		importComplete: (imported, skipped, errors) =>
			m.genres_import_complete({ imported, skipped, errors }),
		importFailed: m.genres_import_failed(),
		expectedJsonArray: m.genres_expected_json_array(),
		noValidInFile: m.genres_no_valid_in_file(),
		importConfirm: (count) => m.genres_import_confirm({ count }),
		invalidJson: (error) => m.genres_invalid_json({ error }),
		loadingReplacements: m.genres_loading_replacements(),
		noneConfigured: m.genres_none_configured(),
		searchPlaceholder: m.genres_search_ph(),
		clearSearch: m.genres_clear_search(),
		toggleSort: m.genres_toggle_sort(),
		colOriginal: m.genres_col_original(),
		colReplacement: m.genres_col_replacement(),
		colActions: m.genres_col_actions(),
		noMatchSearch: (query) => m.genres_no_match_search({ query }),
		save: m.genres_save(),
		cancel: m.common_cancel(),
		edit: m.genres_edit(),
		delete: m.genres_delete(),
		showingOf: (shown, total) => m.genres_showing_of({ shown, total }),
		configuredCount: (count) => m.genres_replacements_configured({ count }),
		pageOf: (current, total) => m.actresses_page_of({ current, total }),
		nextScrapeNote: m.genres_next_scrape_note(),
	};

	function onCreate(input: ReplacementRuleInput) {
		return apiClient.createGenreReplacement({
			original: input.original,
			replacement: input.replacement,
		});
	}

	function onUpdate(input: ReplacementRuleInput) {
		return apiClient.updateGenreReplacement({
			original: input.original,
			replacement: input.replacement,
		});
	}

	function onDelete(id: number) {
		return apiClient.deleteGenreReplacement(id);
	}

	function onExport() {
		return apiClient.exportGenreReplacements();
	}

	function onImport(replacements: ReplacementRuleInput[]) {
		return apiClient.importGenreReplacements({
			replacements: replacements.map(({ original, replacement }) => ({
				original,
				replacement,
			})),
		});
	}
</script>

<ReplacementRulesManager
	idPrefix="genre"
	pageSize={500}
	queryKey="genre-replacements"
	exportFilename="genre-replacements.json"
	{labels}
	createListQuery={createGenreReplacementsQuery}
	{onCreate}
	{onUpdate}
	{onDelete}
	{onExport}
	{onImport}
>
	{#snippet icon()}
		<Tags class="h-6 w-6 text-primary" />
	{/snippet}
	{#snippet beforeRules()}
		<div in:fly|local={{ y: 8, duration: 180, delay: 40 }}>
			<Card class="p-5">
				<div class="flex items-center gap-2 mb-1">
					<Ban class="h-4 w-4 text-primary" />
					<h2 class="text-lg font-semibold">{m.genres_ignored_heading()}</h2>
					<span class="text-xs text-muted-foreground"
						>{m.genres_ignored_excluded({ count: ignoredGenres.length })}</span
					>
				</div>
				<p class="text-xs text-muted-foreground mb-3">
					{m.genres_ignored_desc()}
				</p>
				{#if ignoredError}
					<p class="text-sm text-destructive mb-2">
						{m.genres_load_failed({ error: ignoredError })}
					</p>
				{:else if ignoredLoading}
					<div class="flex items-center gap-2 text-sm text-muted-foreground">
						<Loader2 class="h-4 w-4 animate-spin" />
						{m.genres_loading()}
					</div>
				{:else}
					<div class="flex flex-wrap gap-2 mb-3">
						{#if ignoredGenres.length === 0}
							<span class="text-sm text-muted-foreground"
								>{m.genres_ignored_empty()}</span
							>
						{:else}
							{#each ignoredGenres as genre (genre)}
								<span
									class="inline-flex items-center gap-1 rounded-full border border-border bg-muted/40 py-1 pl-3 pr-1 text-sm"
								>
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
					<span class="text-xs text-muted-foreground"
						>{m.genres_favorites_saved({ count: favoriteGenres.length })}</span
					>
				</div>
				<p class="text-xs text-muted-foreground mb-3">
					{m.genres_favorites_desc()}
				</p>
				{#if favoritesError}
					<p class="text-sm text-destructive mb-2">
						{m.genres_load_failed({ error: favoritesError })}
					</p>
				{:else if favoritesLoading}
					<div class="flex items-center gap-2 text-sm text-muted-foreground">
						<Loader2 class="h-4 w-4 animate-spin" />
						{m.genres_loading()}
					</div>
				{:else}
					<div class="flex flex-wrap gap-2 mb-3">
						{#if favoriteGenres.length === 0}
							<span class="text-sm text-muted-foreground"
								>{m.genres_favorites_empty()}</span
							>
						{:else}
							{#each favoriteGenres as genre (genre)}
								<span
									class="inline-flex items-center gap-1 rounded-full border border-border bg-primary/10 py-1 pl-3 pr-1 text-sm"
								>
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
						<p class="text-xs font-medium text-muted-foreground mb-2">
							{m.genres_bulk_heading()}
						</p>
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
								disabled={replaceFavoritesMutation.isPending ||
									!bulkFavorites.trim()}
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
	{/snippet}
</ReplacementRulesManager>
