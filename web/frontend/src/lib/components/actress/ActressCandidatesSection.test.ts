import { cleanup, fireEvent, render, waitFor, within } from '@testing-library/svelte';
import { createTestQueryClient } from '$lib/test-setup';
import { deferred } from '$lib/test-fixtures';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import QueryClientWrapper from '$lib/components/QueryClientWrapper.svelte';
import type { Actress } from '$lib/api/types';
import ActressCandidatesSection from './ActressCandidatesSection.svelte';

vi.mock('$lib/api/client', () => ({
	apiClient: {
		listCandidates: vi.fn(),
		promoteCandidate: vi.fn(),
		dismissCandidate: vi.fn(),
		restoreCandidate: vi.fn(),
	},
}));

const { apiClient } = await import('$lib/api/client');
const listCandidates = vi.mocked(apiClient.listCandidates);
const promoteCandidate = vi.mocked(apiClient.promoteCandidate);
const dismissCandidate = vi.mocked(apiClient.dismissCandidate);
const restoreCandidate = vi.mocked(apiClient.restoreCandidate);

const candidate = (id: number, values: Partial<Actress> = {}): Actress => ({
	id,
	verified: false,
	...values,
});

function renderSection(
	candidates: Actress[],
	total = candidates.length,
	props: Record<string, unknown> = {},
) {
	listCandidates.mockResolvedValue({ candidates, total });
	const client = createTestQueryClient({
		defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
	});
	const view = render(ActressCandidatesSection, props, {
		wrapper: QueryClientWrapper,
		wrapperProps: { client },
	});
	return { ...view, client };
}

type View = ReturnType<typeof renderSection>;
const group = (view: View, id = 1) =>
	view.getByRole('group', { name: new RegExp(`candidate #${id}`, 'i') });
const findGroup = (view: View, id = 1) =>
	view.findByRole('group', { name: new RegExp(`candidate #${id}`, 'i') });
const setField = (el: HTMLElement, label: string, value: string) =>
	fireEvent.input(within(el).getByLabelText(label), { target: { value } });
const fieldVal = (el: HTMLElement, label: string) =>
	(within(el).getByLabelText(label) as HTMLInputElement).value;

async function openCandidates(view: View, id = 1) {
	await fireEvent.click(view.getByRole('button', { name: /Candidate identities/i }));
	await findGroup(view, id);
}

afterEach(cleanup);
beforeEach(() => {
	vi.clearAllMocks();
	Object.defineProperty(Element.prototype, 'animate', {
		configurable: true,
		value: () => ({ cancel: vi.fn(), finished: Promise.resolve(), onfinish: null }),
	});
});

