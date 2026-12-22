<script lang="ts">
	import * as m from '$lib/paraglide/messages';
	import { onDestroy, untrack } from 'svelte';
	import type { BeginCreditMutation } from '$lib/utils/credit-mutation';
	import { flip } from 'svelte/animate';
	import { quintOut } from 'svelte/easing';
	import { alertDialog, confirmDialog } from '$lib/stores/dialog.svelte';
	import { apiClient } from '$lib/api/client';
	import type { Movie, Actress, ActressAliasGroup, MovieCredit } from '$lib/api/types';
	import { formatActressName } from '$lib/utils/actress';
	import { createConfigQuery } from '$lib/query/queries';
	import Button from './ui/Button.svelte';
	import Card from './ui/Card.svelte';
	import Modal from './ui/Modal.svelte';
	import { Plus, SquarePen, Trash2, X, Save, Search, GripVertical, ArrowUp, ArrowDown } from 'lucide-svelte';

	interface Props {
		movie: Movie;
		actressSortOrder?: string;
		onUpdate: (movie: Movie) => void;
		onPersistEdits?: () => void | Promise<void>;
		onCreditMutationStart?: BeginCreditMutation;
		onCreditOverridePersisted?: (movieContentId: string) => void | Promise<void>;
		actressSources?: Record<string, string>;
		showFieldSources?: boolean;
		savingEdits?: boolean;
		organizing?: boolean;
	}

	let { movie, actressSortOrder, onUpdate, onPersistEdits, onCreditMutationStart, onCreditOverridePersisted, actressSources, showFieldSources = false, savingEdits = false, organizing = false }: Props = $props();
	let disposed = false;
	onDestroy(() => { disposed = true; });
	const configQuery = createConfigQuery();
	let firstNameOrder = $derived(configQuery.data?.output?.first_name_order ?? false);
	let japaneseNames = $derived(
		(configQuery.data?.output?.actress_language_ja ?? false) ||
		(configQuery.data?.metadata?.nfo?.actress_language_ja ?? false)
	);

	let sortOrder = $derived(actressSortOrder ?? configQuery.data?.output?.actress_sort_order);
	const reducedMotion = typeof window !== 'undefined' && window.matchMedia?.('(prefers-reduced-motion: reduce)').matches;
	let dragging = $state.raw<Actress | null>(null);
	let dropTarget = $state.raw<Actress | null>(null);
	let creditsByActress = $derived(new Map((movie.credits ?? [])
		.filter(credit => credit.actress_id)
		.map(credit => [credit.actress_id, credit])));
	let cast = $derived(movie.actresses ?? []);
	let orderIntent = $derived(movie.actress_order);
	let actresses = $derived.by(() => {
		if (orderIntent === 'manual') return cast;
		const source = sourceOrder(cast);
		const rank = (a: Actress) => creditsByActress.get(a.id)?.manual_order ?? Infinity;
		if (orderIntent !== 'reset' && source.some(a => rank(a) !== Infinity)) {
			return source.sort((a, b) => rank(a) - rank(b));
		}
		if (sortOrder === 'alphabetical_asc' || sortOrder === 'alphabetical_desc') {
			return alphabetical(source, sortOrder === 'alphabetical_desc');
		}
		return source;
	});
	let creditStates = $state<MovieCredit[]>([]);
	let expandedCreditID = $state<number | null>(null);
	let overrideDrafts = $state<Record<number, string>>({});
	const overrideDraftVersions: Record<number, number> = {};
	let cleanDraftVersions: Record<number, number> = {};
	let creditMovieKey: string | undefined;
	let previousCredits: MovieCredit[] = [];
	let updatingCreditIDs = $state<Record<number, boolean>>({});
	type CreditOverrideAttempt = { name: string; userOverride: boolean; draftVersion: number };
	let creditUpdateErrors = $state<Record<number, CreditOverrideAttempt | undefined>>({});
	const pendingCreditOverrides: Record<number, CreditOverrideAttempt | undefined> = {};
	let showEditModal = $state(false);
	let orderLocked = $derived(savingEdits || organizing || showEditModal);
	let editingTarget = $state.raw<Actress | null>(null);
	let editingIndex = $derived(editingTarget ? indexOfActress(editingTarget) : null);
	let editingActress = $state<Actress>({
		first_name: '',
		last_name: '',
		japanese_name: '',
		thumb_url: ''
	});
	let originalThumbURL = $state('');
	let originalActress: Actress | null = null;

	let thumbPreviewError = $state(false);

	let searchQuery = $state('');
	let searchResults = $state<Actress[]>([]);
	let showSearchResults = $state(false);
	let isSearchFocused = $state(false);
	let searchDebounceTimer: ReturnType<typeof setTimeout> | null = null;
	let searchRequestId = 0;

	let aliasGroup = $state<ActressAliasGroup | null>(null);
	let aliasGroupFetching = $state(false);
	let aliasRequestId = 0;

	async function searchActresses(query: string) {
		const requestId = ++searchRequestId;
		try {
			const results = await apiClient.searchActresses(query.trim());
			if (requestId === searchRequestId) {
				searchResults = results;
			}
		} catch (error) {
			if (requestId === searchRequestId) {
				console.error('Failed to search actresses:', error);
				searchResults = [];
			}
		}
	}

	function handleSearchInput() {
		if (searchDebounceTimer) { clearTimeout(searchDebounceTimer); searchDebounceTimer = null; }
		searchDebounceTimer = setTimeout(() => {
			searchActresses(searchQuery);
		}, 200);
	}

	$effect(() => {
		return () => {
			if (searchDebounceTimer) { clearTimeout(searchDebounceTimer); searchDebounceTimer = null; }
		};
	});

	function sourceOrder(cast: Actress[]) {
		const position = (a: Actress) => creditsByActress.get(a.id)?.order_index ?? Infinity;
		return [...cast].sort((a, b) => position(a) - position(b));
	}

	function alphabetical(cast: Actress[], descending: boolean) {
		const english = (a: Actress) => {
			const family = a.last_name?.trim().toLowerCase() ?? '';
			const given = a.first_name?.trim().toLowerCase() ?? '';
			return family ? [family, given] : [given, ''];
		};
		const compare = (a: string, b: string) => a < b ? -1 : a > b ? 1 : 0;
		return [...cast].sort((a, b) => {
			const [familyA, givenA] = english(a);
			const [familyB, givenB] = english(b);
			if (!familyA || !familyB) return Number(!familyA) - Number(!familyB);
			const result = compare(familyA, familyB) || compare(givenA, givenB);
			return descending ? -result : result;
		});
	}

	function indexOfActress(target: Actress) {
		return cast.findIndex(a => target.id ? a.id === target.id : a === target);
	}

	function reorder(next: Actress[], intent: 'manual' | 'reset' = 'manual') {
		if (orderLocked) return;
		cast = next;
		orderIntent = intent;
		notifyParent();
	}

	function move(from: number, to: number) {
		if (from < 0 || from === to || to < 0 || to >= actresses.length) return;
		const next = [...actresses];
		next.splice(to, 0, ...next.splice(from, 1));
		reorder(next);
	}

	function endDrag() {
		dragging = null;
		dropTarget = null;
	}

	function drop(event: DragEvent, index: number) {
		if (!dragging) return;
		event.preventDefault();
		move(actresses.indexOf(dragging), index);
		endDrag();
	}

	$effect(() => {
		const movieKey = movie.code ?? movie.content_id ?? movie.id;
		const data = movie.credits ?? [];
		untrack(() => {
			const sameMovie = creditMovieKey === movieKey;
			if (sameMovie && data === previousCredits) return;
			const local = new Map(creditStates.map((credit) => [credit.id, credit]));
			const drafts: Record<number, string> = {};
			const cleanVersions: Record<number, number> = {};
			const errors: Record<number, CreditOverrideAttempt | undefined> = {};
			let keepExpanded = false;
			creditStates = data.map((credit) => {
				const next = { ...credit };
				if (typeof credit.id !== 'number') return next;
				const old = sameMovie ? local.get(credit.id) : undefined;
				const sameCredit = old && old.actress_id === credit.actress_id;
				const version = overrideDraftVersions[credit.id] ?? 0;
				if (sameCredit) {
					const cleanVersion = cleanDraftVersions[credit.id] ?? 0;
					drafts[credit.id] = version !== cleanVersion
						? (overrideDrafts[credit.id] ?? '')
						: (next.override_name ?? '');
					cleanVersions[credit.id] = cleanVersion;
					const failed = creditUpdateErrors[credit.id];
					errors[credit.id] = failed && !matchesCreditOverride(next, failed)
						? failed
						: undefined;
					if (failed && !errors[credit.id] && version === failed.draftVersion) {
						drafts[credit.id] = next.override_name ?? '';
					}
					const unconfirmed = pendingCreditOverrides[credit.id] ?? failed;
					if (drafts[credit.id] === (next.override_name ?? '') &&
						(!unconfirmed || matchesCreditOverride(next, unconfirmed))) {
						cleanVersions[credit.id] = version;
					}
					if (expandedCreditID === credit.id) keepExpanded = true;
				} else {
					drafts[credit.id] = next.override_name ?? '';
					cleanVersions[credit.id] = version;
				}
				return next;
			});
			if (!keepExpanded) expandedCreditID = null;
			overrideDrafts = drafts;
			cleanDraftVersions = cleanVersions;
			creditUpdateErrors = errors;
			creditMovieKey = movieKey;
			previousCredits = data;
		});
	});

	$effect(() => {
		editingActress.thumb_url;
		thumbPreviewError = false;
	});

	async function fetchAliasGroup(name: string) {
		const requestId = ++aliasRequestId;
		const trimmed = name.trim();
		if (!trimmed) {
			if (requestId === aliasRequestId) {
				aliasGroup = null;
				aliasGroupFetching = false;
			}
			return;
		}
		if (requestId === aliasRequestId) aliasGroupFetching = true;
		try {
			const group = await apiClient.actresses.getAliasGroup(trimmed);
			if (requestId === aliasRequestId) {
				aliasGroup = group.names.length > 1 ? group : null;
			}
		} catch (error) {
			if (requestId === aliasRequestId) {
				console.error('Failed to fetch actress alias group:', error);
				aliasGroup = null;
			}
		} finally {
			if (requestId === aliasRequestId) aliasGroupFetching = false;
		}
	}

	let aliasDebounceTimer: ReturnType<typeof setTimeout> | null = null;
	$effect(() => {
		const jp = (editingActress.japanese_name ?? '').trim();
		const first = (editingActress.first_name ?? '').trim();
		const last = (editingActress.last_name ?? '').trim();
		const name = jp || `${first} ${last}`.trim();
		if (!name) {
			aliasGroup = null;
			return;
		}
		if (aliasGroup && aliasGroup.names.includes(name)) return;
		if (aliasDebounceTimer) { clearTimeout(aliasDebounceTimer); aliasDebounceTimer = null; }
		aliasDebounceTimer = setTimeout(() => fetchAliasGroup(name), 300);
		return () => {
			if (aliasDebounceTimer) { clearTimeout(aliasDebounceTimer); aliasDebounceTimer = null; }
		};
	});

	let thumbPreviewSrc = $state('');
	let thumbDebounceTimer: ReturnType<typeof setTimeout> | null = null;
	$effect(() => {
		const url = editingActress.thumb_url ?? '';
		if (thumbDebounceTimer) { clearTimeout(thumbDebounceTimer); thumbDebounceTimer = null; }
		thumbPreviewSrc = '';
		thumbDebounceTimer = setTimeout(() => {
			thumbPreviewSrc = url;
		}, 250);
		return () => {
			if (thumbDebounceTimer) { clearTimeout(thumbDebounceTimer); thumbDebounceTimer = null; }
		};
	});

	function getFullName(actress: Actress): string {
		return formatActressName(actress, { firstNameOrder, japaneseNames });
	}

	function notifyParent() {
		onUpdate({ ...movie, actresses: cast, ...(orderIntent && { actress_order: orderIntent }) });
		void Promise.resolve(onPersistEdits?.()).catch(() => {});
	}

	function openAddActress() {
		originalActress = null;
		editingTarget = null;
		editingActress = {
			first_name: '',
			last_name: '',
			japanese_name: '',
			thumb_url: ''
		};
		originalThumbURL = '';
		aliasGroup = null;
		showEditModal = true;
		loadAllActresses(); // Load actresses when opening modal
	}

	function openEditActress(index: number) {
		editingTarget = actresses[index];
		originalActress = { ...actresses[index] };
		editingActress = { ...actresses[index] };
		originalThumbURL = actresses[index].thumb_url ?? '';
		aliasGroup = null;
		showEditModal = true;
		loadAllActresses(); // Load actresses when opening modal
	}

	function saveActress() {
		if (editingIndex === -1) return;
		const unchangedExistingName = originalActress !== null &&
			typeof editingActress.id === 'number' && editingActress.id > 0 &&
			editingActress.id === originalActress.id &&
			editingActress.first_name === originalActress.first_name &&
			editingActress.last_name === originalActress.last_name &&
			editingActress.japanese_name === originalActress.japanese_name;
		if (!editingActress.first_name?.trim() && !editingActress.japanese_name?.trim() && !unchangedExistingName) {
			void alertDialog(m.editor_validation_title(), m.editor_validation_body());
			return;
		}

		if (editingActress.id && editingActress.id > 0 && cast.some(
			(actress, index) => index !== editingIndex && actress.id === editingActress.id
		)) {
			void alertDialog(m.editor_validation_title(), m.editor_duplicate_actress_body());
			return;
		}

		if (editingIndex !== null) {
			cast = cast.map((a, i) => i === editingIndex ? editingActress : a);
		} else {
			cast = [...cast, editingActress];
		}

		showEditModal = false;
		aliasGroup = null;
		notifyParent();
	}

	async function removeActress(target: Actress) {
		if (await confirmDialog(m.editor_remove_actress_title(), m.editor_remove_actress_body(), { variant: 'danger', confirmLabel: m.editor_remove_actress_action() })) {
			const index = indexOfActress(target);
			if (index < 0 || savingEdits || organizing) return;
			cast = cast.filter((_, i) => i !== index);
			notifyParent();
		}
	}

	function cancelEdit() {
		showEditModal = false;
		aliasGroup = null;
		if (searchDebounceTimer) { clearTimeout(searchDebounceTimer); searchDebounceTimer = null; }
		searchQuery = '';
		showSearchResults = false;
		searchResults = [];
	}

	async function loadAllActresses() {
		await searchActresses('');
	}

	function selectActressFromSearch(actress: Actress) {
		editingActress = { ...actress };
		originalThumbURL = actress.thumb_url ?? '';
		searchQuery = getFullName(actress); // Show selected name in input
		showSearchResults = false;
	}

	function handleSearchFocus() {
		showSearchResults = true;
		if (searchDebounceTimer) { clearTimeout(searchDebounceTimer); searchDebounceTimer = null; }
		searchActresses(searchQuery);
	}

	function handleSearchBlur() {
		setTimeout(() => {
			showSearchResults = false;
		}, 200);
	}

	function creditForActress(actress: Actress): MovieCredit | undefined {
		if (typeof actress.id !== 'number') return undefined;
		return creditStates.find(
			(credit) => credit.actress_id === actress.id && typeof credit.id === 'number' && credit.id > 0
		);
	}

	function matchesCreditOverride(credit: MovieCredit | undefined, attempt: CreditOverrideAttempt): boolean {
		return !!credit &&
			(credit.override_name ?? '') === attempt.name &&
			(credit.user_override ?? false) === attempt.userOverride;
	}

	function acceptPersistedDraft(creditID: number, attempt: CreditOverrideAttempt) {
		const version = overrideDraftVersions[creditID] ?? 0;
		if (version === attempt.draftVersion) {
			overrideDrafts = { ...overrideDrafts, [creditID]: attempt.name };
		}
		if ((overrideDrafts[creditID] ?? '') === attempt.name) {
			cleanDraftVersions[creditID] = version;
		}
	}

	function editMovieNameDraft(credit: MovieCredit, value: string) {
		if (typeof credit.id !== 'number') return;
		const version = (overrideDraftVersions[credit.id] ?? 0) + 1;
		overrideDraftVersions[credit.id] = version;
		if (!pendingCreditOverrides[credit.id] && !creditUpdateErrors[credit.id] &&
			value === (credit.override_name ?? '')) {
			cleanDraftVersions[credit.id] = version;
		}
		overrideDrafts = { ...overrideDrafts, [credit.id]: value };
	}

	function toggleMovieNameEditor(credit: MovieCredit) {
		if (savingEdits || organizing || typeof credit.id !== 'number' || updatingCreditIDs[credit.id]) return;
		expandedCreditID = expandedCreditID === credit.id ? null : credit.id;
		overrideDrafts = { ...overrideDrafts, [credit.id]: credit.override_name ?? '' };
		cleanDraftVersions[credit.id] = overrideDraftVersions[credit.id] ?? 0;
		creditUpdateErrors = { ...creditUpdateErrors, [credit.id]: undefined };
	}

	async function updateMovieSpecificName(credit: MovieCredit, clear: boolean) {
		if (savingEdits || organizing || typeof credit.id !== 'number' || updatingCreditIDs[credit.id]) return;
		const name = clear ? '' : (overrideDrafts[credit.id] ?? '').trim();
		const draftVersion = overrideDraftVersions[credit.id] ?? 0;
		if (!clear && !name) return;
		const movieContentId = movie.code ?? movie.content_id ?? movie.id;
		const operation = onCreditMutationStart?.(`credit:${credit.id}`, movieContentId);
		if (onCreditMutationStart && !operation) return;
		const onPersisted = onCreditOverridePersisted;
		const isCurrent = () => !disposed && movieContentId === (movie.code ?? movie.content_id ?? movie.id);
		let failure: unknown;
		const attempt = { name, userOverride: !clear, draftVersion };
		pendingCreditOverrides[credit.id] = attempt;

		updatingCreditIDs = { ...updatingCreditIDs, [credit.id]: true };
		creditUpdateErrors = { ...creditUpdateErrors, [credit.id]: undefined };
		try {
			await apiClient.updateCreditOverride(credit.id, name, !clear);
			if (!isCurrent()) return;
			delete pendingCreditOverrides[credit.id];
			creditStates = creditStates.map((item) =>
				item.id === credit.id ? { ...item, override_name: name, user_override: !clear } : item
			);
			acceptPersistedDraft(credit.id, attempt);
			if (!operation) await onPersisted?.(movieContentId);
		} catch (error) {
			failure = error ?? new Error(m.editor_movie_name_update_failed());
			if (!isCurrent()) return;
			console.error('Failed to update movie-specific actress name:', error);
			delete pendingCreditOverrides[credit.id];
			const current = creditStates.find((item) => item.id === credit.id);
			if (matchesCreditOverride(current, attempt)) {
				failure = undefined;
				acceptPersistedDraft(credit.id, attempt);
			}
			creditUpdateErrors = {
				...creditUpdateErrors,
				[credit.id]: matchesCreditOverride(current, attempt) ? undefined : attempt
			};
		} finally {
			await operation?.finish(failure);
			if (isCurrent()) updatingCreditIDs = { ...updatingCreditIDs, [credit.id]: false };
		}
	}

	function normalizeName(value: string | undefined): string {
		if (!value) return '';
		return value.trim().toLowerCase().split(/\s+/).filter(Boolean).join(' ');
	}

	function actressKey(actress: Actress): string {
		if (actress.dmm_id && actress.dmm_id > 0) return `dmmid:${actress.dmm_id}`;
		const japanese = normalizeName(actress.japanese_name);
		if (japanese) return `name:${japanese}`;
		const firstLast = normalizeName(`${actress.first_name || ''} ${actress.last_name || ''}`);
		if (firstLast) return `name:${firstLast}`;
		const lastFirst = normalizeName(`${actress.last_name || ''} ${actress.first_name || ''}`);
		if (lastFirst) return `name:${lastFirst}`;
		return '';
	}

	function sourceText(rawSource: string | undefined): string | null {
		if (!rawSource) return null;
		const source = rawSource.trim();
		if (!source) return null;

		const normalized = source.toLowerCase();
		if (normalized === 'nfo') return m.editor_via_nfo();
		if (normalized === 'merged') return m.editor_via_merged();
		if (normalized === 'empty') return m.editor_empty_source();
		return m.editor_via_source({ source });
	}

	function sourceForActress(actress: Actress): string | null {
		if (!showFieldSources || !actressSources) return null;

		const primaryKey = actressKey(actress);
		const rawSource = primaryKey ? actressSources[primaryKey] : undefined;
		if (rawSource) return sourceText(rawSource);

		const altKeys = [
			`name:${normalizeName(actress.japanese_name)}`,
			`name:${normalizeName(`${actress.first_name || ''} ${actress.last_name || ''}`)}`,
			`name:${normalizeName(`${actress.last_name || ''} ${actress.first_name || ''}`)}`
		].filter((key) => key !== 'name:');

		for (const key of altKeys) {
			const altSource = actressSources[key];
			if (altSource) return sourceText(altSource);
		}

		return null;
	}
