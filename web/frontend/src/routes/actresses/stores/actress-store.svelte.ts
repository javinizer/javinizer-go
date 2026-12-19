import { untrack } from 'svelte';
import { confirmDialog } from '$lib/stores/dialog.svelte';
import { createQuery, createMutation, useQueryClient } from '@tanstack/svelte-query';
import { apiClient } from '$lib/api/client';
import { toastStore } from '$lib/stores/toast';
import type {
	Actress,
	ActressUpsertRequest,
	ActressMergeResolution,
	ActressMergePolicy,
	ActressMergeRequest,
	ActressFilter,
} from '$lib/api/types';
import { formatActressName } from '$lib/utils/actress';
import { getErrorMessage } from '$lib/utils';
import { loadActressSortPreferences, saveActressSortPreferences } from '../sort-preferences';
import * as m from '$lib/paraglide/messages';

export type ActressForm = {
	dmm_id: string;
	first_name: string;
	last_name: string;
	japanese_name: string;
	thumb_url: string;
	aliases: string;
};

const DEFAULT_LIMIT = 20;

class MergePreviewError extends Error {
	readonly previewKey: string;

	constructor(error: unknown, previewKey: string) {
		super(getErrorMessage(error, m.actresses_merge_preview_failed()));
		this.previewKey = previewKey;
	}
}