describe('ActressCandidatesSection', () => {
	it('promotes ID-only, existing, and cleared-optional candidates, notifies parent, and skips invalid IDs', async () => {
		const onPromoted = vi.fn();
		const v1 = renderSection([candidate(1)], 1, { onPromoted });
		promoteCandidate.mockResolvedValue(
			candidate(1, { first_name: 'Yui', japanese_name: '結衣', verified: true }),
		);
		await openCandidates(v1);
		const g1 = group(v1);
		await setField(g1, 'First Name', 'Yui');
		await setField(g1, 'Japanese Name', '結衣');
		await setField(g1, 'Last Name', 'Hatano');
		await setField(g1, 'Thumbnail URL', 'https://example.test/yui.jpg');
		listCandidates.mockResolvedValue({ candidates: [], total: 0 });
		await fireEvent.click(v1.getByRole('button', { name: /Promote/i }));
		await waitFor(() =>
			expect(promoteCandidate).toHaveBeenCalledWith(1, {
				first_name: 'Yui',
				last_name: 'Hatano',
				japanese_name: '結衣',
				thumb_url: 'https://example.test/yui.jpg',
			}),
		);
		expect(onPromoted).toHaveBeenCalledWith(expect.objectContaining({ id: 1, verified: true }));
		await waitFor(() => expect(v1.queryByRole('group', { name: /candidate #1/i })).toBeNull());
		v1.unmount();

		const existing = candidate(1, {
			first_name: 'Yui',
			last_name: 'Hatano',
			japanese_name: '波多野結衣',
			thumb_url: 'https://example.test/thumb.jpg',
		});
		const v2 = renderSection([existing]);
		promoteCandidate.mockResolvedValue({ ...existing, verified: true });
		await openCandidates(v2);
		await fireEvent.click(v2.getByRole('button', { name: /Promote/i }));
		await waitFor(() =>
			expect(promoteCandidate).toHaveBeenLastCalledWith(1, {
				first_name: 'Yui',
				last_name: 'Hatano',
				japanese_name: '波多野結衣',
				thumb_url: 'https://example.test/thumb.jpg',
			}),
		);
		v2.unmount();

		const v3 = renderSection([existing]);
		promoteCandidate.mockResolvedValue(candidate(1, { first_name: 'Yui', verified: true }));
		await openCandidates(v3);
		for (const label of ['Last Name', 'Japanese Name', 'Thumbnail URL']) {
			await setField(group(v3), label, '');
		}
		listCandidates.mockResolvedValue({ candidates: [], total: 0 });
		await fireEvent.click(v3.getByRole('button', { name: /Promote/i }));
		await waitFor(() =>
			expect(promoteCandidate).toHaveBeenLastCalledWith(1, {
				first_name: 'Yui',
				last_name: '',
				japanese_name: '',
				thumb_url: '',
			}),
		);
		v3.unmount();

		promoteCandidate.mockClear();
		const v4 = renderSection([
			candidate(0),
			{ verified: false },
			candidate(7, { first_name: 'Valid' }),
		]);
		await openCandidates(v4, 7);
		expect(v4.getAllByRole('group')).toHaveLength(1);
		expect(v4.queryByRole('group', { name: /candidate #0/i })).toBeNull();
		expect(promoteCandidate).not.toHaveBeenCalled();
	});

	it('validates whitespace names and malformed thumbnail URLs with accessible field errors and button labels', async () => {
		const v1 = renderSection([candidate(1)]);
		await openCandidates(v1);
		const g1 = group(v1);
		await setField(g1, 'First Name', '   ');
		await setField(g1, 'Japanese Name', '\t');
		await fireEvent.click(v1.getByRole('button', { name: /Promote/i }));
		const nameErr = within(g1).getByRole('alert');
		expect(nameErr.textContent).toContain('Either First Name or Japanese Name is required');
		expect(within(g1).getByLabelText('First Name').getAttribute('aria-invalid')).toBe('true');
		expect(within(g1).getByLabelText('First Name').getAttribute('aria-describedby')).toBe(
			nameErr.id,
		);
		expect(within(g1).getByLabelText('Japanese Name').getAttribute('aria-describedby')).toBe(
			nameErr.id,
		);

		await setField(g1, 'First Name', 'Valid');
		for (const bad of ['not a url', 'ftp://example.test/image.jpg']) {
			await setField(g1, 'Thumbnail URL', bad);
			await fireEvent.click(v1.getByRole('button', { name: /Promote/i }));
			const urlErr = within(g1).getByRole('alert');
			expect(urlErr.textContent).toContain('valid HTTP or HTTPS URL');
			expect(within(g1).getByLabelText('Thumbnail URL').getAttribute('aria-invalid')).toBe('true');
			expect(within(g1).getByLabelText('Thumbnail URL').getAttribute('aria-describedby')).toBe(
				urlErr.id,
			);
		}
		expect(promoteCandidate).not.toHaveBeenCalled();
		v1.unmount();

		const v2 = renderSection([
			candidate(1, { japanese_name: '結衣' }),
			candidate(2, { first_name: 'Yui', last_name: 'Hatano' }),
			candidate(3),
		]);
		await openCandidates(v2);
		for (const name of ['Promote 結衣', 'Promote Hatano Yui', 'Promote #3']) {
			expect(v2.getByRole('button', { name })).toBeTruthy();
		}
		await setField(group(v2, 3), 'Japanese Name', 'みなみ');
		expect(v2.getByRole('button', { name: 'Promote みなみ' })).toBeTruthy();
	});

	it('isolates drafts across refreshes, cleared fields, pending refetch, and page revisits', async () => {
		const v1 = renderSection([
			candidate(1, { first_name: 'One', last_name: 'Wrong' }),
			candidate(2, { japanese_name: '二' }),
		]);
		await openCandidates(v1);
		await setField(group(v1, 1), 'First Name', 'Edited One');
		await setField(group(v1, 1), 'Last Name', '');

		const refetchGate = deferred<{ candidates: Actress[]; total: number }>();
		listCandidates.mockReturnValueOnce(refetchGate.promise);
		const callsBefore = listCandidates.mock.calls.length;
		const refetch = v1.client.invalidateQueries({ queryKey: ['actress-candidates'] });
		await waitFor(() => expect(listCandidates.mock.calls.length).toBeGreaterThan(callsBefore));
		expect(fieldVal(group(v1, 1), 'First Name')).toBe('Edited One');

		refetchGate.resolve({
			candidates: [
				candidate(1, { first_name: 'Server One', last_name: 'Wrong' }),
				candidate(2, { japanese_name: 'Server Two' }),
			],
			total: 2,
		});
		await refetch;
		await waitFor(() => {
			expect(fieldVal(group(v1, 1), 'First Name')).toBe('Edited One');
			expect(fieldVal(group(v1, 1), 'Last Name')).toBe('');
			expect(fieldVal(group(v1, 2), 'Japanese Name')).toBe('Server Two');
		});
		await setField(group(v1, 2), 'Japanese Name', 'Edited Two');
		expect(fieldVal(group(v1, 1), 'First Name')).toBe('Edited One');
		v1.unmount();

		const v2 = renderSection(
			[candidate(1, { first_name: 'One', last_name: 'Original Last' })],
			101,
		);
		await openCandidates(v2);
		await setField(group(v2, 1), 'First Name', 'Edited One');
		listCandidates.mockResolvedValue({
			candidates: [candidate(2, { first_name: 'Two' })],
			total: 101,
		});
		await fireEvent.click(v2.getByRole('button', { name: 'Next' }));
		await findGroup(v2, 2);
		listCandidates.mockResolvedValue({
			candidates: [candidate(1, { first_name: 'Server One', last_name: 'Server Last' })],
			total: 101,
		});
		await fireEvent.click(v2.getByRole('button', { name: 'Prev' }));
		const revisited = await findGroup(v2, 1);
		await waitFor(() => {
			expect(fieldVal(revisited, 'First Name')).toBe('Edited One');
			expect(fieldVal(revisited, 'Last Name')).toBe('Server Last');
		});
	});

	it('locks UI during promotion, updates only originating cache, and scopes/clears server errors', async () => {
		const promo = deferred<Actress>();
		promoteCandidate.mockReturnValueOnce(promo.promise);
		const v1 = renderSection([candidate(1, { first_name: 'One' })], 101);
		await openCandidates(v1);
		v1.client.setQueryData(['actress-candidates', false, 100], {
			candidates: [candidate(2, { first_name: 'Two' })],
			total: 101,
		});
		await fireEvent.click(v1.getByRole('button', { name: /Promote/i }));
		await waitFor(() => {
			expect(promoteCandidate).toHaveBeenCalled();
			expect(within(group(v1)).getByLabelText('First Name').matches(':disabled')).toBe(true);
			expect(
				v1.getByRole('button', { name: /Candidate identities/i }).hasAttribute('disabled'),
			).toBe(true);
			expect(v1.getByRole('button', { name: 'Next' }).hasAttribute('disabled')).toBe(true);
			expect(group(v1).getAttribute('aria-busy')).toBe('true');
			expect(within(group(v1)).getByRole('status').textContent).toContain('Promoting');
		});
		listCandidates.mockResolvedValue({ candidates: [], total: 99 });
		promo.resolve(candidate(1, { first_name: 'One', verified: true }));
		await waitFor(() =>
			expect(v1.client.getQueryData(['actress-candidates', false, 0])).toEqual({
				candidates: [],
				total: 99,
			}),
		);
		expect(v1.client.getQueryData(['actress-candidates', false, 100])).toEqual({
			candidates: [candidate(2, { first_name: 'Two' })],
			total: 101,
		});
		v1.unmount();

		const v2 = renderSection(
			[candidate(1, { first_name: 'One' }), candidate(2, { first_name: 'Two' })],
			101,
		);
		await openCandidates(v2);
		const row1 = () => group(v2, 1).closest('li') as HTMLLIElement;
		await setField(group(v2, 1), 'First Name', 'Edited');
		promoteCandidate.mockRejectedValueOnce(new Error('candidate one conflict'));
		await fireEvent.click(within(row1()).getByRole('button', { name: /Promote/i }));
		expect((await within(group(v2, 1)).findByRole('alert')).textContent).toContain(
			'candidate one conflict',
		);
		expect(fieldVal(group(v2, 1), 'First Name')).toBe('Edited');
		expect(within(group(v2, 2)).queryByRole('alert')).toBeNull();

		await setField(group(v2, 1), 'Last Name', 'Changed');
		expect(within(group(v2, 1)).queryByText('candidate one conflict')).toBeNull();

		promoteCandidate.mockRejectedValueOnce(new Error('retry conflict'));
		await fireEvent.click(within(row1()).getByRole('button', { name: /Promote/i }));
		await within(group(v2, 1)).findByText('retry conflict');
		await fireEvent.click(v2.getByRole('button', { name: /Candidate identities/i }));
		await fireEvent.click(v2.getByRole('button', { name: /Candidate identities/i }));
		await findGroup(v2, 1);
		expect(v2.queryByText('retry conflict')).toBeNull();

		promoteCandidate.mockRejectedValueOnce(new Error('page-scoped conflict'));
		await fireEvent.click(within(row1()).getByRole('button', { name: /Promote/i }));
		await within(row1()).findByText('page-scoped conflict');
		listCandidates.mockResolvedValue({
			candidates: [candidate(3, { first_name: 'Three' })],
			total: 101,
		});
		await fireEvent.click(v2.getByRole('button', { name: 'Next' }));
		await findGroup(v2, 3);
		listCandidates.mockResolvedValue({
			candidates: [candidate(1, { first_name: 'One' })],
			total: 101,
		});
		await fireEvent.click(v2.getByRole('button', { name: 'Prev' }));
		expect(within(await findGroup(v2, 1)).queryByText('page-scoped conflict')).toBeNull();
	});

	it('handles dismiss/restore lifecycle, locking, failure retry, pagination pullback, and distinct filter caches', async () => {
		const actor = candidate(1);
		let dismissed = false;
		const v1 = renderSection([actor]);
		listCandidates.mockImplementation(async (_limit, _offset, filter) => ({
			candidates: Boolean(filter) === dismissed ? [actor] : [],
			total: Boolean(filter) === dismissed ? 1 : 0,
		}));
		dismissCandidate.mockImplementation(async () => {
			dismissed = true;
		});
		restoreCandidate.mockImplementation(async () => {
			dismissed = false;
		});
		await openCandidates(v1);
		await setField(group(v1), 'Thumbnail URL', 'invalid unsaved edit');
		await fireEvent.click(v1.getByRole('button', { name: 'Dismiss #1' }));
		await waitFor(() => expect(dismissCandidate).toHaveBeenCalledWith(1));
		await v1.findByText('No pending candidates.');
		await fireEvent.click(v1.getByRole('button', { name: 'Dismissed' }));
		expect(
			within(await findGroup(v1))
				.getByLabelText('Thumbnail URL')
				.matches(':disabled'),
		).toBe(true);
		expect(v1.queryByRole('button', { name: /Promote/i })).toBeNull();
		expect(listCandidates).toHaveBeenCalledWith(100, 0, true);
		restoreCandidate.mockRejectedValueOnce(new Error('restore failed'));
		await fireEvent.click(v1.getByRole('button', { name: 'Restore #1' }));
		expect((await v1.findByRole('alert')).textContent).toContain('restore failed');
		await fireEvent.click(v1.getByRole('button', { name: 'Restore #1' }));
		await v1.findByText('No dismissed candidates.');
		await fireEvent.click(v1.getByRole('button', { name: 'Pending' }));
		await v1.findByRole('button', { name: 'Dismiss #1' });
		expect(promoteCandidate).not.toHaveBeenCalled();
		v1.unmount();

		const pendingDismiss = deferred<void>();
		dismissCandidate.mockReset();
		dismissCandidate.mockReturnValueOnce(pendingDismiss.promise);
		const v2 = renderSection([candidate(1, { first_name: 'One' })], 101);
		await openCandidates(v2);
		await fireEvent.click(v2.getByRole('button', { name: 'Dismiss One' }));
		await waitFor(() => expect(dismissCandidate).toHaveBeenCalledTimes(1));
		for (const name of ['Dismiss One', 'Promote One', 'Dismissed', 'Next']) {
			expect(v2.getByRole('button', { name }).hasAttribute('disabled')).toBe(true);
		}
		expect(v2.getByRole('button', { name: /Candidate identities/i }).hasAttribute('disabled')).toBe(
			true,
		);
		pendingDismiss.reject(new Error('already promoted'));
		expect((await v2.findByRole('alert')).textContent).toContain('already promoted');
		await waitFor(() =>
			expect(v2.getByRole('button', { name: 'Dismiss One' }).hasAttribute('disabled')).toBe(false),
		);
		dismissCandidate.mockResolvedValue(undefined);
		listCandidates.mockResolvedValue({ candidates: [], total: 0 });
		await fireEvent.click(v2.getByRole('button', { name: 'Dismiss One' }));
		await v2.findByText('No pending candidates.');
		v2.unmount();

		dismissed = false;
		const v3 = renderSection([candidate(1, { first_name: 'One' })], 101);
		listCandidates.mockImplementation(async (_limit, offset, filter) =>
			filter
				? { candidates: [candidate(2, { first_name: 'Two' })], total: 1 }
				: {
						candidates: [candidate(offset ? 2 : 1, { first_name: offset ? 'Two' : 'One' })],
						total: dismissed ? 100 : 101,
					},
		);
		dismissCandidate.mockImplementation(async () => {
			dismissed = true;
		});
		await openCandidates(v3);
		await fireEvent.click(v3.getByRole('button', { name: 'Next' }));
		await fireEvent.click(await v3.findByRole('button', { name: 'Dismiss Two' }));
		await v3.findByRole('button', { name: 'Dismiss One' });
		await waitFor(() => expect(v3.queryByRole('button', { name: 'Next' })).toBeNull());
		const dismissedGate = deferred<{ candidates: Actress[]; total: number }>();
		listCandidates.mockImplementation(async (_limit, _offset, filter) =>
			filter
				? dismissedGate.promise
				: { candidates: [candidate(1, { first_name: 'One' })], total: 1 },
		);
		await fireEvent.click(v3.getByRole('button', { name: 'Dismissed' }));
		await waitFor(() => expect(listCandidates).toHaveBeenCalledWith(100, 0, true));
		await fireEvent.click(v3.getByRole('button', { name: 'Pending' }));
		await v3.findByRole('button', { name: 'Dismiss One' });
		dismissedGate.resolve({ candidates: [candidate(2, { first_name: 'Two' })], total: 1 });
		await waitFor(() =>
			expect(v3.client.getQueryData(['actress-candidates', true, 0])).toEqual({
				candidates: [candidate(2, { first_name: 'Two' })],
				total: 1,
			}),
		);
		expect(v3.queryByRole('button', { name: 'Restore Two' })).toBeNull();
		expect(v3.getByRole('button', { name: 'Dismiss One' })).toBeTruthy();
	});
});
