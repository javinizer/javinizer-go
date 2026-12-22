import { cleanup, fireEvent, render, waitFor } from '@testing-library/svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { apiClient } from '$lib/api/client';
import type { Actress, Movie } from '$lib/api/types';
import { alertDialog } from '$lib/stores/dialog.svelte';
import * as m from '$lib/paraglide/messages';
import { deferred } from '$lib/test-fixtures';
import ActressEditor from './ActressEditor.svelte';

const config = vi.hoisted(() => ({ output: {} as Record<string, string | boolean>, metadata: {} }));
vi.mock('$lib/query/queries', () => ({ createConfigQuery: () => ({ data: config }) }));
vi.mock('$lib/stores/dialog.svelte', () => ({ alertDialog: vi.fn(), confirmDialog: vi.fn() }));

const alice = { id: 71, first_name: 'Alice', last_name: 'Example' };
const betty = { id: 72, first_name: 'Betty', last_name: 'Sample' };
const clara = { id: 73, first_name: 'Clara', last_name: 'Other' };
const a = { id: 1, first_name: 'Zoe', last_name: 'Abe' };
const b = { id: 2, first_name: 'Amy', last_name: 'Bell' };
const c = { id: 3, japanese_name: '花' };
const cast: Movie = {
	id: 'movie',
	title: 'Movie',
	cast_version: 'v1',
	actresses: [a, b, c],
	credits: [
		{ id: 11, actress_id: 1, order_index: 2 },
		{ id: 12, actress_id: 2, order_index: 0 },
		{ id: 13, actress_id: 3, order_index: 1 },
	],
};

const creditMovie = (override_name = '', user_override = false) => ({
	id: 'movie-draft',
	title: 'Movie',
	actresses: [{ id: 7, first_name: 'Shared', last_name: 'Identity' }],
	credits: [{ id: 41, actress_id: 7, override_name, user_override }],
});

type View = ReturnType<typeof render<typeof ActressEditor>>;
const btn = (view: View, name: string | RegExp, index?: number) => {
	if (index === undefined) return view.getByRole('button', { name }) as HTMLButtonElement;
	const list = view.getAllByRole('button', { name }) as HTMLButtonElement[];
	return index < 0 ? list.at(index)! : list[index];
};
const fieldVal = (view: View, label: string | RegExp) =>
	(view.getByLabelText(label) as HTMLInputElement).value;
const setField = (view: View, label: string | RegExp, value: string) =>
	fireEvent.input(view.getByLabelText(label), { target: { value } });
const openOverride = (view: View, index?: number) =>
	fireEvent.click(btn(view, 'This movie only', index));
const setOverride = (view: View, value: string) => setField(view, 'Name for this movie', value);
const overrideVal = (view: View) => fieldVal(view, 'Name for this movie');
const openModal = (view: View, edit: boolean) =>
	fireEvent.click(edit ? btn(view, 'Edit Actress', 0) : btn(view, 'Add Actress', 0));
const saveModal = (view: View, edit: boolean) =>
	fireEvent.click(edit ? btn(view, 'Save Changes', -1) : btn(view, 'Add Actress', -1));
async function selectCatalog(view: View, actress: Actress) {
	await fireEvent.focus(view.getByPlaceholderText(/Type to search actresses/));
	await fireEvent.click(
		await view.findByText(`${actress.last_name} ${actress.first_name}`, { selector: 'button p' }),
	);
}

beforeEach(() => {
	vi.spyOn(apiClient.actresses, 'getAliasGroup').mockResolvedValue({ canonical: '', names: [] });
	vi.spyOn(apiClient, 'searchActresses').mockResolvedValue([]);
});

afterEach(() => {
	cleanup();
	vi.restoreAllMocks();
	vi.clearAllMocks();
	config.output = {};
});

