import { cleanup, fireEvent, render, waitFor } from '@testing-library/svelte';
import type { QueryClient } from '@tanstack/svelte-query';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { createTestQueryClient } from '$lib/test-setup';
import { deferred } from '$lib/test-fixtures';
import QueryClientWrapper from '$lib/components/QueryClientWrapper.svelte';
import { ActressClient } from '$lib/api/clients/actress';
import { ApiError } from '$lib/api/clients/common';
import type { CreditCollision } from '$lib/api/types';

vi.mock('$lib/api/client', () => ({
	apiClient: { listCollisions: vi.fn(), resolveCollision: vi.fn(), searchActresses: vi.fn() },
}));

import CollisionPanel from './CollisionPanel.svelte';
const { apiClient } = await import('$lib/api/client');
const listCollisions = vi.mocked(apiClient.listCollisions);
const resolveCollision = vi.mocked(apiClient.resolveCollision);
const searchActresses = vi.mocked(apiClient.searchActresses);

const clients: QueryClient[] = [];
const verifiedTarget = { id: 8, first_name: 'Verified', last_name: 'Target', verified: true };

const collision = (overrides: Partial<CreditCollision> = {}): CreditCollision => ({
	id: 1,
	credit_id: 1,
	movie_content_id: 'movie-1',
	field: 'identity_link',
	reported_value: 'Candidate Name',
	canonical_value: 'Candidate Name',
	status: 'open',
	occurrences: 1,
	current_actress_id: 7,
	allowed_resolutions: ['adopt_canonical', 'reassign'],
	...overrides,
});

function mountPanel(
	props: Record<string, unknown> = {},
	opts: { rows?: CreditCollision[]; cached?: CreditCollision[] } = {},
) {
	if (opts.rows !== undefined) listCollisions.mockResolvedValue({ collisions: opts.rows });
	const client = createTestQueryClient({
		defaultOptions: { queries: { retry: false, gcTime: 0 } },
	});
	clients.push(client);
	if (opts.cached) client.setQueryData(['collisions', 'movie-1'], { collisions: opts.cached });
	return {
		...render(
			CollisionPanel,
			{ movieContentId: 'movie-1', ...props },
			{
				wrapper: QueryClientWrapper,
				wrapperProps: { client },
			},
		),
		client,
	};
}

beforeEach(() => vi.resetAllMocks());
afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
	clients.splice(0).forEach((c) => c.clear());
});

