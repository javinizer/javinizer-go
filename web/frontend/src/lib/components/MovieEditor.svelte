<script lang="ts">
	import { untrack } from 'svelte';
	import * as m from '$lib/paraglide/messages';
	import type { Movie, Genre, FieldDifference } from '$lib/api/types';
	import { apiClient } from '$lib/api/client';
	import { CircleAlert, LoaderCircle, X, Plus, Check, Star } from 'lucide-svelte';
	import NfoDiffBadge from './NfoDiffBadge.svelte';
	import { buildDisplayTitlePreviewSignature } from '$lib/utils/display-title-preview';

	interface Props {
		movie: Movie;
		originalMovie: Movie;
		onUpdate: (movie: Movie) => void;
		fieldSources?: Record<string, string>;
		showFieldSources?: boolean;
		jobId?: string;
		resultId?: string;
		profileId?: string;
		nfoDifferences?: FieldDifference[];
		favoriteGenres?: string[];
		favoritedGenreNames?: Set<string>;
		onAddFavorite?: (genre: string) => void;
		onRemoveFavorite?: (genre: string) => void;
		favoriteMutationPending?: boolean;
		compact?: boolean;
	}

	let { movie, originalMovie, onUpdate, fieldSources, showFieldSources = false, jobId, resultId, profileId, nfoDifferences, favoriteGenres = [], favoritedGenreNames = new Set<string>(), onAddFavorite, onRemoveFavorite, favoriteMutationPending = false, compact = false }: Props = $props();

	// Create a local editable copy - initialized by effect
	let editedMovie = $state<Movie>({} as Movie);

	// Genre input state
	let newGenreInput = $state('');

	let previewDisplayTitle = $state<string | null>(null);
	let previewLoading = $state(false);
	let previewError = $state(false);
	let previewTimer: ReturnType<typeof setTimeout> | undefined;
	let previewGeneration = 0;

	const previewSignature = $derived(buildDisplayTitlePreviewSignature(editedMovie));
	const previewRequestKey = $derived(JSON.stringify([jobId ?? '', resultId ?? '', profileId ?? '', previewSignature]));

	let previewTargetKey = '';

	$effect(() => {
		const [jid, rid] = JSON.parse(previewRequestKey) as [string, string, string, string];
		const gen = ++previewGeneration;
		clearTimeout(previewTimer);
		const targetKey = JSON.stringify([jid, rid]);
		if (targetKey !== previewTargetKey) {
			previewTargetKey = targetKey;
			previewDisplayTitle = null;
			previewLoading = false;
			previewError = false;
		}
		if (!jid || !rid) {
			previewDisplayTitle = null;
			previewLoading = false;
			previewError = false;
			return;
		}
		previewLoading = true;
		previewError = false;
		// stale-while-revalidate: keep the last rendered title visible; a
		// refire (including poll-driven rebases) must not blank the pane.
		const snapshot = untrack(() => ({ ...editedMovie }));
		previewTimer = setTimeout(async () => {
			try {
				const resp = await apiClient.previewDisplayTitle(jid, rid, { movie: snapshot });
				if (gen !== previewGeneration) return;
				previewDisplayTitle = resp.display_title || null;
				previewError = false;
			} catch {
				if (gen !== previewGeneration) return;
				previewError = true;
			} finally {
				if (gen === previewGeneration) {
					previewLoading = false;
				}
			}
		}, 200);
		return () => clearTimeout(previewTimer);
	});

	// Sync editedMovie when movie prop changes (including initial mount)
	$effect(() => {
		editedMovie = { ...movie };
	});

	// Track which fields have been modified
	function isModified(field: keyof Movie): boolean {
		return editedMovie[field] !== originalMovie[field];
	}

	function diffFor(field: string): FieldDifference | undefined {
		return nfoDifferences?.find((d) => d.field === field);
	}

	function sourceText(...fieldKeys: string[]): string | null {
		if (!showFieldSources || !fieldSources) return null;
		for (const fieldKey of fieldKeys) {
			const rawSource = fieldSources[fieldKey];
			if (!rawSource) continue;

			const source = rawSource.trim();
			if (!source) continue;

			const normalized = source.toLowerCase();
			if (normalized === 'nfo') return m.movie_via_nfo();
			if (normalized === 'merged') return m.movie_via_merged();
			if (normalized === 'empty') return m.movie_empty_source();
			return m.movie_via_source({ source });
		}
		return null;
	}

	function handleDateChange(e: Event) {
		const target = e.target as HTMLInputElement;
		if (target.value) {
			editedMovie.release_date = new Date(target.value + 'T00:00:00Z').toISOString();
		} else {
			editedMovie.release_date = undefined;
		}
		onUpdate(editedMovie);
	}

	// Format date for input field (handle invalid dates safely)
	const formattedDate = $derived.by(() => {
		if (!editedMovie.release_date) return '';
		const date = new Date(editedMovie.release_date);
		if (isNaN(date.getTime())) return '';
		return date.toISOString().split('T')[0];
	});

	// Genre management functions
	function normalizeGenreName(name: string): string {
		return name.trim().toLowerCase();
	}

	function isGenrePresent(genres: Genre[] | undefined, name: string): boolean {
		const normalized = normalizeGenreName(name);
		if (!normalized) return false;
		return genres?.some(g => normalizeGenreName(g.name) === normalized) ?? false;
	}

	function addGenre(name?: string) {
		const value = (name ?? newGenreInput).trim();
		if (!value) return;
		if (isGenrePresent(editedMovie.genres, value)) {
			if (!name) newGenreInput = '';
			return;
		}
		if (!editedMovie.genres) {
			editedMovie.genres = [];
		}
		editedMovie.genres = [...editedMovie.genres, { name: value }];
		if (!name) newGenreInput = '';
		onUpdate(editedMovie);
	}

	function removeGenre(genreName: string) {
		if (!editedMovie.genres) return;
		const normalized = normalizeGenreName(genreName);
		editedMovie.genres = editedMovie.genres.filter(g => normalizeGenreName(g.name) !== normalized);
		onUpdate(editedMovie);
	}

	function handleGenreKeydown(e: KeyboardEvent) {
		if (e.key === 'Enter') {
			e.preventDefault();
			addGenre();
		}
	}

	const sortedFavoriteGenres = $derived.by(() => {
		const seen = new Set<string>();
		const unique: string[] = [];
		for (const g of favoriteGenres) {
			const trimmed = g.trim();
			if (!trimmed) continue;
			const key = trimmed.toLocaleLowerCase();
			if (seen.has(key)) continue;
			seen.add(key);
			unique.push(trimmed);
		}
		return unique.sort((a, b) => a.localeCompare(b));
	});
	const favoritedNameByKey = $derived.by(() => {
		const map = new Map<string, string>();
		for (const g of favoriteGenres) {
			const trimmed = g.trim();
			if (!trimmed) continue;
			map.set(trimmed.toLowerCase(), trimmed);
		}
		return map;
	});
	const presentGenreNames = $derived.by(() => {
		const set = new Set<string>();
		editedMovie.genres?.forEach(g => set.add(normalizeGenreName(g.name)));
		return set;
	});