describe('ActressEditor ordering and modal edits', () => {
	it('moves in source order via keyboard and buttons without losing the open draft', async () => {
		const onUpdate = vi.fn();
		const onPersistEdits = vi.fn();
		const original = structuredClone(cast);
		const view = render(ActressEditor, { movie: cast, onUpdate, onPersistEdits });
		expect(btn(view, 'Move up Bell Amy').disabled).toBe(true);
		expect(btn(view, 'Move down Abe Zoe').disabled).toBe(true);
		await openOverride(view, 0);
		await setOverride(view, 'Draft');
		expect(onUpdate).not.toHaveBeenCalled();
		await fireEvent.keyDown(btn(view, 'Move down Bell Amy'), { key: 'ArrowDown' });
		expect(onUpdate).toHaveBeenCalledWith({
			...cast,
			actresses: [c, b, a],
			actress_order: 'manual',
		});
		expect(onPersistEdits).toHaveBeenCalledOnce();
		await view.rerender({ movie: onUpdate.mock.lastCall![0] });
		expect(view.getByDisplayValue('Draft').closest('li')).toBe(view.getAllByRole('listitem')[1]);
		await fireEvent.click(btn(view, 'Move up Bell Amy'));
		expect(onUpdate).toHaveBeenLastCalledWith({
			...cast,
			actresses: [b, c, a],
			actress_order: 'manual',
		});
		expect(cast).toEqual(original);
	});

	it('uses saved manual ranks before automatic order and resets to original credits', async () => {
		config.output = { actress_sort_order: 'alphabetical_desc' };
		const movie = {
			...cast,
			credits: [{ ...cast.credits![0], manual_order: 0 }, ...cast.credits!.slice(1)],
		};
		const onUpdate = vi.fn();
		const view = render(ActressEditor, { movie, onUpdate });
		const names = () => view.getAllByRole('img').map((el) => el.getAttribute('aria-label'));
		expect(names()).toEqual([
			'Drag to reorder Abe Zoe',
			'Drag to reorder Bell Amy',
			'Drag to reorder 花',
		]);
		expect(onUpdate).not.toHaveBeenCalled();
		await fireEvent.click(btn(view, 'Reset order'));
		expect(onUpdate).toHaveBeenCalledWith({
			...movie,
			actresses: [b, c, a],
			actress_order: 'reset',
		});
		await view.rerender({ movie: onUpdate.mock.lastCall![0] });
		expect(names()).toEqual([
			'Drag to reorder Bell Amy',
			'Drag to reorder Abe Zoe',
			'Drag to reorder 花',
		]);
	});

	it('sorts by English family then given name, keeping ties stable and missing English last', async () => {
		config.output = { first_name_order: true, actress_sort_order: 'alphabetical_asc' };
		const tie = { id: 4, first_name: 'zoe', last_name: 'ABE' };
		const earlier = { id: 5, first_name: 'Ann', last_name: 'abe' };
		const movie = { ...cast, actresses: [c, a, b, tie, earlier] };
		const onUpdate = vi.fn();
		const view = render(ActressEditor, { movie, onUpdate });
		expect(view.getAllByRole('listitem')[0].textContent).toContain('Ann abe');
		expect(onUpdate).not.toHaveBeenCalled();
		await fireEvent.click(btn(view, 'Z–A'));
		expect(onUpdate).toHaveBeenCalledWith({
			...movie,
			actresses: [b, a, tie, earlier, c],
			actress_order: 'manual',
		});
		await fireEvent.click(btn(view, 'A–Z'));
		expect(onUpdate).toHaveBeenLastCalledWith({
			...movie,
			actresses: [earlier, a, tie, b, c],
			actress_order: 'manual',
		});
	});

	it('edits displayed actress without submitting automatic order and handles drag/lock guards', async () => {
		config.output = { actress_sort_order: 'alphabetical_desc' };
		const onUpdate = vi.fn();
		const view = render(ActressEditor, { movie: cast, onUpdate });
		await openModal(view, true);
		expect(view.getByRole('dialog').getAttribute('aria-modal')).toBe('true');
		await setField(view, /First Name/, 'Changed');
		await saveModal(view, true);
		expect(onUpdate).toHaveBeenCalledWith({
			...cast,
			actresses: [a, { ...b, first_name: 'Changed' }, c],
		});
		view.unmount();

		config.output = {};
		const onDragUpdate = vi.fn();
		const dragView = render(ActressEditor, { movie: cast, onUpdate: onDragUpdate });
		const grip = dragView.getByLabelText('Drag to reorder Bell Amy');
		const target = dragView.getByText('Abe Zoe');
		await fireEvent.drop(target);
		await fireEvent.dragStart(grip);
		await fireEvent.dragOver(target);
		expect(onDragUpdate).not.toHaveBeenCalled();
		await fireEvent.drop(target);
		expect(onDragUpdate).toHaveBeenCalledWith({
			...cast,
			actresses: [c, a, b],
			actress_order: 'manual',
		});
		await dragView.rerender({ savingEdits: true });
		expect(grip.draggable).toBe(false);
		await fireEvent.click(btn(dragView, 'A–Z'));
		await dragView.rerender({ savingEdits: false, organizing: true });
		await fireEvent.dragStart(grip);
		await fireEvent.drop(target);
		expect(onDragUpdate).toHaveBeenCalledOnce();
	});

	it('emits authoritative cast generation when adding and tracks explicit thumbnail edits', async () => {
		const onUpdate = vi.fn();
		const onPersistEdits = vi.fn();
		const movie = {
			id: 'movie-1',
			title: 'Canonical title',
			cast_version: 'cast-v4',
			cropped_poster_url: 'https://example.test/crop.jpg',
			actresses: [],
		};
		const view = render(ActressEditor, { movie, onUpdate, onPersistEdits });
		await openModal(view, false);
		await setField(view, /First Name/i, 'New');
		await saveModal(view, false);
		await waitFor(() => expect(onUpdate).toHaveBeenCalled());
		expect(onUpdate.mock.lastCall![0]).toMatchObject({
			cast_version: 'cast-v4',
			title: 'Canonical title',
			cropped_poster_url: 'https://example.test/crop.jpg',
			actresses: [expect.objectContaining({ first_name: 'New' })],
		});
		expect(onPersistEdits).toHaveBeenCalledOnce();
		view.unmount();

		const onThumb = vi.fn();
		const thumbView = render(ActressEditor, {
			movie: {
				id: 'movie-thumb',
				title: 'Movie',
				cast_version: 'cast-v9',
				actresses: [
					{
						id: 3,
						first_name: 'Shared',
						last_name: 'Identity',
						thumb_url: 'https://old.test/thumb.jpg',
					},
				],
			},
			onUpdate: onThumb,
		});
		await openModal(thumbView, true);
		await setField(thumbView, /Thumbnail URL/i, 'https://new.test/thumb.jpg');
		await saveModal(thumbView, true);
		await waitFor(() => expect(onThumb).toHaveBeenCalled());
		expect(onThumb.mock.lastCall![0].actresses[0]).toMatchObject({
			thumb_url: 'https://new.test/thumb.jpg',
			thumb_edited: true,
		});
		thumbView.unmount();

		vi.mocked(apiClient.searchActresses).mockResolvedValue([
			{ id: 9, first_name: 'Other', last_name: 'Identity', thumb_url: 'https://b.test/thumb.jpg' },
		]);
		const onRebase = vi.fn();
		const rebaseView = render(ActressEditor, {
			movie: {
				id: 'movie-thumb-baseline',
				title: 'Movie',
				actresses: [
					{
						id: 3,
						first_name: 'First',
						last_name: 'Actress',
						thumb_url: 'https://a.test/thumb.jpg',
					},
				],
			},
			onUpdate: onRebase,
		});
		await openModal(rebaseView, true);
		await fireEvent.focus(rebaseView.getByPlaceholderText(/Type to search actresses/i));
		await fireEvent.click(await rebaseView.findByText('Identity Other'));
		await setField(rebaseView, /Thumbnail URL/i, 'https://new.test/thumb.jpg');
		await setField(rebaseView, /Thumbnail URL/i, 'https://b.test/thumb.jpg');
		await saveModal(rebaseView, true);
		await waitFor(() => expect(onRebase).toHaveBeenCalled());
		expect(onRebase.mock.lastCall![0].actresses[0]).toMatchObject({
			id: 9,
			thumb_url: 'https://b.test/thumb.jpg',
			thumb_edited: false,
		});
	});
});