</script>

<div class="space-y-4">
	<div class="flex items-center justify-between">
		<h3 class="text-lg font-semibold">{m.editor_actresses_heading({ count: actresses.length })}</h3>
		<Button onclick={openAddActress} size="sm" disabled={savingEdits || organizing}>
			{#snippet children()}
				<Plus class="h-4 w-4 mr-2" />
				{m.editor_add_actress()}
			{/snippet}
		</Button>
	</div>

	{#if actresses.length === 0}
		<div class="text-center py-8 text-muted-foreground border-2 border-dashed rounded-lg">
			<p>{m.editor_no_actresses()}</p>
			<Button onclick={openAddActress} size="sm" class="mt-2" disabled={savingEdits || organizing}>
				{#snippet children()}
					<Plus class="h-4 w-4 mr-2" />
					{m.editor_add_first_actress()}
				{/snippet}
			</Button>
		</div>
	{:else}
		{#if actresses.length > 1}
			<div class="flex flex-wrap gap-2">
				<Button variant="outline" size="sm" disabled={orderLocked} onclick={() => reorder(alphabetical(actresses, false))}>
					{m.editor_actress_order_asc()}
				</Button>
				<Button variant="outline" size="sm" disabled={orderLocked} onclick={() => reorder(alphabetical(actresses, true))}>
					{m.editor_actress_order_desc()}
				</Button>
				<Button variant="ghost" size="sm" disabled={orderLocked} onclick={() => reorder(sourceOrder(cast), 'reset')}>
					{m.editor_actress_order_reset()}
				</Button>
			</div>
		{/if}
		<ol class="grid grid-cols-[repeat(auto-fill,minmax(10rem,1fr))] gap-4">
			{#each actresses as actress, index (actress.id || `${actress.first_name}-${actress.last_name}-${actress.japanese_name}-${index}`)}
				{@const credit = creditForActress(actress)}
				{@const name = getFullName(actress)}
				<li
					animate:flip={{ duration: reducedMotion ? 0 : 220, easing: quintOut }}
					class={dropTarget === actress && dragging !== actress ? 'rounded-lg outline-2 outline-dashed outline-foreground' : ''}
					ondragover={(event) => {
						if (!dragging || orderLocked) return;
						event.preventDefault();
						dropTarget = actress;
					}}
					ondrop={(event) => drop(event, index)}
				>
					<Card class="p-3 w-full max-w-[10rem] hover:shadow-md transition-shadow">
					<div class="space-y-2">
						{#if actresses.length > 1}
							<div class="flex items-center gap-1">
								<span
									role="img"
									aria-label={`${m.editor_actress_order_drag()} ${name}`}
									title={m.editor_actress_order_drag()}
									class="flex h-8 flex-1 items-center text-sm tabular-nums select-none"
									class:cursor-grab={!orderLocked}
									draggable={!orderLocked}
									ondragstart={(event) => {
										if (orderLocked) return event.preventDefault();
										dragging = actress;
										event.dataTransfer?.setData('application/x-actress-index', String(index));
									}}
									ondragend={endDrag}
								>
									<GripVertical class="size-4" />{index + 1}
								</span>
								{#each [-1, 1] as step}
									{@const label = step < 0 ? m.editor_actress_order_up() : m.editor_actress_order_down()}
									<button
										type="button"
										class="grid size-8 cursor-pointer place-items-center rounded-md hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring disabled:pointer-events-none disabled:opacity-50"
										aria-label={`${label} ${name}`}
										aria-keyshortcuts="ArrowUp ArrowDown"
										title={label}
										disabled={orderLocked || index + step < 0 || index + step >= actresses.length}
										onclick={() => move(index, index + step)}
										onkeydown={(event) => {
											if (event.key !== 'ArrowUp' && event.key !== 'ArrowDown') return;
											event.preventDefault();
											move(index, index + (event.key === 'ArrowUp' ? -1 : 1));
										}}
									>
										{#if step < 0}<ArrowUp class="size-4" />{:else}<ArrowDown class="size-4" />{/if}
									</button>
								{/each}
							</div>
						{/if}
						{#if actress.thumb_url}
							<img
								src={actress.thumb_url}
								alt={getFullName(actress)}
								class="w-28 aspect-2/3 object-cover rounded mx-auto"
								onerror={(e) => {
									(e.currentTarget as HTMLImageElement).src =
										"data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' width='200' height='300' fill='%23374151'%3E%3Crect width='200' height='300'/%3E%3Ctext x='50%25' y='50%25' dominant-baseline='middle' text-anchor='middle' fill='%239CA3AF' font-family='system-ui' font-size='14'%3ENo Image%3C/text%3E%3C/svg%3E";
								}}
							/>
						{:else}
							<div
								class="w-28 aspect-2/3 bg-accent rounded flex items-center justify-center text-xs text-muted-foreground mx-auto"
							>
								{m.editor_no_image()}
							</div>
						{/if}

						<div class="space-y-1">
							<p class="font-medium text-sm truncate" title={getFullName(actress)}>
								{getFullName(actress)}
							</p>
							{#if actress.japanese_name}
								<p class="text-xs text-muted-foreground truncate" title={actress.japanese_name}>
									{actress.japanese_name}
								</p>
							{/if}
							{#if sourceForActress(actress)}
								<p class="text-xs text-muted-foreground">{sourceForActress(actress)}</p>
							{/if}
						</div>

						{#if credit?.id}
							<div class="space-y-2 border-t pt-2">
								{#if credit.user_override}
									<span class="inline-flex rounded-full bg-primary/10 px-2 py-0.5 text-[0.7rem] font-medium text-primary">
										{m.editor_movie_name_badge()}
									</span>
								{/if}
								<Button
									variant="ghost"
									size="sm"
									class="h-7 w-full text-xs"
									onclick={() => toggleMovieNameEditor(credit)}
									disabled={savingEdits || organizing || updatingCreditIDs[credit.id]}
								>
									{#snippet children()}{m.editor_movie_name_button()}{/snippet}
								</Button>
								{#if expandedCreditID === credit.id}
									<div class="space-y-2 rounded-md bg-muted/50 p-2">
										<label class="block text-xs font-medium" for={`movie-credit-name-${credit.id}`}>
											{m.editor_movie_name_label()}
										</label>
										<input
											id={`movie-credit-name-${credit.id}`}
											type="text"
											value={overrideDrafts[credit.id] ?? ''}
											oninput={(event) => editMovieNameDraft(credit, event.currentTarget.value)}
											placeholder={m.editor_movie_name_placeholder()}
											class="w-full rounded-md border bg-background px-2 py-1.5 text-xs focus:border-primary focus:ring-2 focus:ring-primary"
										/>
										<p class="text-[0.7rem] leading-snug text-muted-foreground">
											{m.editor_movie_name_hint()}
										</p>
										<div class="flex flex-wrap gap-1">
											<Button
												size="sm"
												class="h-7 text-xs"
												onclick={() => updateMovieSpecificName(credit, false)}
												disabled={savingEdits || organizing || updatingCreditIDs[credit.id] || !(overrideDrafts[credit.id] ?? '').trim()}
											>
												{#snippet children()}{m.editor_movie_name_save()}{/snippet}
											</Button>
											{#if credit.user_override}
												<Button
													variant="outline"
													size="sm"
													class="h-7 text-xs"
													onclick={() => updateMovieSpecificName(credit, true)}
													disabled={savingEdits || organizing || updatingCreditIDs[credit.id]}
												>
													{#snippet children()}{m.editor_movie_name_clear()}{/snippet}
												</Button>
											{/if}
										</div>
										{#if creditUpdateErrors[credit.id]}
											<p role="alert" class="text-xs text-destructive">{m.editor_movie_name_update_failed()}</p>
										{/if}
									</div>
								{/if}
							</div>
						{/if}

						<div class="flex gap-1">
							<Button
								variant="outline"
								size="sm"
								onclick={() => openEditActress(index)}
								class="flex-1"
								aria-label={m.editor_edit_actress()}
								disabled={savingEdits || organizing}
							>
								{#snippet children()}
									<SquarePen class="h-3 w-3" />
								{/snippet}
							</Button>
							<Button
								variant="outline"
								size="sm"
								onclick={() => removeActress(actress)}
								class="flex-1 text-destructive hover:bg-destructive/10"
								aria-label={m.editor_remove_actress_action()}
								disabled={savingEdits || organizing}
							>
								{#snippet children()}
									<Trash2 class="h-3 w-3" />
								{/snippet}
							</Button>
						</div>
					</div>
					</Card>
				</li>
			{/each}
		</ol>
	{/if}
</div>

<Modal
	show={showEditModal}
	maxWidthClass="max-w-2xl"
	ariaLabelledBy="actress-editor-modal-title"
>
	<Card class="w-full flex flex-col max-h-[90vh]">
			<div class="p-6 border-b flex items-center justify-between">
				<h2 id="actress-editor-modal-title" class="text-xl font-bold">
					{editingIndex !== null ? m.editor_edit_actress() : m.editor_add_actress()}
				</h2>
				<Button variant="ghost" size="icon" onclick={cancelEdit}>
					{#snippet children()}
						<X class="h-4 w-4" />
					{/snippet}
				</Button>
			</div>

			<div class="flex-1 overflow-auto p-6 space-y-4">
				<div class="space-y-2">
					<label class="text-sm font-medium flex items-center gap-2">
						<Search class="h-4 w-4" />
						{m.editor_select_search_actress()}
					</label>
					<div class="relative">
						<input
							type="text"
							bind:value={searchQuery}
							onfocus={handleSearchFocus}
							onblur={handleSearchBlur}
							oninput={handleSearchInput}
							placeholder={m.editor_search_placeholder()}
							class="w-full px-3 py-2 border rounded-md bg-background focus:ring-2 focus:ring-primary focus:border-primary transition-all"
						/>

						{#if showSearchResults}
							{#if searchResults.length > 0}
								<div class="absolute z-10 w-full mt-1 bg-background border rounded-md shadow-lg max-h-64 overflow-y-auto">
									{#each searchResults as actress}
										<button
											type="button"
											onclick={() => selectActressFromSearch(actress)}
											class="w-full px-3 py-2 hover:bg-muted text-left flex items-center gap-3 border-b last:border-b-0 transition-colors cursor-pointer"
										>
											{#if actress.thumb_url}
												<img
													src={actress.thumb_url}
													alt={getFullName(actress)}
													class="w-12 h-16 object-cover rounded"
												/>
											{:else}
												<div class="w-12 h-16 bg-accent rounded flex items-center justify-center text-xs">
													{m.editor_no_img()}
												</div>
											{/if}
											<div class="flex-1">
												<p class="font-medium text-sm">{getFullName(actress)}</p>
												{#if actress.japanese_name}
													<p class="text-xs text-muted-foreground">{actress.japanese_name}</p>
												{/if}
											</div>
										</button>
									{/each}
								</div>
							{:else if searchQuery.trim().length === 0}
								<div class="absolute z-10 w-full mt-1 bg-background border rounded-md shadow-lg p-3 text-sm text-muted-foreground text-center">
									{m.editor_no_actresses_db()}
								</div>
							{:else}
								<div class="absolute z-10 w-full mt-1 bg-background border rounded-md shadow-lg p-3 text-sm text-muted-foreground text-center">
									{m.editor_no_matches()}
								</div>
							{/if}
						{/if}
					</div>
					<p class="text-xs text-muted-foreground">
						{m.editor_search_hint()}
					</p>
				</div>

				<div class="relative">
					<div class="absolute inset-0 flex items-center">
						<div class="w-full border-t"></div>
					</div>
					<div class="relative flex justify-center text-xs uppercase">
						<span class="bg-background px-2 text-muted-foreground">{m.editor_or_enter_manually()}</span>
					</div>
				</div>

				<div class="grid md:grid-cols-2 gap-6">
					<div class="space-y-4">
						<div>
							<label class="text-sm font-medium mb-1 block" for="actress-first-name">{m.editor_first_name()}</label>
							<input
								id="actress-first-name"
								type="text"
								bind:value={editingActress.first_name}
								placeholder={m.editor_first_name_ph()}
								class="w-full px-3 py-2 border rounded-md bg-background focus:ring-2 focus:ring-primary focus:border-primary transition-all"
							/>
						</div>

						<div>
							<label class="text-sm font-medium mb-1 block" for="actress-last-name">{m.editor_last_name()}</label>
							<input
								id="actress-last-name"
								type="text"
								bind:value={editingActress.last_name}
								placeholder={m.editor_last_name_ph()}
								class="w-full px-3 py-2 border rounded-md bg-background focus:ring-2 focus:ring-primary focus:border-primary transition-all"
							/>
						</div>

						<div>
							<label class="text-sm font-medium mb-1 block" for="actress-japanese-name">{m.editor_japanese_name()}</label>
							<input
								id="actress-japanese-name"
								type="text"
								bind:value={editingActress.japanese_name}
								placeholder={m.editor_japanese_name_ph()}
								class="w-full px-3 py-2 border rounded-md bg-background focus:ring-2 focus:ring-primary focus:border-primary transition-all"
							/>
							{#if aliasGroupFetching}
								<p class="mt-1 text-xs text-muted-foreground">{m.editor_checking_aliases()}</p>
							{:else if aliasGroup}
								<label class="mt-2 text-xs font-medium block" for="actress-nfo-name">{m.editor_write_nfo_as()}</label>
								<select
									id="actress-nfo-name"
									value={editingActress.japanese_name}
									onchange={(event) => {
										editingActress.japanese_name = (event.currentTarget as HTMLSelectElement).value;
									}}
									class="mt-1 w-full px-3 py-2 border rounded-md bg-background text-sm focus:ring-2 focus:ring-primary focus:border-primary transition-all"
									title={m.editor_alias_title()}
								>
								{#each aliasGroup.names as name}
										<option value={name}>{name}{name === aliasGroup.canonical ? m.editor_canonical_suffix() : ''}</option>
									{/each}
								</select>
								<p class="mt-1 text-xs text-muted-foreground">
									{m.editor_alias_hint({ count: aliasGroup.names.length })}
								</p>
							{/if}
						</div>

						<div>
							<label class="text-sm font-medium mb-1 block" for="actress-thumb-url">{m.editor_thumbnail_url()}</label>
							<input
								id="actress-thumb-url"
								type="url"
								value={editingActress.thumb_url ?? ''}
								oninput={(event) => {
									const value = event.currentTarget.value;
									editingActress = {
										...editingActress,
										thumb_url: value,
										thumb_edited: value.trim() !== originalThumbURL.trim()
									};
								}}
								placeholder="https://..."
								class="w-full px-3 py-2 border rounded-md bg-background focus:ring-2 focus:ring-primary focus:border-primary transition-all font-mono text-sm"
							/>
						</div>
					</div>

					<div>
						<span class="text-sm font-medium mb-1 block">{m.editor_preview()}</span>
						<Card class="p-3">
							{#if thumbPreviewSrc && !thumbPreviewError}
								<img
									src={thumbPreviewSrc}
									alt={getFullName(editingActress) || m.editor_preview_alt_fallback()}
									class="w-full aspect-2/3 object-cover rounded mb-2"
									onerror={() => { thumbPreviewError = true; }}
								/>
							{:else}
								<div
									class="w-full aspect-2/3 bg-accent rounded flex items-center justify-center text-sm text-muted-foreground mb-2"
								>
									{thumbPreviewSrc ? m.editor_unable_load_image() : m.editor_no_thumbnail()}
								</div>
							{/if}
							<p class="font-medium text-sm truncate">
								{getFullName(editingActress) || m.editor_preview_name_fallback()}
							</p>
							{#if editingActress.japanese_name}
								<p class="text-xs text-muted-foreground truncate">
									{editingActress.japanese_name}
								</p>
							{/if}
						</Card>
					</div>
				</div>
			</div>

			<div class="p-6 border-t flex items-center justify-end gap-3">
				<Button variant="outline" onclick={cancelEdit}>
					{#snippet children()}Cancel{/snippet}
				</Button>
				<Button onclick={saveActress} disabled={savingEdits || organizing}>
					{#snippet children()}
						<Save class="h-4 w-4 mr-2" />
						{editingIndex !== null ? m.editor_save_changes() : m.editor_add_actress()}
					{/snippet}
				</Button>
			</div>
			</Card>
</Modal>