</script>

<div class="{compact ? 'space-y-3' : 'space-y-4'}">
	<div class="grid grid-flow-dense grid-cols-1 md:grid-cols-2 {compact ? 'xl:grid-cols-3 2xl:grid-cols-4 gap-x-4 gap-y-3' : 'gap-4'}">
		<!-- ID -->
		<div>
			<label class="flex items-center gap-2 text-sm font-medium mb-1">
				{m.movie_field_movie_id()}
				{#if sourceText('id')}
					<span class="text-xs font-normal text-muted-foreground">{sourceText('id')}</span>
				{/if}
				{#if isModified('id')}
					<CircleAlert class="h-3 w-3 text-orange-600 dark:text-orange-400" />
				{/if}
			</label>
			<input
				type="text"
				bind:value={editedMovie.id}
				onchange={() => onUpdate(editedMovie)}
				class="w-full px-3 py-2 border rounded-md bg-background focus:ring-2 focus:ring-primary focus:border-primary transition-all"
			/>
		</div>

		<!-- Content ID -->
		<div>
			<label class="flex items-center gap-2 text-sm font-medium mb-1">
				{m.movie_field_content_id()}
				{#if sourceText('content_id', 'code')}
					<span class="text-xs font-normal text-muted-foreground">{sourceText('content_id', 'code')}</span>
				{/if}
				{#if isModified('code')}
					<CircleAlert class="h-3 w-3 text-orange-600 dark:text-orange-400" />
				{/if}
				{#if diffFor('content_id')}<NfoDiffBadge diff={diffFor('content_id')!} />{/if}
			</label>
			<input
				type="text"
				bind:value={editedMovie.code}
				onchange={() => onUpdate(editedMovie)}
				class="w-full px-3 py-2 border rounded-md bg-background focus:ring-2 focus:ring-primary focus:border-primary transition-all"
			/>
		</div>

		<!-- Title -->
		<div class="md:col-span-2">
			<label class="flex items-center gap-2 text-sm font-medium mb-1">
				{m.movie_field_title()}
				{#if sourceText('title')}
					<span class="text-xs font-normal text-muted-foreground">{sourceText('title')}</span>
				{/if}
				{#if isModified('title')}
					<CircleAlert class="h-3 w-3 text-orange-600 dark:text-orange-400" />
				{/if}
				{#if diffFor('title')}<NfoDiffBadge diff={diffFor('title')!} />{/if}
			</label>
			<input
				type="text"
				bind:value={editedMovie.title}
				onchange={() => onUpdate(editedMovie)}
				class="w-full px-3 py-2 border rounded-md bg-background focus:ring-2 focus:ring-primary focus:border-primary transition-all"
			/>
			{#if jobId && resultId}
				<div class="mt-1.5 min-h-4">
					{#if previewDisplayTitle !== null}
						<p class="text-xs text-muted-foreground flex items-center gap-1">
							{m.movie_display_title_preview_label()}:
							<span class="font-medium text-foreground">{previewDisplayTitle}</span>
							{#if previewLoading}
								<LoaderCircle class="h-3 w-3 animate-spin shrink-0" />
							{:else if previewError}
								<CircleAlert class="h-3 w-3 text-orange-600 dark:text-orange-400 shrink-0" />
							{/if}
						</p>
					{:else if previewLoading}
						<p class="text-xs text-muted-foreground flex items-center gap-1">
							<LoaderCircle class="h-3 w-3 animate-spin" />
							{m.movie_display_title_preview_loading()}
						</p>
					{:else if previewError}
						<p class="text-xs text-muted-foreground">{m.movie_display_title_preview_error()}</p>
					{/if}
				</div>
			{/if}
		</div>

		<!-- Original Title -->
		<div class="md:col-span-2">
			<label class="flex items-center gap-2 text-sm font-medium mb-1">
				{m.movie_field_original_title()}
				{#if sourceText('original_title')}
					<span class="text-xs font-normal text-muted-foreground">{sourceText('original_title')}</span>
				{/if}
				{#if isModified('original_title')}
					<CircleAlert class="h-3 w-3 text-orange-600 dark:text-orange-400" />
				{/if}
			</label>
			<input
				type="text"
				bind:value={editedMovie.original_title}
				onchange={() => onUpdate(editedMovie)}
				class="w-full px-3 py-2 border rounded-md bg-background focus:ring-2 focus:ring-primary focus:border-primary transition-all"
			/>
		</div>

		<!-- Description -->
		<div class="md:col-span-2 {compact ? 'xl:col-span-3 2xl:col-span-4' : ''}">
			<label class="flex items-center gap-2 text-sm font-medium mb-1">
				{m.movie_field_description()}
				{#if sourceText('description')}
					<span class="text-xs font-normal text-muted-foreground">{sourceText('description')}</span>
				{/if}
				{#if isModified('description')}
					<CircleAlert class="h-3 w-3 text-orange-600 dark:text-orange-400" />
				{/if}
				{#if diffFor('description')}<NfoDiffBadge diff={diffFor('description')!} />{/if}
			</label>
			<textarea
				bind:value={editedMovie.description}
				onchange={() => onUpdate(editedMovie)}
				rows="4"
				class="w-full px-3 py-2 border rounded-md bg-background focus:ring-2 focus:ring-primary focus:border-primary transition-all"
			></textarea>
		</div>

		<!-- Release Date -->
		<div>
			<label class="flex items-center gap-2 text-sm font-medium mb-1">
				{m.movie_field_release_date()}
				{#if sourceText('release_date')}
					<span class="text-xs font-normal text-muted-foreground">{sourceText('release_date')}</span>
				{/if}
				{#if isModified('release_date')}
					<CircleAlert class="h-3 w-3 text-orange-600 dark:text-orange-400" />
				{/if}
				{#if diffFor('release_date')}<NfoDiffBadge diff={diffFor('release_date')!} />{/if}
			</label>
			<input
				type="date"
				value={formattedDate}
				onchange={handleDateChange}
				class="w-full px-3 py-2 border rounded-md bg-background focus:ring-2 focus:ring-primary focus:border-primary transition-all"
			/>
		</div>

		<!-- Runtime -->
		<div>
			<label class="flex items-center gap-2 text-sm font-medium mb-1">
				{m.movie_field_runtime()}
				{#if sourceText('runtime')}
					<span class="text-xs font-normal text-muted-foreground">{sourceText('runtime')}</span>
				{/if}
				{#if isModified('runtime')}
					<CircleAlert class="h-3 w-3 text-orange-600 dark:text-orange-400" />
				{/if}
				{#if diffFor('runtime')}<NfoDiffBadge diff={diffFor('runtime')!} />{/if}
			</label>
			<input
				type="number"
				bind:value={editedMovie.runtime}
				onchange={() => onUpdate(editedMovie)}
				min="0"
				class="w-full px-3 py-2 border rounded-md bg-background focus:ring-2 focus:ring-primary focus:border-primary transition-all"
			/>
		</div>

		<!-- Director -->
		<div>
			<label class="flex items-center gap-2 text-sm font-medium mb-1">
				{m.movie_field_director()}
				{#if sourceText('director')}
					<span class="text-xs font-normal text-muted-foreground">{sourceText('director')}</span>
				{/if}
				{#if isModified('director')}
					<CircleAlert class="h-3 w-3 text-orange-600 dark:text-orange-400" />
				{/if}
				{#if diffFor('director')}<NfoDiffBadge diff={diffFor('director')!} />{/if}
			</label>
			<input
				type="text"
				bind:value={editedMovie.director}
				onchange={() => onUpdate(editedMovie)}
				class="w-full px-3 py-2 border rounded-md bg-background focus:ring-2 focus:ring-primary focus:border-primary transition-all"
			/>
		</div>

		<!-- Maker -->
		<div>
			<label class="flex items-center gap-2 text-sm font-medium mb-1">
				{m.movie_field_maker()}
				{#if sourceText('maker')}
					<span class="text-xs font-normal text-muted-foreground">{sourceText('maker')}</span>
				{/if}
				{#if isModified('maker')}
					<CircleAlert class="h-3 w-3 text-orange-600 dark:text-orange-400" />
				{/if}
				{#if diffFor('maker')}<NfoDiffBadge diff={diffFor('maker')!} />{/if}
			</label>
			<input
				type="text"
				bind:value={editedMovie.maker}
				onchange={() => onUpdate(editedMovie)}
				class="w-full px-3 py-2 border rounded-md bg-background focus:ring-2 focus:ring-primary focus:border-primary transition-all"
			/>
		</div>

		<!-- Label -->
		<div>
			<label class="flex items-center gap-2 text-sm font-medium mb-1">
				{m.movie_field_label()}
				{#if sourceText('label')}
					<span class="text-xs font-normal text-muted-foreground">{sourceText('label')}</span>
				{/if}
				{#if isModified('label')}
					<CircleAlert class="h-3 w-3 text-orange-600 dark:text-orange-400" />
				{/if}
				{#if diffFor('label')}<NfoDiffBadge diff={diffFor('label')!} />{/if}
			</label>
			<input
				type="text"
				bind:value={editedMovie.label}
				onchange={() => onUpdate(editedMovie)}
				class="w-full px-3 py-2 border rounded-md bg-background focus:ring-2 focus:ring-primary focus:border-primary transition-all"
			/>
		</div>

		<!-- Series -->
		<div>
			<label class="flex items-center gap-2 text-sm font-medium mb-1">
				{m.movie_field_series()}
				{#if sourceText('series')}
					<span class="text-xs font-normal text-muted-foreground">{sourceText('series')}</span>
				{/if}
				{#if isModified('series')}
					<CircleAlert class="h-3 w-3 text-orange-600 dark:text-orange-400" />
				{/if}
				{#if diffFor('series')}<NfoDiffBadge diff={diffFor('series')!} />{/if}
			</label>
			<input
				type="text"
				bind:value={editedMovie.series}
				onchange={() => onUpdate(editedMovie)}
				class="w-full px-3 py-2 border rounded-md bg-background focus:ring-2 focus:ring-primary focus:border-primary transition-all"
			/>
		</div>

		<!-- Rating Score + Votes share one grid cell so the dense flow has no holes -->
		<div class="grid grid-cols-2 gap-x-4 {compact ? 'md:col-span-2 xl:col-span-1' : ''}">
		<div>
			<label class="flex items-center gap-2 text-sm font-medium mb-1">
				{m.movie_field_rating_score()}
				{#if sourceText('rating_score')}
					<span class="text-xs font-normal text-muted-foreground">{sourceText('rating_score')}</span>
				{/if}
				{#if isModified('rating_score')}
					<CircleAlert class="h-3 w-3 text-orange-600 dark:text-orange-400" />
				{/if}
				{#if diffFor('rating')}<NfoDiffBadge diff={diffFor('rating')!} />{/if}
			</label>
			<input
				type="number"
				bind:value={editedMovie.rating_score}
				onchange={() => onUpdate(editedMovie)}
				min="0"
				max="10"
				step="0.1"
				placeholder="0.0"
				class="w-full px-3 py-2 border rounded-md bg-background focus:ring-2 focus:ring-primary focus:border-primary transition-all"
			/>
			{#if editedMovie.rating_score !== undefined && editedMovie.rating_score !== null}
				<p class="text-xs text-muted-foreground mt-1">
					{m.movie_rating_display({ score: editedMovie.rating_score.toFixed(1) })}
					{#if editedMovie.rating_votes}
						{editedMovie.rating_votes === 1 ? m.movie_rating_vote_one({ votes: editedMovie.rating_votes }) : m.movie_rating_votes({ votes: editedMovie.rating_votes })}
					{/if}
				</p>
			{/if}
		</div>

		<!-- Rating Votes -->
		<div>
			<label class="flex items-center gap-2 text-sm font-medium mb-1">
				{m.movie_field_rating_votes()}
				{#if sourceText('rating_votes')}
					<span class="text-xs font-normal text-muted-foreground">{sourceText('rating_votes')}</span>
				{/if}
				{#if isModified('rating_votes')}
					<CircleAlert class="h-3 w-3 text-orange-600 dark:text-orange-400" />
				{/if}
			</label>
			<input
				type="number"
				bind:value={editedMovie.rating_votes}
				onchange={() => onUpdate(editedMovie)}
				min="0"
				step="1"
				placeholder="0"
				class="w-full px-3 py-2 border rounded-md bg-background focus:ring-2 focus:ring-primary focus:border-primary transition-all"
			/>
		</div>
		</div>

		<!-- Genres -->
		<div class="md:col-span-2 {compact ? 'xl:col-span-3 2xl:col-span-4' : ''}">
			<label class="flex items-center gap-2 text-sm font-medium mb-1">
				{m.movie_field_genres()}
				{#if sourceText('genres')}
					<span class="text-xs font-normal text-muted-foreground">{sourceText('genres')}</span>
				{/if}
				{#if isModified('genres')}
					<CircleAlert class="h-3 w-3 text-orange-600 dark:text-orange-400" />
				{/if}
				{#if diffFor('genres')}<NfoDiffBadge diff={diffFor('genres')!} />{/if}
			</label>

			<!-- Cloud tags display -->
			<div class="w-full px-3 py-2.5 border rounded-lg min-h-11.5 flex flex-wrap gap-2 items-center bg-background focus-within:ring-2 focus-within:ring-primary/20 focus-within:border-primary transition-all">
				{#if editedMovie.genres && editedMovie.genres.length > 0}
					{#each editedMovie.genres as genre}
						<span class="inline-flex items-center gap-1.5 px-3 py-1.5 bg-linear-to-br from-primary/10 to-primary/5 text-primary rounded-full text-sm font-medium hover:from-primary/15 hover:to-primary/10 transition-all shadow-sm border border-primary/10">
							<span class="leading-none">{genre.name}</span>
							{#if onAddFavorite && onRemoveFavorite}
								{@const isFavorited = favoritedGenreNames.has(normalizeGenreName(genre.name))}
								{@const storedFavoriteName = favoritedNameByKey.get(normalizeGenreName(genre.name)) ?? genre.name}
								{@const favoriteLabel = isFavorited
									? m.movie_genre_remove_from_favorites_title({ name: genre.name })
									: m.movie_genre_add_to_favorites_title({ name: genre.name })}
								<button
									type="button"
									disabled={favoriteMutationPending}
									onclick={() => isFavorited ? onRemoveFavorite?.(storedFavoriteName) : onAddFavorite?.(genre.name)}
									class="ml-0.5 p-0.5 rounded-full hover:bg-primary/20 transition-all opacity-70 hover:opacity-100 disabled:opacity-50 disabled:cursor-not-allowed"
									aria-label={favoriteLabel}
									title={favoriteLabel}
								>
									{#if isFavorited}
										<Star class="h-3.5 w-3.5 fill-current" />
									{:else}
										<Star class="h-3.5 w-3.5" />
									{/if}
								</button>
							{/if}
							<button
								type="button"
								onclick={() => removeGenre(genre.name)}
								class="ml-0.5 -mr-1 p-0.5 rounded-full hover:bg-primary/20 transition-all opacity-70 hover:opacity-100"
								title={m.movie_genre_remove_title({ name: genre.name })}
							>
								<X class="h-3.5 w-3.5" />
							</button>
						</span>
					{/each}
				{/if}

				<!-- Input for adding new genre -->
				<div class="flex-1 min-w-35 inline-flex items-center gap-2">
					<input
						type="text"
						bind:value={newGenreInput}
						onkeydown={handleGenreKeydown}
						placeholder={editedMovie.genres && editedMovie.genres.length > 0 ? m.movie_genre_add_another_ph() : m.movie_genre_add_first_ph()}
						class="flex-1 outline-none bg-transparent text-foreground text-sm min-w-0 placeholder:text-muted-foreground/60"
					/>
					{#if newGenreInput.trim()}
						<button
							type="button"
							onclick={() => addGenre()}
							class="p-1.5 rounded-full bg-primary/10 hover:bg-primary/20 text-primary transition-all hover:scale-110"
							title={m.movie_genre_add_title()}
						>
							<Plus class="h-3.5 w-3.5" />
						</button>
					{/if}
				</div>
			</div>

			<p class="text-xs text-muted-foreground mt-1.5 flex items-center gap-1">
				<kbd class="px-1.5 py-0.5 bg-accent rounded text-xs font-mono border">Enter</kbd>
				{m.movie_genre_enter_hint()}
				{#if editedMovie.genres && editedMovie.genres.length > 0}
					{m.movie_genre_remove_hint({ icon: '✕' })}
				{/if}
			</p>

			{#if sortedFavoriteGenres.length > 0}
				<div class="mt-2 flex flex-wrap gap-1.5 items-center" role="group" aria-label={m.movie_genre_favorites_label()}>
					<span class="text-xs text-muted-foreground mr-0.5">{m.movie_genre_favorites_label()}</span>
					{#each sortedFavoriteGenres as favorite (favorite)}
						{@const added = presentGenreNames.has(normalizeGenreName(favorite))}
						{@const label = added
							? m.movie_genre_favorite_already_added_title({ name: favorite })
							: m.movie_genre_favorite_add_title({ name: favorite })}
						<span title={label}>
							<button
								type="button"
								disabled={added}
								onclick={() => addGenre(favorite)}
								aria-label={label}
								class="inline-flex items-center gap-1 px-2.5 py-1 rounded-full text-xs font-medium transition-all border disabled:cursor-not-allowed
									{added
										? 'bg-muted text-muted-foreground border-muted opacity-60'
										: 'bg-primary/5 text-primary border-primary/10 hover:bg-primary/10 hover:border-primary/20'}"
							>
								{#if added}
									<Check class="h-3 w-3" />
								{/if}
								<span class="leading-none">{favorite}</span>
							</button>
						</span>
					{/each}
				</div>
			{/if}
		</div>
	</div>
</div>