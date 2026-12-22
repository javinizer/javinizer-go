<script lang="ts">
	import * as m from '$lib/paraglide/messages';
	import type { Snippet } from 'svelte';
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

	function genreMutation<TArg, TRes>(
		queryKey: string,
		mutationFn: (arg: TArg) => Promise<TRes>,
		fallbackError: () => string,
		onDone?: (res: TRes) => void,
	) {
		return createMutation(() => ({
			mutationFn,
			onSuccess: (res) => {
				onDone?.(res);
				void queryClient.invalidateQueries({ queryKey: [queryKey] });
				void queryClient.invalidateQueries({ queryKey: ['config'] });
			},
			onError: (err: Error) => toastStore.error(err.message || fallbackError(), 4000),
		}));
	}

	const addIgnoredMutation = genreMutation(
		'genre-ignored',
		(genre: string) => apiClient.addIgnoredGenre({ genre }),
		m.genres_ignore_failed,
		() => { newIgnored = ''; },
	);
	const deleteIgnoredMutation = genreMutation(
		'genre-ignored',
		(genre: string) => apiClient.deleteIgnoredGenre(genre),
		m.genres_remove_ignored_failed,
	);
	const addFavoriteMutation = genreMutation(
		'genre-favorites',
		(genre: string) => apiClient.addFavoriteGenre({ genre }),
		m.genres_add_favorite_failed,
		() => { newFavorite = ''; },
	);
	const deleteFavoriteMutation = genreMutation(
		'genre-favorites',
		(genre: string) => apiClient.deleteFavoriteGenre(genre),
		m.genres_remove_favorite_failed,
	);
	const replaceFavoritesMutation = genreMutation(
		'genre-favorites',
		(genres: string[]) => apiClient.replaceFavoriteGenres({ genres }),
		m.genres_save_favorites_failed,
		(res) => {
			bulkFavorites = '';
			toastStore.success(m.genres_favorites_saved({ count: res.count }), 3000);
		},
	);

	function submitGenre(value: string, emptyMsg: string, mutate: (genre: string) => void) {
		const genre = value.trim();
		if (!genre) {
			toastStore.error(emptyMsg, 3000);
			return;
		}
		mutate(genre);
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

	const labels: ReplacementLabels = {
		title: m.field_genres(),
		subtitle: m.genres_subtitle(),
		exportButton: m.common_export(),
		importButton: m.common_import(),
		loadFailed: (error) => m.genres_load_failed_replacements({ error }),
		addHeading: m.genres_add_rule_heading(),
		originalLabel: m.replacements_original(),
		originalPlaceholder: m.genres_original_ph(),
		replacementLabel: m.replacements_replacement(),
		replacementPlaceholder: m.genres_replacement_ph(),
		addButton: m.common_add(),
		bothFieldsRequired: m.replacements_both_fields_required(),
		bothFieldsRequiredEdit: m.replacements_both_fields_required_edit(),
		added: (original, replacement) => m.genres_added({ original, replacement }),
		addFailed: m.genres_add_failed(),
		updated: (original, replacement) => m.genres_updated({ original, replacement }),
		updateFailed: m.genres_update_failed(),
		removed: m.genres_removed(),
		deleteFailed: m.genres_delete_failed(),
		exported: (count) => m.genres_exported({ count }),
		exportFailed: m.genres_export_failed(),
		importComplete: (imported, skipped, errors) =>
			m.common_import_complete({ imported, skipped, errors }),
		importFailed: m.genres_import_failed(),
		expectedJsonArray: m.common_expected_json_array(),
		noValidInFile: m.replacements_no_valid_in_file(),
		importConfirm: (count) => m.genres_import_confirm({ count }),
		invalidJson: (error) => m.common_invalid_json({ error }),
		loadingReplacements: m.genres_loading_replacements(),
		noneConfigured: m.genres_none_configured(),
		searchPlaceholder: m.replacements_search_ph(),
		clearSearch: m.common_clear_search(),
		toggleSort: m.replacements_toggle_sort(),
		colOriginal: m.replacements_original(),
		colReplacement: m.replacements_replacement(),
		colActions: m.common_actions(),
		noMatchSearch: (query) => m.replacements_no_match_search({ query }),
		save: m.common_save(),
		cancel: m.common_cancel(),
		edit: m.common_edit(),
		delete: m.common_delete(),
		showingOf: (shown, total) => m.replacements_showing_of({ shown, total }),
		configuredCount: (count) => m.replacements_configured_count({ count }),
		pageOf: (current, total) => m.actresses_page_of({ current, total }),
		nextScrapeNote: m.replacements_next_scrape_note(),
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

{#snippet genreListCard(opts: {
	delay: number;
	heading: string;
	countLabel: string;
	description: string;
	error: string | null;
	loading: boolean;
	genres: string[];
	emptyText: string;
	chipClass: string;
	removeTitle: string;
	onRemove: (genre: string) => void;
	removing: boolean;
	value: string;
	onValueChange: (val: string) => void;
	placeholder: string;
	onAdd: () => void;
	adding: boolean;
	addLabel: string;
	icon: typeof Ban;
	extra?: Snippet;
})}
	{@const Icon = opts.icon}
	<div in:fly|local={{ y: 8, duration: 180, delay: opts.delay }}>
		<Card class="p-5">
			<div class="flex items-center gap-2 mb-1">
				<Icon class="h-4 w-4 text-primary" />
				<h2 class="text-lg font-semibold">{opts.heading}</h2>
				<span class="text-xs text-muted-foreground">{opts.countLabel}</span>
			</div>
			<p class="text-xs text-muted-foreground mb-3">
				{opts.description}
			</p>
			{#if opts.error}
				<p class="text-sm text-destructive mb-2">
					{m.genres_load_failed({ error: opts.error })}
				</p>
			{:else if opts.loading}
				<div class="flex items-center gap-2 text-sm text-muted-foreground">
					<Loader2 class="h-4 w-4 animate-spin" />
					{m.common_loading()}
				</div>
			{:else}
				<div class="flex flex-wrap gap-2 mb-3">
					{#if opts.genres.length === 0}
						<span class="text-sm text-muted-foreground">{opts.emptyText}</span>
					{:else}
						{#each opts.genres as genre (genre)}
							<span
								class="inline-flex items-center gap-1 rounded-full border border-border py-1 pl-3 pr-1 text-sm {opts.chipClass}"
							>
								{genre}
								<button
									type="button"
									class="ml-0.5 rounded-full p-0.5 text-muted-foreground hover:text-destructive hover:bg-destructive/10 transition-colors"
									title={opts.removeTitle}
									onclick={() => opts.onRemove(genre)}
									disabled={opts.removing}
								>
									<X class="h-3.5 w-3.5" />
								</button>
							</span>
						{/each}
					{/if}
				</div>
				<div class="flex items-center gap-2 {opts.extra ? 'mb-3' : ''}">
					<input
						type="text"
						value={opts.value}
						oninput={(e) => opts.onValueChange(e.currentTarget.value)}
						placeholder={opts.placeholder}
						onkeydown={(e) => {
							if (e.key === 'Enter') {
								e.preventDefault();
								opts.onAdd();
							}
						}}
						class="flex-1 rounded-md border border-input bg-background px-3 py-2 text-sm placeholder:text-muted-foreground focus:outline-none focus:ring-2 focus:ring-ring"
					/>
					<Button
						type="button"
						size="sm"
						onclick={opts.onAdd}
						disabled={opts.adding || !opts.value.trim()}
					>
						{#if opts.adding}
							<Loader2 class="h-4 w-4 animate-spin mr-1" />
						{:else}
							<Plus class="h-4 w-4 mr-1" />
						{/if}
						{opts.addLabel}
					</Button>
				</div>
				{#if opts.extra}
					{@render opts.extra()}
				{/if}
			{/if}
		</Card>
	</div>
{/snippet}

{#snippet bulkFavoritesSection()}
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
{/snippet}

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
		{@render genreListCard({
			delay: 40,
			heading: m.genres_ignored_heading(),
			countLabel: m.genres_ignored_excluded({ count: ignoredGenres.length }),
			description: m.genres_ignored_desc(),
			error: ignoredError,
			loading: ignoredLoading,
			genres: ignoredGenres,
			emptyText: m.genres_ignored_empty(),
			chipClass: 'bg-muted/40',
			removeTitle: m.genres_stop_ignoring(),
			onRemove: (genre) => deleteIgnoredMutation.mutate(genre),
			removing: deleteIgnoredMutation.isPending,
			value: newIgnored,
			onValueChange: (val) => (newIgnored = val),
			placeholder: m.genres_genre_to_ignore_ph(),
			onAdd: () => submitGenre(newIgnored, m.genres_enter_to_ignore(), (g) => addIgnoredMutation.mutate(g)),
			adding: addIgnoredMutation.isPending,
			addLabel: m.genres_ignore(),
			icon: Ban,
		})}

		{@render genreListCard({
			delay: 80,
			heading: m.genres_favorites_heading(),
			countLabel: m.genres_favorites_saved({ count: favoriteGenres.length }),
			description: m.genres_favorites_desc(),
			error: favoritesError,
			loading: favoritesLoading,
			genres: favoriteGenres,
			emptyText: m.genres_favorites_empty(),
			chipClass: 'bg-primary/10',
			removeTitle: m.genres_remove_favorite(),
			onRemove: (genre) => deleteFavoriteMutation.mutate(genre),
			removing: deleteFavoriteMutation.isPending,
			value: newFavorite,
			onValueChange: (val) => (newFavorite = val),
			placeholder: m.genres_favorite_ph(),
			onAdd: () => submitGenre(newFavorite, m.genres_enter_to_favorite(), (g) => addFavoriteMutation.mutate(g)),
			adding: addFavoriteMutation.isPending,
			addLabel: m.common_add(),
			icon: Star,
			extra: bulkFavoritesSection,
		})}
	{/snippet}
</ReplacementRulesManager>