describe('CollisionPanel server-derived actions, stale handling, and mutation lifecycle', () => {
	it('renders server-derived actions, explains equal names, preserves long URLs, and relinks verified target', async () => {
		searchActresses.mockResolvedValue([
			{ id: 7, first_name: 'Current', last_name: 'Actress', verified: true },
			verifiedTarget,
			{ id: 9, first_name: 'Hidden', last_name: 'Candidate', verified: false },
		]);
		resolveCollision.mockResolvedValue({ resolved: true, remaining_open: 0 });
		const promptSpy = vi.spyOn(window, 'prompt');

		const view = mountPanel({}, { rows: [collision()] });
		await view.findByText(/Matching names do not confirm/);
		expect(view.getByText(/Current linked identity #7/)).toBeTruthy();
		expect(view.queryByText('Catalog says')).toBeNull();
		expect(view.getByRole('button', { name: /Verify this identity/ })).toBeTruthy();
		expect(view.queryByRole('button', { name: /Keep catalog/ })).toBeNull();
		expect(view.queryByRole('button', { name: 'Alias' })).toBeNull();

		await fireEvent.click(view.getByRole('button', { name: 'Relink' }));
		await waitFor(() => expect(searchActresses).toHaveBeenCalledWith(''));
		expect(view.queryByRole('button', { name: /Current Actress.*#7/ })).toBeNull();
		expect(view.queryByRole('button', { name: /Hidden Candidate.*#9/ })).toBeNull();
		await fireEvent.click(view.getByRole('button', { name: /Target Verified.*#8/ }));
		expect(view.getByText('Selected target: Target Verified #8')).toBeTruthy();
		await fireEvent.click(view.getByRole('button', { name: 'Confirm relink' }));
		await waitFor(() =>
			expect(resolveCollision).toHaveBeenCalledWith(1, {
				resolution: 'reassign',
				target_actress_id: 8,
			}),
		);
		expect(promptSpy).not.toHaveBeenCalled();
		view.unmount();

		const v2 = mountPanel(
			{},
			{
				rows: [
					collision({
						field: 'credited_name',
						allowed_resolutions: ['keep_identity', 'adopt_canonical', 'adopt_alias', 'reassign'],
					}),
				],
			},
		);
		for (const name of [/Keep catalog/, /Adopt as truth/, 'Alias', 'Relink']) {
			await waitFor(() => expect(v2.getByRole('button', { name })).toBeTruthy());
		}
		v2.unmount();

		const reported = 'https://images.invalid/' + 'same-prefix/'.repeat(30) + 'reported.jpg';
		const canonical = 'https://images.invalid/' + 'same-prefix/'.repeat(30) + 'catalog.jpg';
		const v3 = mountPanel(
			{},
			{
				rows: [
					collision({
						field: 'reported_thumb_url',
						reported_value: reported,
						canonical_value: canonical,
					}),
				],
			},
		);
		expect((await v3.findByText(reported)).classList.contains('truncate')).toBe(false);
		expect(v3.getByText(canonical).classList.contains('truncate')).toBe(false);
		expect(v3.queryByText(/Matching names do not confirm/)).toBeNull();
	});

	it('distinguishes same-name identities with Japanese name and DMM ID', async () => {
		searchActresses.mockResolvedValue([
			{
				id: 8,
				dmm_id: 1109243,
				first_name: 'Nagisa',
				last_name: 'Hazuki',
				japanese_name: '葉月なぎさ',
				verified: true,
			},
			{
				id: 9,
				dmm_id: 1034095,
				first_name: 'Nagisa',
				last_name: 'Hazuki',
				japanese_name: '葉月渚',
				verified: true,
			},
		]);
		resolveCollision.mockResolvedValue({ resolved: true, remaining_open: 0 });
		const view = mountPanel(
			{},
			{
				rows: [
					collision({
						reported_value: 'Hazuki Nagisa',
						canonical_value: 'Hazuki Nagisa',
						current_actress: {
							id: 7,
							dmm_id: 0,
							first_name: 'Nagisa',
							last_name: 'Hazuki',
							japanese_name: '',
							verified: false,
						},
					}),
				],
			},
		);
		await view.findByText('Unverified candidate');
		expect(view.getByText('Unknown')).toBeTruthy();
		await fireEvent.click(view.getByRole('button', { name: 'Relink' }));
		const first = await view.findByRole('button', {
			name: /Hazuki Nagisa #8.*葉月なぎさ.*1109243/,
		});
		expect(view.getByRole('button', { name: /Hazuki Nagisa #9.*葉月渚.*1034095/ })).toBeTruthy();
		await fireEvent.click(first);
		expect(view.getByText('Selected target: Hazuki Nagisa #8')).toBeTruthy();
		expect(view.getAllByText('葉月なぎさ')).toHaveLength(2);
		expect(view.getAllByText('1109243')).toHaveLength(2);
		await fireEvent.click(view.getByRole('button', { name: 'Confirm relink' }));
		await waitFor(() =>
			expect(resolveCollision).toHaveBeenCalledWith(1, {
				resolution: 'reassign',
				target_actress_id: 8,
			}),
		);
	});

	it('refreshes stale 409, guards cross-movie 409, and keeps retryable chooser on 500', async () => {
		const onResolved = vi.fn();
		listCollisions
			.mockResolvedValueOnce({ collisions: [collision()] })
			.mockResolvedValueOnce({ collisions: [] });
		searchActresses.mockResolvedValue([verifiedTarget]);
		resolveCollision.mockRejectedValue(new ApiError('collision is not open', undefined, null, 409));
		const v1 = mountPanel({ onResolved });
		await fireEvent.click(await v1.findByRole('button', { name: 'Relink' }));
		await fireEvent.click(await v1.findByRole('button', { name: /Target Verified.*#8/ }));
		await fireEvent.click(v1.getByRole('button', { name: 'Confirm relink' }));
		await waitFor(() => expect(listCollisions).toHaveBeenCalledTimes(2));
		await waitFor(() => expect(v1.queryByRole('button', { name: 'Confirm relink' })).toBeNull());
		expect(v1.queryByText('collision is not open')).toBeNull();
		expect(onResolved).toHaveBeenCalledWith(0, 'movie-1');
		v1.unmount();

		onResolved.mockClear();
		const req = deferred<never>();
		resolveCollision.mockReturnValue(req.promise);
		const v2 = mountPanel({ onResolved }, { rows: [collision()] });
		await fireEvent.click(await v2.findByRole('button', { name: /Verify this identity/ }));
		await v2.rerender({ movieContentId: 'movie-2', onResolved });
		req.reject(new ApiError('collision is not open', undefined, null, 409));
		await new Promise((r) => setTimeout(r, 0));
		expect(onResolved).not.toHaveBeenCalled();
		v2.unmount();

		listCollisions.mockReset().mockResolvedValue({ collisions: [collision()] });
		resolveCollision.mockRejectedValue(new ApiError('temporary failure', undefined, null, 500));
		const v3 = mountPanel();
		await fireEvent.click(await v3.findByRole('button', { name: 'Relink' }));
		await fireEvent.click(await v3.findByRole('button', { name: /Target Verified.*#8/ }));
		await fireEvent.click(v3.getByRole('button', { name: 'Confirm relink' }));
		await waitFor(() => expect(v3.getByText('temporary failure')).toBeTruthy());
		expect(v3.getByRole('button', { name: 'Confirm relink' })).toBeTruthy();
		expect(listCollisions).toHaveBeenCalledTimes(1);
	});

	it.each(['success', 'stale', 'failure'])(
		'settles originating mutation after %s resolution',
		async (outcome) => {
			const error = new ApiError(
				'Resolution failed',
				undefined,
				null,
				outcome === 'stale' ? 409 : 500,
			);
			if (outcome === 'success')
				resolveCollision.mockResolvedValue({ resolved: true, remaining_open: 0 });
			else resolveCollision.mockRejectedValue(error);
			const finish = vi.fn().mockResolvedValue(undefined);
			const onMutationStart = vi.fn(() => ({ isCurrent: () => true, finish }));
			const onResolved = vi.fn();
			const view = mountPanel({ onMutationStart, onResolved }, { rows: [collision()] });
			await fireEvent.click(await view.findByRole('button', { name: /Verify this identity/ }));
			await waitFor(() => expect(finish).toHaveBeenCalledOnce());
			expect(onMutationStart).toHaveBeenCalledWith('collision:1', 'movie-1');
			expect(finish).toHaveBeenCalledWith(
				outcome === 'failure' ? error : outcome === 'stale' ? undefined : null,
			);
			expect(onResolved).not.toHaveBeenCalled();
		},
	);

	it.each(['success', 'failure'])(
		'ignores late %s from disposed panel before any refetch',
		async (outcome) => {
			const req = deferred<{ resolved: boolean; remaining_open: number }>();
			resolveCollision.mockReturnValue(req.promise);
			const finish = vi.fn().mockResolvedValue(undefined);
			const onResolved = vi.fn();
			const view = mountPanel(
				{ onMutationStart: () => ({ isCurrent: () => false, finish }), onResolved },
				{ rows: [collision()] },
			);
			await fireEvent.click(await view.findByRole('button', { name: /Verify this identity/ }));
			await waitFor(() => expect(resolveCollision).toHaveBeenCalledOnce());
			view.unmount();
			if (outcome === 'success') req.resolve({ resolved: true, remaining_open: 0 });
			else req.reject(new Error('Old failure'));
			await waitFor(() => expect(finish).toHaveBeenCalledOnce());
			expect(listCollisions).toHaveBeenCalledOnce();
			expect(onResolved).not.toHaveBeenCalled();
		},
	);

	it('honors denied mutation start and guards queued clicks when disabled', async () => {
		searchActresses.mockResolvedValue([verifiedTarget]);
		const onMutationStart = vi.fn(() => null);
		const view = mountPanel({ onMutationStart }, { rows: [collision()] });
		await fireEvent.click(await view.findByRole('button', { name: /Verify this identity/ }));
		await fireEvent.click(view.getByRole('button', { name: 'Relink' }));
		await fireEvent.click(await view.findByRole('button', { name: /Target Verified.*#8/ }));
		await fireEvent.click(view.getByRole('button', { name: 'Confirm relink' }));
		expect(onMutationStart).toHaveBeenCalledTimes(2);
		expect(resolveCollision).not.toHaveBeenCalled();

		onMutationStart.mockClear();
		await view.rerender({ disabled: true });
		expect(
			(view.getByRole('button', { name: 'Confirm relink' }) as HTMLButtonElement).disabled,
		).toBe(true);
		for (const name of [/Verify this identity/, 'Confirm relink']) {
			const button = view.getByRole('button', { name }) as HTMLButtonElement;
			button.disabled = false;
			await fireEvent.click(button);
		}
		expect(onMutationStart).not.toHaveBeenCalled();
		expect(resolveCollision).not.toHaveBeenCalled();
	});
});

describe('CollisionPanel credit-guidance freshness and guarded client load', () => {
	it('shows empty guidance only after fresh lookup and hides cached/stale rows on failure', async () => {
		const pending = deferred<{ collisions: CreditCollision[] }>();
		listCollisions.mockReturnValue(pending.promise);
		const v1 = mountPanel({ showEmpty: true });
		await waitFor(() => expect(listCollisions).toHaveBeenCalledWith('movie-1'));
		expect(v1.queryByRole('status')).toBeNull();
		pending.resolve({ collisions: [] });
		await waitFor(() => expect(v1.getByRole('status').textContent).toMatch(/no open/i));
		v1.unmount();

		const cached = collision({
			field: 'credited_name',
			reported_value: 'Cached reported',
			allowed_resolutions: ['keep_identity', 'reassign'],
		});
		const failReq = deferred<{ collisions: CreditCollision[] }>();
		listCollisions.mockReturnValueOnce(failReq.promise);
		const v2 = mountPanel({ showEmpty: true }, { cached: [cached] });
		await waitFor(() => expect(listCollisions).toHaveBeenCalledTimes(2));
		expect(v2.queryByText('Cached reported')).toBeNull();
		expect(v2.queryByRole('button', { name: /Keep catalog|Relink/ })).toBeNull();
		failReq.reject(new Error('Latest status check failed'));
		await v2.findByText('Latest status check failed');
		expect(v2.client.getQueryData(['collisions', 'movie-1'])).toEqual({ collisions: [cached] });
		expect(v2.queryByRole('status')).toBeNull();

		const fresh = collision({
			id: 2,
			credit_id: 2,
			field: 'credited_name',
			reported_value: 'Fresh reported',
			allowed_resolutions: ['keep_identity'],
		});
		const retryReq = deferred<{ collisions: CreditCollision[] }>();
		listCollisions.mockReturnValueOnce(retryReq.promise);
		await fireEvent.click(v2.getByRole('button', { name: 'Retry' }));
		expect(v2.queryByRole('button', { name: 'Keep catalog' })).toBeNull();
		retryReq.resolve({ collisions: [fresh] });
		await v2.findByText('Fresh reported');
		expect(v2.queryByText('Cached reported')).toBeNull();
		resolveCollision.mockReturnValue(new Promise(() => {}));
		await fireEvent.click(v2.getByRole('button', { name: 'Keep catalog' }));
		await waitFor(() =>
			expect(resolveCollision).toHaveBeenCalledWith(2, {
				resolution: 'keep_identity',
				target_actress_id: undefined,
			}),
		);
	});

	it('blocks stale controls and discards relink draft after background refresh failure', async () => {
		const row = collision({
			field: 'credited_name',
			allowed_resolutions: ['keep_identity', 'reassign'],
		});
		listCollisions.mockResolvedValue({ collisions: [row] });
		searchActresses.mockResolvedValue([verifiedTarget]);
		const view = mountPanel({ showEmpty: true });
		const staleKeep = await view.findByRole('button', { name: 'Keep catalog' });
		await fireEvent.click(view.getByRole('button', { name: 'Relink' }));
		await fireEvent.click(await view.findByRole('button', { name: /Target.*#8/ }));
		expect(
			(view.getByRole('button', { name: 'Confirm relink' }) as HTMLButtonElement).disabled,
		).toBe(false);

		listCollisions.mockRejectedValue(new Error('Background error'));
		await view.client.refetchQueries({ queryKey: ['collisions', 'movie-1'] });
		await view.findByText('Background error');
		expect(view.queryByRole('dialog')).toBeNull();
		await fireEvent.click(staleKeep);
		expect(resolveCollision).not.toHaveBeenCalled();

		listCollisions.mockResolvedValue({ collisions: [row] });
		await fireEvent.click(view.getByRole('button', { name: 'Retry' }));
		await view.findByRole('button', { name: 'Relink' });
		await fireEvent.click(view.getByRole('button', { name: 'Relink' }));
		expect(
			(view.getByRole('button', { name: 'Confirm relink' }) as HTMLButtonElement).disabled,
		).toBe(true);
	});

	it('ActressClient.listCollisions resolves concurrent calls independently', async () => {
		const firstResp = deferred<Response>();
		const ok = (body: unknown) =>
			new Response(JSON.stringify(body), {
				status: 200,
				headers: { 'Content-Type': 'application/json' },
			});
		const fetchMock = vi
			.fn()
			.mockImplementation(() =>
				fetchMock.mock.calls.length === 1
					? firstResp.promise
					: Promise.resolve(ok({ collisions: [collision({ id: 2, movie_content_id: 'b' })] })),
			);
		vi.stubGlobal('fetch', fetchMock);
		ActressClient.setSessionID(null);
		const client = new ActressClient('http://api.test');
		const first = client.listCollisions('a');
		const second = client.listCollisions('b');
		firstResp.resolve(ok({ collisions: [collision({ id: 1, movie_content_id: 'a' })] }));
		const [, secondResult] = await Promise.all([first, second]);
		expect(secondResult.collisions[0].movie_content_id).toBe('b');
	});
});