describe('ActressEditor movie-specific credit overrides', () => {
	it('sets, shows, clears, refreshes, and hides override control when credit id is missing', async () => {
		const updateOverride = vi.spyOn(apiClient, 'updateCreditOverride').mockResolvedValue();
		const onUpdate = vi.fn();
		const onCreditOverridePersisted = vi.fn().mockResolvedValue(undefined);
		const movie = { ...creditMovie(), id: 'movie-sync', code: 'MOVIE-SYNC' };
		const view = render(ActressEditor, { movie, onUpdate, onCreditOverridePersisted });
		expect(view.queryByText('Movie-specific name')).toBeNull();
		await openOverride(view);
		await setOverride(view, 'Stage Name');
		await fireEvent.click(btn(view, 'Set name', -1));
		await waitFor(() => expect(updateOverride).toHaveBeenCalledWith(41, 'Stage Name', true));
		await waitFor(() => expect(onCreditOverridePersisted).toHaveBeenCalledWith('MOVIE-SYNC'));
		expect(onUpdate).not.toHaveBeenCalled();
		expect(await view.findByText('Movie-specific name')).toBeTruthy();

		await view.rerender({
			movie: {
				...movie,
				credits: [{ id: 41, actress_id: 7, override_name: 'Stage Name', user_override: true }],
			},
			onUpdate,
			onCreditOverridePersisted,
		});
		expect(overrideVal(view)).toBe('Stage Name');
		await fireEvent.click(btn(view, 'Clear override'));
		await waitFor(() => expect(updateOverride).toHaveBeenCalledWith(41, '', false));
		await waitFor(() => expect(view.queryByText('Movie-specific name')).toBeNull());
		view.unmount();

		const noCredit = render(ActressEditor, {
			movie: {
				id: 'movie-1',
				title: 'Movie',
				actresses: [{ id: 7, first_name: 'Shared' }],
				credits: [{ actress_id: 7 }],
			},
			onUpdate: vi.fn(),
		});
		expect(noCredit.queryByRole('button', { name: 'This movie only' })).toBeNull();
	});

	it.each(['refresh clone', 'scalar edit'])(
		'preserves open dirty draft across a %s',
		async (change) => {
			const movie = creditMovie();
			const view = render(ActressEditor, { movie, onUpdate: vi.fn() });
			await openOverride(view);
			await setOverride(view, 'Unsaved stage name');
			const next =
				change === 'refresh clone'
					? { ...structuredClone(movie), poster_url: 'new-poster.jpg' }
					: { ...movie, title: 'Updated scalar title' };
			await view.rerender({ movie: next });
			expect(overrideVal(view)).toBe('Unsaved stage name');
		},
	);

	it.each([false, true])(
		'rebases server override change while preserving dirty=%s',
		async (dirty) => {
			const movie = creditMovie();
			const view = render(ActressEditor, { movie, onUpdate: vi.fn() });
			await openOverride(view);
			if (dirty) await setOverride(view, 'Unsaved stage name');
			const refreshed = {
				...movie,
				credits: [{ ...movie.credits[0], override_name: 'Server name', user_override: true }],
			};
			await view.rerender({ movie: refreshed });
			expect(overrideVal(view)).toBe(dirty ? 'Unsaved stage name' : 'Server name');
			expect(view.getByText('Movie-specific name')).toBeTruthy();
			await view.rerender({ movie: { ...refreshed, title: 'Updated title' } });
			expect(overrideVal(view)).toBe(dirty ? 'Unsaved stage name' : 'Server name');
		},
	);

	it.each([
		{ clear: false, restoreSubmitted: false },
		{ clear: true, restoreSubmitted: false },
		{ clear: false, restoreSubmitted: true },
		{ clear: true, restoreSubmitted: true },
	])(
		'preserves edits typed during successful override request (clear=$clear, restored=$restoreSubmitted)',
		async ({ clear, restoreSubmitted }) => {
			const req = deferred<void>();
			const update = vi.spyOn(apiClient, 'updateCreditOverride').mockReturnValue(req.promise);
			const refreshed = vi.fn().mockResolvedValue(undefined);
			const movie = creditMovie(clear ? 'Existing name' : '', clear);
			const view = render(ActressEditor, {
				movie,
				onUpdate: vi.fn(),
				onCreditOverridePersisted: refreshed,
			});
			await openOverride(view);
			const submittedDraft = clear ? 'Existing name' : '  Saved name  ';
			if (!clear) await setOverride(view, submittedDraft);
			await fireEvent.click(btn(view, clear ? 'Clear override' : 'Set name'));
			expect(update).toHaveBeenCalledWith(41, clear ? '' : 'Saved name', !clear);
			expect((view.getByLabelText('Name for this movie') as HTMLInputElement).disabled).toBe(false);
			await setOverride(view, 'Next unsaved draft');
			if (restoreSubmitted) await setOverride(view, submittedDraft);
			req.resolve();
			await waitFor(() => expect(refreshed).toHaveBeenCalled());
			const expectedDraft = restoreSubmitted ? submittedDraft : 'Next unsaved draft';
			expect(overrideVal(view)).toBe(expectedDraft);
			if (clear) expect(view.queryByText('Movie-specific name')).toBeNull();
			else expect(view.getByText('Movie-specific name')).toBeTruthy();
			await view.rerender({
				movie: {
					...movie,
					credits: [
						{
							...movie.credits[0],
							override_name: clear ? '' : 'Saved name',
							user_override: !clear,
						},
					],
				},
			});
			expect(overrideVal(view)).toBe(expectedDraft);
			expect(view.queryByRole('alert')).toBeNull();
		},
	);

	it.each([
		{ clear: false, lostResponse: false },
		{ clear: true, lostResponse: false },
		{ clear: false, lostResponse: true },
		{ clear: true, lostResponse: true },
	])(
		'keeps newer baseline-valued input through confirmation ordering (clear=$clear, lost=$lostResponse)',
		async ({ clear, lostResponse }) => {
			vi.spyOn(console, 'error').mockImplementation(() => {});
			const req = deferred<void>();
			vi.spyOn(apiClient, 'updateCreditOverride').mockReturnValue(req.promise);
			const movie = creditMovie('Original', true);
			const view = render(ActressEditor, { movie, onUpdate: vi.fn() });
			await openOverride(view);
			if (!clear) await setOverride(view, 'Submitted');
			await fireEvent.click(btn(view, clear ? 'Clear override' : 'Set name'));
			await setOverride(view, 'New draft');
			await setOverride(view, 'Original');
			if (lostResponse) {
				req.reject(new Error('response lost'));
				await view.findByRole('alert');
			}
			await view.rerender({ movie: { ...movie, credits: movie.credits.map((x) => ({ ...x })) } });
			const confirmed = {
				...movie,
				credits: [
					{ ...movie.credits[0], override_name: clear ? '' : 'Submitted', user_override: !clear },
				],
			};
			await view.rerender({ movie: confirmed });
			expect(overrideVal(view)).toBe('Original');
			if (!lostResponse) {
				req.resolve();
				await waitFor(() => expect(btn(view, 'Set name').disabled).toBe(false));
			}
			await view.rerender({
				movie: { ...confirmed, credits: confirmed.credits.map((x) => ({ ...x })) },
			});
			expect(overrideVal(view)).toBe('Original');
			expect(view.queryByRole('alert')).toBeNull();
		},
	);

	it.each([false, true])(
		'rebases a newer draft once its exact value is confirmed (lost=%s)',
		async (lostResponse) => {
			vi.spyOn(console, 'error').mockImplementation(() => {});
			const req = deferred<void>();
			vi.spyOn(apiClient, 'updateCreditOverride').mockReturnValue(req.promise);
			const movie = creditMovie();
			const view = render(ActressEditor, { movie, onUpdate: vi.fn() });
			await openOverride(view);
			await setOverride(view, 'Submitted');
			await fireEvent.click(btn(view, 'Set name'));
			await setOverride(view, 'Other draft');
			await setOverride(view, 'Submitted');
			if (lostResponse) {
				req.reject(new Error('response lost'));
				await view.findByRole('alert');
			}
			await view.rerender({
				movie: {
					...movie,
					credits: [{ ...movie.credits[0], override_name: 'Submitted', user_override: true }],
				},
			});
			if (!lostResponse) {
				req.resolve();
				await waitFor(() => expect(btn(view, 'Set name').disabled).toBe(false));
			}
			await view.rerender({ movie: { ...movie, credits: movie.credits.map((x) => ({ ...x })) } });
			expect(overrideVal(view)).toBe('');
			expect(view.queryByText('Movie-specific name')).toBeNull();
			expect(view.queryByRole('alert')).toBeNull();
		},
	);

	it.each([false, true])(
		'preserves acknowledged sibling saves when responses arrive out of order (clearFirst=%s)',
		async (clearFirst) => {
			const pending = new Map<number, () => void>();
			vi.spyOn(apiClient, 'updateCreditOverride').mockImplementation(
				(id) => new Promise<void>((r) => void pending.set(id, r)),
			);
			const refresh = vi.fn().mockResolvedValue(undefined);
			const movie = creditMovie(clearFirst ? 'First old name' : '', clearFirst);
			movie.actresses.push({ id: 8, first_name: 'Second', last_name: 'Identity' });
			movie.credits.push({ id: 42, actress_id: 8, override_name: '', user_override: false });
			const view = render(ActressEditor, {
				movie,
				onUpdate: vi.fn(),
				onCreditOverridePersisted: refresh,
			});
			await openOverride(view, 0);
			if (!clearFirst) await setOverride(view, 'First saved name');
			await fireEvent.click(btn(view, clearFirst ? 'Clear override' : 'Set name'));
			await openOverride(view, 1);
			await setOverride(view, 'Second saved name');
			await fireEvent.click(btn(view, 'Set name'));
			pending.get(42)!();
			await waitFor(() => expect(refresh).toHaveBeenCalledTimes(1));
			pending.get(41)!();
			await waitFor(() => expect(refresh).toHaveBeenCalledTimes(2));
			expect(view.getAllByText('Movie-specific name')).toHaveLength(clearFirst ? 1 : 2);
			await openOverride(view, 0);
			expect(overrideVal(view)).toBe(clearFirst ? '' : 'First saved name');
			await openOverride(view, 1);
			expect(overrideVal(view)).toBe('Second saved name');
		},
	);

	it.each([41, 42])(
		'keeps each pending credit locked when credit%s finishes first',
		async (firstFinished) => {
			const pending = new Map<number, () => void>();
			const update = vi
				.spyOn(apiClient, 'updateCreditOverride')
				.mockImplementation((id) => new Promise<void>((r) => void pending.set(id, r)));
			const refresh = vi.fn().mockResolvedValue(undefined);
			const movie = creditMovie();
			movie.actresses.push({ id: 8, first_name: 'Second', last_name: 'Identity' });
			movie.credits.push({ id: 42, actress_id: 8, override_name: '', user_override: false });
			const view = render(ActressEditor, {
				movie,
				onUpdate: vi.fn(),
				onCreditOverridePersisted: refresh,
			});
			await openOverride(view, 0);
			await setOverride(view, 'First name');
			await fireEvent.click(btn(view, 'Set name'));
			await openOverride(view, 1);
			await setOverride(view, 'Second name');
			await fireEvent.click(btn(view, 'Set name'));
			const toggles = () =>
				view.getAllByRole('button', { name: 'This movie only' }) as HTMLButtonElement[];
			expect(toggles().map((x) => x.disabled)).toEqual([true, true]);
			await fireEvent.click(toggles()[0]);
			expect(overrideVal(view)).toBe('Second name');
			expect(update).toHaveBeenCalledTimes(2);
			pending.get(firstFinished)!();
			await waitFor(() => expect(refresh).toHaveBeenCalledTimes(1));
			expect(toggles().map((x) => x.disabled)).toEqual(
				firstFinished === 41 ? [false, true] : [true, false],
			);
			pending.get(firstFinished === 41 ? 42 : 41)!();
			await waitFor(() => expect(refresh).toHaveBeenCalledTimes(2));
			expect(toggles().map((x) => x.disabled)).toEqual([false, false]);
		},
	);

	it('handles reverted local edits, acknowledged metadata overlays, authoritative reverts, and failed retries', async () => {
		const m1 = creditMovie('Original', true);
		const v1 = render(ActressEditor, { movie: m1, onUpdate: vi.fn() });
		await openOverride(v1);
		await setOverride(v1, 'Temporary');
		await setOverride(v1, 'Original');
		await v1.rerender({
			movie: { ...m1, credits: [{ ...m1.credits[0], override_name: 'Updated' }] },
		});
		expect(overrideVal(v1)).toBe('Updated');
		v1.unmount();

		vi.spyOn(apiClient, 'updateCreditOverride').mockResolvedValue();
		const m2 = creditMovie();
		const v2 = render(ActressEditor, { movie: m2, onUpdate: vi.fn() });
		await openOverride(v2);
		await setOverride(v2, 'Saved name');
		await fireEvent.click(btn(v2, 'Set name'));
		await waitFor(() => expect(v2.getByText('Movie-specific name')).toBeTruthy());
		await v2.rerender({ movie: { ...m2, title: 'Updated title' } });
		expect(overrideVal(v2)).toBe('Saved name');
		await v2.rerender({ movie: { ...m2, credits: m2.credits.map((x) => ({ ...x })) } });
		expect(overrideVal(v2)).toBe('');
		expect(v2.queryByText('Movie-specific name')).toBeNull();
		v2.unmount();

		vi.spyOn(console, 'error').mockImplementation(() => {});
		const save = vi.spyOn(apiClient, 'updateCreditOverride');
		save.mockClear();
		save.mockRejectedValueOnce(new Error('offline')).mockResolvedValue();
		const m3 = creditMovie();
		const v3 = render(ActressEditor, { movie: m3, onUpdate: vi.fn() });
		await openOverride(v3);
		await setOverride(v3, 'Retry name');
		await fireEvent.click(btn(v3, 'Set name'));
		await v3.findByRole('alert');
		await v3.rerender({ movie: { ...m3, title: 'Updated title' } });
		expect(overrideVal(v3)).toBe('Retry name');
		expect(v3.getByRole('alert')).toBeTruthy();
		await fireEvent.click(btn(v3, 'Set name'));
		await waitFor(() => expect(save).toHaveBeenCalledTimes(2));
		await waitFor(() => expect(v3.queryByRole('alert')).toBeNull());
	});

	it.each([
		{ clear: false, newerDraft: false },
		{ clear: false, newerDraft: true },
		{ clear: true, newerDraft: false },
		{ clear: true, newerDraft: true },
	])(
		'clears a confirmed failed override (clear=$clear, newerDraft=$newerDraft)',
		async ({ clear, newerDraft }) => {
			vi.spyOn(console, 'error').mockImplementation(() => {});
			vi.spyOn(apiClient, 'updateCreditOverride').mockRejectedValue(new Error('response lost'));
			const movie = creditMovie(clear ? 'Existing name' : '', clear);
			const view = render(ActressEditor, { movie, onUpdate: vi.fn() });
			await openOverride(view);
			if (!clear) await setOverride(view, 'Attempted name');
			await fireEvent.click(btn(view, clear ? 'Clear override' : 'Set name'));
			await view.findByRole('alert');
			if (newerDraft) await setOverride(view, 'Next unsaved draft');
			await view.rerender({ movie: { ...movie, credits: movie.credits.map((x) => ({ ...x })) } });
			expect(view.getByRole('alert')).toBeTruthy();
			await view.rerender({
				movie: {
					...movie,
					credits: [
						{
							...movie.credits[0],
							override_name: clear ? 'Existing name' : 'Attempted name',
							user_override: false,
						},
					],
				},
			});
			expect(view.getByRole('alert')).toBeTruthy();
			const confirmed = {
				...movie,
				credits: [
					{
						...movie.credits[0],
						override_name: clear ? '' : 'Attempted name',
						user_override: !clear,
					},
				],
			};
			await view.rerender({ movie: confirmed });
			expect(view.queryByRole('alert')).toBeNull();
			expect(overrideVal(view)).toBe(
				newerDraft ? 'Next unsaved draft' : clear ? '' : 'Attempted name',
			);
			if (clear) expect(view.queryByText('Movie-specific name')).toBeNull();
			else expect(view.getByText('Movie-specific name')).toBeTruthy();
			await view.rerender({
				movie: { ...confirmed, credits: confirmed.credits.map((x) => ({ ...x })) },
			});
			expect(view.queryByRole('alert')).toBeNull();
		},
	);

	it('ignores late request error after authoritative confirmation, resets on identity/credit removal/reassignment, and honours mutation gating', async () => {
		vi.spyOn(console, 'error').mockImplementation(() => {});
		const req = deferred<void>();
		vi.spyOn(apiClient, 'updateCreditOverride').mockReturnValue(req.promise);
		const movie = creditMovie();
		const view = render(ActressEditor, { movie, onUpdate: vi.fn() });
		await openOverride(view);
		await setOverride(view, 'Confirmed name');
		await fireEvent.click(btn(view, 'Set name'));
		await view.rerender({
			movie: {
				...movie,
				credits: [{ ...movie.credits[0], override_name: 'Confirmed name', user_override: true }],
			},
		});
		req.reject(new Error('response lost'));
		await waitFor(() => expect(btn(view, 'Set name').disabled).toBe(false));
		expect(view.queryByRole('alert')).toBeNull();
		expect(view.getByText('Movie-specific name')).toBeTruthy();
		view.unmount();

		const v2 = render(ActressEditor, { movie, onUpdate: vi.fn() });
		await openOverride(v2);
		await setOverride(v2, 'Removed draft');
		await v2.rerender({ movie: { ...movie, credits: [] } });
		expect(v2.queryByLabelText('Name for this movie')).toBeNull();
		await v2.rerender({ movie });
		await openOverride(v2);
		expect(overrideVal(v2)).toBe('');
		await setOverride(v2, 'Other actress draft');
		await v2.rerender({
			movie: {
				...movie,
				actresses: [{ id: 9, first_name: 'New', last_name: 'Identity' }],
				credits: [
					{
						...movie.credits[0],
						actress_id: 9,
						override_name: 'New identity name',
						user_override: true,
					},
				],
			},
		});
		expect(v2.queryByLabelText('Name for this movie')).toBeNull();
		await openOverride(v2);
		expect(overrideVal(v2)).toBe('New identity name');
		v2.unmount();

		const updateSpy = vi.spyOn(apiClient, 'updateCreditOverride');
		updateSpy.mockClear();
		updateSpy.mockResolvedValue();
		const onCreditMutationStart = vi.fn(() => null);
		const gated = render(ActressEditor, {
			movie: creditMovie('Old', true),
			onUpdate: vi.fn(),
			onCreditMutationStart,
		});
		await openOverride(gated);
		await fireEvent.click(btn(gated, 'Clear override'));
		expect(onCreditMutationStart).toHaveBeenCalledWith('credit:41', 'movie-draft');
		expect(updateSpy).not.toHaveBeenCalled();
		await gated.rerender({ organizing: true });
		expect(btn(gated, 'Clear override').disabled).toBe(true);
		expect(btn(gated, 'Set name').disabled).toBe(true);
		gated.unmount();

		const late = deferred<void>();
		vi.spyOn(apiClient, 'updateCreditOverride').mockReturnValue(late.promise);
		const finish = vi.fn().mockResolvedValue(undefined);
		const onCreditOverridePersisted = vi.fn();
		const unmounted = render(ActressEditor, {
			movie: creditMovie('Old', true),
			onUpdate: vi.fn(),
			onCreditMutationStart: () => ({ isCurrent: () => false, finish }),
			onCreditOverridePersisted,
		});
		await openOverride(unmounted);
		await fireEvent.click(btn(unmounted, 'Clear override'));
		unmounted.unmount();
		const failure = new Error('Old failure');
		late.reject(failure);
		await waitFor(() => expect(finish).toHaveBeenCalledWith(failure));
		expect(onCreditOverridePersisted).not.toHaveBeenCalled();
	});

	it.each(['id', 'code', 'content_id'] as const)(
		'resets editor when movie %s changes, even with reused credit IDs',
		async (identity) => {
			const movie = { ...creditMovie(), [identity]: 'movie-A' };
			const view = render(ActressEditor, { movie, onUpdate: vi.fn() });
			await openOverride(view);
			await setOverride(view, 'Old movie draft');
			await view.rerender({ movie: { ...movie, [identity]: 'movie-B' } });
			expect(view.queryByLabelText('Name for this movie')).toBeNull();
			await openOverride(view);
			expect(overrideVal(view)).toBe('');
		},
	);
});