export function createActressStore() {
	const queryClient = useQueryClient();

	let queryInput = $state('');
	let activeQuery = $state('');
	let limit = $state(DEFAULT_LIMIT);
	let offset = $state(0);
	let viewMode = $state<'cards' | 'compact' | 'table'>('cards');
	let sortBy = $state<'name' | 'japanese_name' | 'id' | 'dmm_id' | 'updated_at' | 'created_at'>(
		'name',
	);
	let sortOrder = $state<'asc' | 'desc'>('asc');
	let filter = $state<ActressFilter | ''>('');

	function hydrateSortPreferences() {
		const preferences = loadActressSortPreferences();
		sortBy = preferences.sortBy;
		sortOrder = preferences.sortOrder;
		offset = 0;
	}

	let editingId = $state<number | null>(null);
	let form = $state<ActressForm>(emptyForm());
	let formError = $state<string | null>(null);
	let selectedIds = $state<number[]>([]);

	const actressesQuery = createQuery(() => ({
		queryKey: [
			'actresses',
			{ limit, offset, q: activeQuery, sort_by: sortBy, sort_order: sortOrder, filter },
		],
		queryFn: () =>
			apiClient.listActresses({
				limit,
				offset,
				q: activeQuery || undefined,
				sort_by: sortBy,
				sort_order: sortOrder,
				filter: filter || undefined,
			}),
		placeholderData: (prev) => prev,
	}));

	let actresses = $derived(actressesQuery.data?.actresses ?? []);
	let total = $derived(actressesQuery.data?.total ?? 0);
	let loading = $derived(actressesQuery.isPending && !actressesQuery.data);
	let error = $derived(actressesQuery.error?.message ?? null);
	let isRefreshing = $derived(actressesQuery.isFetching && !!actressesQuery.data);

	const saveActressMutation = createMutation(() => ({
		mutationFn: async (payload: ActressUpsertRequest) => {
			if (editingId !== null) {
				return apiClient.updateActress(editingId, payload);
			}
			return apiClient.createActress(payload);
		},
		onSuccess: () => {
			if (editingId !== null) {
				toastStore.success(m.actresses_actress_updated());
			} else {
				toastStore.success(m.actresses_actress_created());
			}
			queryClient.invalidateQueries({ queryKey: ['actresses'] });
			queryClient.invalidateQueries({ queryKey: ['batch-job'] });
			queryClient.invalidateQueries({ queryKey: ['batch-job-slim'] });
			resetForm();
		},
		onError: (err: Error) => {
			formError = err.message;
		},
	}));

	const deleteActressMutation = createMutation(() => ({
		mutationFn: (id: number) => apiClient.deleteActress(id),
		onSuccess: (_data, id) => {
			toastStore.success(m.actresses_actress_deleted());
			selectedIds = selectedIds.filter((sid) => sid !== id);
			const currentActresses = actressesQuery.data?.actresses ?? [];
			if (currentActresses.length === 1 && offset > 0) {
				offset = Math.max(0, offset - limit);
			}
			if (editingId === id) {
				resetForm();
			}
			queryClient.invalidateQueries({ queryKey: ['actresses'] });
			queryClient.invalidateQueries({ queryKey: ['batch-job'] });
			queryClient.invalidateQueries({ queryKey: ['batch-job-slim'] });
		},
		onError: (err: Error) => {
			toastStore.error(err.message);
		},
	}));

	$effect(() => {
		const data = actressesQuery.data;
		if (!data || showMergeModal) return;
		const pageIDs = new Set(
			data.actresses.map((actress) => actress.id).filter((id): id is number => id !== undefined),
		);
		untrack(() => {
			const pruned = selectedIds.filter((id) => pageIDs.has(id));
			if (pruned.length !== selectedIds.length) {
				selectedIds = pruned;
			}
		});
	});

	let showMergeModal = $state(false);
	let mergePrimaryId = $state<number | null>(null);
	let mergeSourceQueue = $state<number[]>([]);
	let mergeCurrentSourceId = $state<number | null>(null);
	let mergeSession = $state(0);
	let mergeInFlight = $state(false);
	let mergePolicy = $state<ActressMergePolicy>('fill_empty');
	let mergeResolutions = $state<Record<string, ActressMergeResolution>>({});
	let mergeSummary = $state<{ success: number; failed: number; messages: string[] }>({
		success: 0,
		failed: 0,
		messages: [],
	});

	const mergePreviewRequest = $derived({
		target_id: mergePrimaryId!,
		source_id: mergeCurrentSourceId!,
		policy: mergePolicy,
		resolutions: { ...mergeResolutions },
	});
	const mergePreviewKey = $derived(JSON.stringify([mergeSession, mergePreviewRequest]));
	const mergePreviewQuery = createQuery(() => {
		// Snapshot both the request and its identity. A late response must never be
		// shown or applied after changing a pair, policy, override, or modal session.
		const request = mergePreviewRequest;
		const key = mergePreviewKey;
		return {
			queryKey: ['actress-merge-preview', key],
			queryFn: async () => {
				try {
					return { preview: await apiClient.previewActressMerge(request), key };
				} catch (error) {
					throw new MergePreviewError(error, key);
				}
			},
			enabled: showMergeModal && !!mergePrimaryId && !!mergeCurrentSourceId,
		};
	});

	let mergePreview = $derived(
		showMergeModal && mergePreviewQuery.data?.key === mergePreviewKey
			? mergePreviewQuery.data.preview
			: null,
	);

	const mergeActressMutation = createMutation(() => ({
		mutationFn: (params: ActressMergeRequest) => apiClient.mergeActresses(params),
		onSettled: () => {
			mergeInFlight = false;
		},
		onSuccess: (result, variables) => {
			mergeSummary = {
				...mergeSummary,
				success: mergeSummary.success + 1,
				messages: [
					...mergeSummary.messages,
					m.actresses_merged_into({ source: result.merged_from_id, target: variables.target_id }),
				],
			};
			selectedIds = selectedIds.filter((id) => id !== variables.source_id);
			mergeSourceQueue = mergeSourceQueue.slice(1);
			queryClient.invalidateQueries({ queryKey: ['actresses'] });
			queryClient.invalidateQueries({ queryKey: ['batch-job'] });
			queryClient.invalidateQueries({ queryKey: ['batch-job-slim'] });
			queryClient.invalidateQueries({ queryKey: ['actress-merge-preview'] });
			advanceMergeQueue();
		},
		onError: (err: Error, variables) => {
			mergeSummary = {
				...mergeSummary,
				failed: mergeSummary.failed + 1,
				messages: [
					...mergeSummary.messages,
					m.actresses_merge_failed({ source: variables.source_id, error: err.message }),
				],
			};
			mergeSourceQueue = mergeSourceQueue.slice(1);
			queryClient.invalidateQueries({ queryKey: ['actress-merge-preview'] });
			advanceMergeQueue();
		},
	}));

	let lastPreviewErrorSourceId = $state<number | null>(null);

	$effect(() => {
		if (
			showMergeModal &&
			mergePreviewQuery.isError &&
			mergePreviewQuery.error instanceof MergePreviewError &&
			mergePreviewQuery.error.previewKey === mergePreviewKey &&
			mergeCurrentSourceId &&
			mergeCurrentSourceId !== lastPreviewErrorSourceId
		) {
			lastPreviewErrorSourceId = mergeCurrentSourceId;
			const message = mergePreviewQuery.error?.message ?? m.actresses_merge_preview_failed();
			untrack(() => {
				mergeSummary = {
					...mergeSummary,
					failed: mergeSummary.failed + 1,
					messages: [
						...mergeSummary.messages,
						m.actresses_merge_skipped_preview_error({ id: mergeCurrentSourceId!, message }),
					],
				};
				mergeSourceQueue = mergeSourceQueue.slice(1);
			});
			advanceMergeQueue();
		}
	});

	const currentPage = $derived(Math.floor(offset / limit) + 1);
	const totalPages = $derived(Math.max(1, Math.ceil(total / limit)));
	const canGoPrev = $derived(offset > 0);
	const canGoNext = $derived(offset + limit < total);

	function itemDelay(index: number): number {
		return Math.min(index * 35, 280);
	}

	function emptyForm(): ActressForm {
		return {
			dmm_id: '',
			first_name: '',
			last_name: '',
			japanese_name: '',
			thumb_url: '',
			aliases: '',
		};
	}

	function getDisplayName(
		actress: Actress,
		firstNameOrder: boolean,
		japaneseNames: boolean,
	): string {
		return formatActressName(actress, { firstNameOrder, japaneseNames });
	}

	function getActressLabelByID(
		id: number,
		firstNameOrder: boolean,
		japaneseNames: boolean,
	): string {
		const actress = actresses.find((item) => item.id === id);
		if (!actress) return m.actresses_actress_label({ id });
		return m.actresses_actress_label_full({
			id,
			name: getDisplayName(actress, firstNameOrder, japaneseNames),
		});
	}

	function isSelected(actress: Actress): boolean {
		return actress.id !== undefined && selectedIds.includes(actress.id);
	}

	function toggleSelection(actress: Actress) {
		if (!actress.id) return;
		if (selectedIds.includes(actress.id)) {
			selectedIds = selectedIds.filter((id) => id !== actress.id);
			return;
		}
		selectedIds = [...selectedIds, actress.id];
	}

	function selectCurrentPage() {
		const ids = actresses
			.map((actress) => actress.id)
			.filter((id): id is number => id !== undefined);
		selectedIds = [...new Set([...selectedIds, ...ids])];
	}

	function clearSelection() {
		selectedIds = [];
	}

	function toPayload(): ActressUpsertRequest {
		const dmmID = Number.parseInt(form.dmm_id, 10);
		return {
			dmm_id: Number.isNaN(dmmID) ? undefined : dmmID,
			first_name: form.first_name.trim(),
			last_name: form.last_name.trim(),
			japanese_name: form.japanese_name.trim(),
			thumb_url: form.thumb_url.trim(),
			aliases: form.aliases.trim(),
		};
	}

	function validateForm(): string | null {
		const payload = toPayload();
		if (payload.dmm_id !== undefined && payload.dmm_id < 0) {
			return m.actresses_dmm_id_invalid();
		}
		if (!payload.first_name && !payload.japanese_name) {
			return m.actresses_name_required();
		}
		return null;
	}

	function resetForm() {
		editingId = null;
		form = emptyForm();
		formError = null;
	}

	function startEdit(actress: Actress) {
		editingId = actress.id ?? null;
		form = {
			dmm_id: actress.dmm_id && actress.dmm_id > 0 ? actress.dmm_id.toString() : '',
			first_name: actress.first_name ?? '',
			last_name: actress.last_name ?? '',
			japanese_name: actress.japanese_name ?? '',
			thumb_url: actress.thumb_url ?? '',
			aliases: actress.aliases ?? '',
		};
		formError = null;
	}

	function saveActress() {
		formError = validateForm();
		if (formError) return;
		saveActressMutation.mutate(toPayload());
	}

	async function removeActress(actress: Actress, firstNameOrder: boolean, japaneseNames: boolean) {
		if (!actress.id) return;
		const name = getDisplayName(actress, firstNameOrder, japaneseNames);
		if (
			!(await confirmDialog(m.actresses_delete_title(), m.actresses_delete_confirm({ name }), {
				confirmLabel: m.actresses_delete_label(),
				variant: 'danger',
			}))
		)
			return;
		deleteActressMutation.mutate(actress.id);
	}

	function applySearch() {
		activeQuery = queryInput.trim();
		offset = 0;
	}

	function clearSearch() {
		queryInput = '';
		activeQuery = '';
		offset = 0;
	}

	function applySort() {
		offset = 0;
		saveActressSortPreferences(undefined, { sortBy, sortOrder });
	}

	function toggleSortOrder() {
		sortOrder = sortOrder === 'asc' ? 'desc' : 'asc';
		applySort();
	}

	function prevPage() {
		if (!canGoPrev) return;
		offset = Math.max(0, offset - limit);
	}

	function nextPage() {
		if (!canGoNext) return;
		offset += limit;
	}

	function resetMergeState() {
		mergeSession += 1;
		mergePolicy = 'fill_empty';
		mergeSourceQueue = [];
		mergeCurrentSourceId = null;
		mergeResolutions = {};
		lastPreviewErrorSourceId = null;
		mergeSummary = { success: 0, failed: 0, messages: [] };
	}

	function closeMergeModal() {
		if (mergeInFlight || mergeActressMutation.isPending) return;
		showMergeModal = false;
		mergePrimaryId = null;
		resetMergeState();
	}

	function startMergeSelected() {
		if (mergeInFlight || mergeActressMutation.isPending) return;
		if (selectedIds.length < 2) {
			toastStore.warning(m.actresses_select_at_least_two());
			return;
		}
		mergePrimaryId = selectedIds[0];
		showMergeModal = true;
		resetMergeState();
		resetMergeQueueAndPreview();
	}

	function resetMergeQueueAndPreview() {
		if (!mergePrimaryId || mergeInFlight || mergeActressMutation.isPending) return;
		mergeSession += 1;
		mergeSourceQueue = selectedIds.filter((id) => id !== mergePrimaryId);
		advanceMergeQueue();
	}

	function formatMergeValue(value: unknown): string {
		if (value === null || value === undefined || (typeof value === 'string' && value.trim() === ''))
			return m.actresses_empty_value();
		return String(value);
	}

	function setResolution(field: string, decision: ActressMergeResolution | undefined) {
		if (mergeInFlight || mergeActressMutation.isPending) return;
		const next = { ...mergeResolutions };
		if (decision) next[field] = decision;
		else delete next[field];
		mergeResolutions = next;
	}

	function setMergePolicy(policy: ActressMergePolicy) {
		if (mergeInFlight || mergeActressMutation.isPending) return;
		mergePolicy = policy;
	}

	function advanceMergeQueue() {
		mergePolicy = 'fill_empty';
		mergeResolutions = {};
		if (!mergePrimaryId || mergeSourceQueue.length === 0) {
			mergeCurrentSourceId = null;
			return;
		}
		lastPreviewErrorSourceId = null;
		mergeCurrentSourceId = mergeSourceQueue[0];
	}

	function applyCurrentMerge() {
		if (
			!mergePrimaryId ||
			!mergeCurrentSourceId ||
			!showMergeModal ||
			!mergePreview ||
			mergePreviewQuery.isFetching ||
			mergePreviewQuery.isError ||
			mergeInFlight ||
			mergeActressMutation.isPending
		)
			return;
		// Lock synchronously: the mutation observer updates on the next tick.
		mergeInFlight = true;
		mergeActressMutation.mutate({
			target_id: mergePrimaryId,
			source_id: mergeCurrentSourceId,
			policy: mergePolicy,
			resolutions: { ...mergeResolutions },
		});
	}

	function skipCurrentMerge() {
		if (!mergeCurrentSourceId || mergeInFlight || mergeActressMutation.isPending) return;
		mergeSummary = {
			...mergeSummary,
			messages: [...mergeSummary.messages, m.actresses_merge_skipped({ id: mergeCurrentSourceId })],
		};
		mergeSourceQueue = mergeSourceQueue.slice(1);
		advanceMergeQueue();
	}

	function refresh() {
		queryClient.invalidateQueries({ queryKey: ['actresses'] });
	}

	return {
		get queryInput() {
			return queryInput;
		},
		set queryInput(v: string) {
			queryInput = v;
		},
		get activeQuery() {
			return activeQuery;
		},
		get limit() {
			return limit;
		},
		get offset() {
			return offset;
		},
		get viewMode() {
			return viewMode;
		},
		set viewMode(v: 'cards' | 'compact' | 'table') {
			viewMode = v;
		},
		get sortBy() {
			return sortBy;
		},
		set sortBy(v: string) {
			sortBy = v as typeof sortBy;
			applySort();
		},
		get sortOrder() {
			return sortOrder;
		},
		get filter() {
			return filter;
		},
		set filter(v: ActressFilter | '') {
			filter = v;
			offset = 0;
		},
		hydrateSortPreferences,
		get editingId() {
			return editingId;
		},
		get form() {
			return form;
		},
		set form(v: ActressForm) {
			form = v;
		},
		get formError() {
			return formError;
		},
		get selectedIds() {
			return selectedIds;
		},
		get actresses() {
			return actresses;
		},
		get total() {
			return total;
		},
		get loading() {
			return loading;
		},
		get error() {
			return error;
		},
		get isRefreshing() {
			return isRefreshing;
		},
		get saveActressMutation() {
			return saveActressMutation;
		},
		get deleteActressMutation() {
			return deleteActressMutation;
		},
		get showMergeModal() {
			return showMergeModal;
		},
		set showMergeModal(v: boolean) {
			if (mergeInFlight || mergeActressMutation.isPending) return;
			if (!v) {
				closeMergeModal();
				return;
			}
			showMergeModal = v;
		},
		get mergePrimaryId() {
			return mergePrimaryId;
		},
		set mergePrimaryId(v: number | null) {
			if (mergeInFlight || mergeActressMutation.isPending) return;
			mergePrimaryId = v;
		},
		get mergeSourceQueue() {
			return mergeSourceQueue;
		},
		get mergeCurrentSourceId() {
			return mergeCurrentSourceId;
		},
		get mergePolicy() {
			return mergePolicy;
		},
		get mergeResolutions() {
			return mergeResolutions;
		},
		set mergeResolutions(v: Record<string, ActressMergeResolution>) {
			if (mergeInFlight || mergeActressMutation.isPending) return;
			mergeResolutions = v;
		},
		get mergeSummary() {
			return mergeSummary;
		},
		get mergePreview() {
			return mergePreview;
		},
		get mergePreviewQuery() {
			return mergePreviewQuery;
		},
		get mergePending() {
			return mergeInFlight || mergeActressMutation.isPending;
		},
		get mergeActressMutation() {
			return mergeActressMutation;
		},
		get currentPage() {
			return currentPage;
		},
		get totalPages() {
			return totalPages;
		},
		get canGoPrev() {
			return canGoPrev;
		},
		get canGoNext() {
			return canGoNext;
		},
		itemDelay,
		emptyForm,
		getDisplayName,
		getActressLabelByID,
		isSelected,
		toggleSelection,
		selectCurrentPage,
		clearSelection,
		resetForm,
		startEdit,
		saveActress,
		removeActress,
		applySearch,
		clearSearch,
		toggleSortOrder,
		prevPage,
		nextPage,
		closeMergeModal,
		startMergeSelected,
		resetMergeQueueAndPreview,
		formatMergeValue,
		setResolution,
		setMergePolicy,
		applyCurrentMerge,
		skipCurrentMerge,
		refresh,
	};
}