describe('ActressEditor catalog identity & existing-name validation', () => {
	const setup = (list: Actress[]) => {
		const movie = {
			id: 'movie-test',
			title: 'Test',
			cast_version: 'cast-v7',
			actresses: list,
			credits: [{ id: 41, actress_id: 71, override_name: 'Movie name', user_override: true }],
		};
		const onUpdate = vi.fn();
		const onPersistEdits = vi.fn();
		return {
			...render(ActressEditor, { movie, onUpdate, onPersistEdits }),
			movie,
			onUpdate,
			onPersistEdits,
		};
	};

	it.each([false, true])(
		'rejects duplicate selection and lets draft recover (edit=%s)',
		async (edit) => {
			vi.mocked(apiClient.searchActresses).mockResolvedValue([alice, betty, clara]);
			const view = setup([alice, betty]);
			const original = structuredClone(view.movie);
			await openModal(view, edit);
			await selectCatalog(view, betty);
			await setField(view, /Japanese Name/, 'Draft name');
			await saveModal(view, edit);
			expect(alertDialog).toHaveBeenCalledWith(
				m.editor_validation_title(),
				m.editor_duplicate_actress_body(),
			);
			expect(view.onUpdate).not.toHaveBeenCalled();
			expect(view.onPersistEdits).not.toHaveBeenCalled();
			expect(view.movie).toEqual(original);
			expect(fieldVal(view, /Japanese Name/)).toBe('Draft name');
			expect(fieldVal(view, /First Name/)).toBe('Betty');
			expect(view.getByText('Movie-specific name')).toBeTruthy();
			await saveModal(view, edit);
			expect(view.onPersistEdits).not.toHaveBeenCalled();
			await selectCatalog(view, clara);
			await saveModal(view, edit);
			expect(view.onUpdate).toHaveBeenCalledOnce();
			expect(view.onPersistEdits).toHaveBeenCalledOnce();
			expect(view.onUpdate.mock.calls[0][0]).toEqual({
				...original,
				actresses: edit ? [clara, betty] : [alice, betty, clara],
			});
		},
	);

	it('allows selecting edited row itself and distinct catalog identities with same name', async () => {
		vi.mocked(apiClient.searchActresses).mockResolvedValue([alice, betty, clara]);
		const view = setup([alice, betty]);
		await openModal(view, true);
		await selectCatalog(view, alice);
		await setField(view, /First Name/, 'Updated');
		await saveModal(view, true);
		expect(alertDialog).not.toHaveBeenCalled();
		expect(view.onUpdate).toHaveBeenCalledWith({
			...view.movie,
			actresses: [{ ...alice, first_name: 'Updated' }, betty],
		});
		expect(view.onPersistEdits).toHaveBeenCalledOnce();
		view.unmount();

		const sameName = { ...alice, id: 74 };
		vi.mocked(apiClient.searchActresses).mockResolvedValue([sameName]);
		const v2 = setup([alice]);
		await openModal(v2, false);
		await selectCatalog(v2, sameName);
		await saveModal(v2, false);
		expect(alertDialog).not.toHaveBeenCalled();
		expect(v2.onUpdate.mock.calls[0][0].actresses).toEqual([alice, sameName]);
		expect(v2.onPersistEdits).toHaveBeenCalledOnce();
	});

	it.each([undefined, 0, -1])(
		'allows unsaved identity %s without name deduplication',
		async (id) => {
			const unsaved = { ...alice, id };
			vi.mocked(apiClient.searchActresses).mockResolvedValue([unsaved]);
			const view = setup([alice]);
			await openModal(view, false);
			await selectCatalog(view, unsaved);
			await saveModal(view, false);
			expect(alertDialog).not.toHaveBeenCalled();
			expect(view.onUpdate.mock.calls[0][0].actresses).toEqual([alice, unsaved]);
			expect(view.onPersistEdits).toHaveBeenCalledOnce();
		},
	);

	it.each([
		['absent names', { id: 71, dmm_id: 123 }],
		['unnamed', { id: 71, first_name: '', last_name: '', japanese_name: '' }],
		['DMM-only', { id: 71, dmm_id: 123, first_name: '', last_name: '', japanese_name: '' }],
		['surname-only', { id: 71, first_name: '', last_name: 'Surname', japanese_name: '' }],
		['first-name control', { id: 71, first_name: 'First', last_name: '', japanese_name: '' }],
		['Japanese-name control', { id: 71, first_name: '', last_name: '', japanese_name: '名前' }],
	])('permits thumbnail-only save without changing valid %s identity', async (_, actor) => {
		const view = setup([actor]);
		await openModal(view, true);
		await setField(view, 'Thumbnail URL', 'https://example.test/new-thumb.jpg');
		await saveModal(view, true);
		expect(alertDialog).not.toHaveBeenCalled();
		expect(view.onUpdate).toHaveBeenCalledOnce();
		expect(view.onPersistEdits).toHaveBeenCalledOnce();
		expect(view.onUpdate.mock.lastCall![0].actresses).toEqual([
			{ ...actor, thumb_url: 'https://example.test/new-thumb.jpg', thumb_edited: true },
		]);
		expect(view.onUpdate.mock.lastCall![0].credits).toEqual(view.movie.credits);
	});

	it('enforces name rules on new last-only identity, clearing all names, replacement catalog id, and baseline reset', async () => {
		const v1 = setup([]);
		await openModal(v1, false);
		await setField(v1, 'Last Name', 'Surname');
		await saveModal(v1, false);
		expect(alertDialog).toHaveBeenCalledWith(
			m.editor_validation_title(),
			m.editor_validation_body(),
		);
		expect(v1.onUpdate).not.toHaveBeenCalled();
		v1.unmount();

		const v2 = setup([{ ...alice, japanese_name: '日本名' }]);
		await openModal(v2, true);
		for (const label of ['First Name', 'Last Name', 'Japanese Name']) await setField(v2, label, '');
		await saveModal(v2, true);
		expect(v2.onUpdate).not.toHaveBeenCalled();
		v2.unmount();

		const surnameOnly = { id: 71, first_name: '', last_name: 'Surname', japanese_name: '' };
		vi.mocked(apiClient.searchActresses).mockResolvedValue([{ ...surnameOnly, id: 72 }]);
		const v3 = setup([surnameOnly]);
		await openModal(v3, true);
		await fireEvent.focus(v3.getByPlaceholderText(/Type to search actresses/));
		await fireEvent.click(await v3.findByRole('button', { name: /Surname/ }));
		await setField(v3, 'Thumbnail URL', 'https://example.test/new.jpg');
		await saveModal(v3, true);
		expect(v3.onUpdate).not.toHaveBeenCalled();
		v3.unmount();

		vi.mocked(apiClient.searchActresses).mockResolvedValue([surnameOnly]);
		const v4 = setup([surnameOnly]);
		await openModal(v4, true);
		await fireEvent.click(btn(v4, 'Cancel'));
		await openModal(v4, false);
		await fireEvent.focus(v4.getByPlaceholderText(/Type to search actresses/));
		await fireEvent.click(await v4.findByRole('button', { name: /Surname/ }));
		await saveModal(v4, false);
		expect(v4.onUpdate).not.toHaveBeenCalled();
	});

	it.each([undefined, 0, -1])(
		'rejects thumbnail-only edits of unpersisted row (%s)',
		async (id) => {
			const view = setup([{ id, first_name: '', last_name: 'Surname', japanese_name: '' }]);
			await openModal(view, true);
			await setField(view, 'Thumbnail URL', 'https://example.test/new.jpg');
			await saveModal(view, true);
			expect(alertDialog).toHaveBeenCalledWith(
				m.editor_validation_title(),
				m.editor_validation_body(),
			);
			expect(view.onUpdate).not.toHaveBeenCalled();
		},
	);

	it.each(['First Name', 'Last Name', 'Japanese Name'])(
		'does not exempt changed %s from name rule',
		async (label) => {
			const actor = { id: 71, first_name: ' ', last_name: 'Surname', japanese_name: ' ' };
			const view = setup([actor]);
			await openModal(view, true);
			await setField(view, label, '');
			await saveModal(view, true);
			expect(alertDialog).toHaveBeenCalledWith(
				m.editor_validation_title(),
				m.editor_validation_body(),
			);
			expect(view.onUpdate).not.toHaveBeenCalled();
			expect(actor).toEqual({ id: 71, first_name: ' ', last_name: 'Surname', japanese_name: ' ' });
		},
	);

	it.each(['First Name', 'Japanese Name'])('allows normal %s edits', async (label) => {
		const view = setup([{ ...alice, japanese_name: '日本名' }]);
		await openModal(view, true);
		await setField(view, label, 'Updated');
		await saveModal(view, true);
		expect(alertDialog).not.toHaveBeenCalled();
		expect(view.onUpdate).toHaveBeenCalledOnce();
	});
});
