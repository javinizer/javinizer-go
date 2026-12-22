import { cleanup, fireEvent, render, waitFor } from '@testing-library/svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { apiClient } from '$lib/api/client';
import { ApiError } from '$lib/api/clients/common';
import type { ActressNameOverride, CastNameProvenance } from '$lib/api/types';
import { deferred } from '$lib/test-fixtures';
import SourceNameCorrectionModal from './SourceNameCorrectionModal.svelte';

const { invalidateQueries } = vi.hoisted(() => ({
	invalidateQueries: vi.fn().mockResolvedValue(undefined),
}));
vi.mock('$lib/query/client', () => ({ getQueryClient: () => ({ invalidateQueries }) }));

const provenance: CastNameProvenance = {
	source: 'javlibrary',
	source_id: 'ab123',
	display_name: 'Lee Mary Jane',
	state: 'unknown_order',
};
const rule: ActressNameOverride = {
	source_name: provenance.display_name,
	first_name: 'Mary Jane',
	last_name: 'Lee',
};
type View = ReturnType<typeof render<typeof SourceNameCorrectionModal>>;
const given = (v: View) => v.getByLabelText('Given name') as HTMLInputElement;
const family = (v: View) => v.getByLabelText('Family name') as HTMLInputElement;
const consent = (v: View) => v.getByRole('checkbox') as HTMLInputElement;
const saveBtn = (v: View) =>
	v.getByRole('button', { name: 'Save for future scrapes' }) as HTMLButtonElement;

async function mount(existing: ActressNameOverride | null = null, source = provenance) {
	const get = vi
		.spyOn(apiClient.scrapers, 'getNameOverride')
		.mockReset()
		.mockResolvedValue({ rule: existing });
	const save = vi
		.spyOn(apiClient.scrapers, 'saveNameOverride')
		.mockReset()
		.mockResolvedValue({ rule });
	const onClose = vi.fn();
	const view = render(SourceNameCorrectionModal, { provenance: source, onClose });
	await waitFor(() => expect(given(view).disabled).toBe(false));
	return { view, get, save, onClose };
}
async function fill(view: View, first = 'Mary Jane', last = 'Lee') {
	await fireEvent.input(given(view), { target: { value: first } });
	await fireEvent.input(family(view), { target: { value: last } });
	await fireEvent.click(consent(view));
}

afterEach(() => {
	cleanup();
	invalidateQueries.mockClear();
	vi.restoreAllMocks();
});

describe('source name correction dialog', () => {
	it('starts unknown names blank, requires reconstruction + consent, traps focus, swaps, cancels, and locks while saving', async () => {
		const { view, save, onClose } = await mount();
		expect([given(view).value, family(view).value, saveBtn(view).disabled]).toEqual(['', '', true]);
		await fill(view, 'Mary', 'Lee');
		expect(saveBtn(view).disabled).toBe(true);
		await fireEvent.input(given(view), { target: { value: 'Mary Jane' } });
		expect(saveBtn(view).disabled).toBe(true);
		await fireEvent.click(consent(view));
		expect(saveBtn(view).disabled).toBe(false);
		await fireEvent.click(saveBtn(view));
		await view.findByText('Saved for future scrapes.');
		expect(save).toHaveBeenCalledExactlyOnceWith('ab123', { ...rule, expected_rule: null });
		expect(view.getByText(/current movie and historical credits are unchanged/)).toBeTruthy();
		expect(invalidateQueries).toHaveBeenCalledExactlyOnceWith({ queryKey: ['config'] });
		const outside = document.createElement('button');
		document.body.append(outside);
		outside.focus();
		await fireEvent.keyDown(window, { key: 'Tab' });
		expect(document.activeElement).toBe(view.getByRole('button', { name: 'Done' }));
		outside.remove();
		view.unmount();

		const swap = await mount(rule);
		await fireEvent.click(consent(swap.view));
		await fireEvent.click(swap.view.getByRole('button', { name: 'Swap names' }));
		expect([given(swap.view).value, family(swap.view).value, consent(swap.view).checked]).toEqual([
			'Lee',
			'Mary Jane',
			false,
		]);
		await fireEvent.click(consent(swap.view));
		await fireEvent.click(saveBtn(swap.view));
		await swap.view.findByText('Saved for future scrapes.');
		expect(swap.save).toHaveBeenCalledWith('ab123', {
			...rule,
			first_name: 'Lee',
			last_name: 'Mary Jane',
			expected_rule: rule,
		});
		swap.view.unmount();

		const cancel = await mount();
		await fill(cancel.view);
		await fireEvent.click(cancel.view.getByRole('button', { name: 'Cancel' }));
		await fireEvent.keyDown(window, { key: 'Escape' });
		expect(cancel.onClose).toHaveBeenCalledTimes(2);
		expect(cancel.save).not.toHaveBeenCalled();
		cancel.view.unmount();

		const dup = await mount();
		const pending = deferred<{ rule: ActressNameOverride }>();
		dup.save.mockReturnValue(pending.promise);
		await fill(dup.view);
		const form = given(dup.view).closest('form')!;
		await Promise.all([fireEvent.submit(form), fireEvent.submit(form)]);
		expect(dup.save).toHaveBeenCalledOnce();
		expect((dup.view.getByRole('button', { name: 'Cancel' }) as HTMLButtonElement).disabled).toBe(
			true,
		);
		await fireEvent.keyDown(window, { key: 'Escape' });
		expect(dup.onClose).not.toHaveBeenCalled();
		pending.resolve({ rule });
		await dup.view.findByText('Saved for future scrapes.');
		void onClose;
	});

	it.each([
		[
			'stale conflict',
			new ApiError('stale', undefined, undefined, 409),
			'changed while you were editing',
			true,
			true,
		],
		[
			'uncertain network save',
			new TypeError('network unavailable'),
			'Could not confirm the save',
			true,
			false,
		],
		[
			'rollback failure',
			new ApiError('rollback failed', 'NAME_OVERRIDE_ROLLBACK_FAILED', undefined, 500),
			'Configuration could not be restored',
			false,
			false,
		],
	])('handles %s on save', async (_name, error, text, canReload, resubmit) => {
		const { view, save, get, onClose } = await mount();
		save.mockRejectedValueOnce(error);
		await fill(view);
		await fireEvent.click(saveBtn(view));
		expect((await view.findByRole('alert')).textContent).toContain(text);
		expect(save).toHaveBeenCalledOnce();
		expect(saveBtn(view).disabled).toBe(true);
		expect(given(view).value).toBe('Mary Jane');
		if (!canReload) {
			expect(view.queryByRole('button', { name: 'Reload saved correction' })).toBeNull();
			expect(invalidateQueries).not.toHaveBeenCalled();
			await fireEvent.click(view.getByRole('button', { name: 'Cancel' }));
			expect(onClose).toHaveBeenCalledOnce();
			return;
		}
		get.mockResolvedValueOnce({ rule });
		await fireEvent.click(view.getByRole('button', { name: 'Reload saved correction' }));
		await waitFor(() => expect(given(view).disabled).toBe(false));
		expect(consent(view).checked).toBe(false);
		if (resubmit) {
			await fireEvent.click(consent(view));
			await fireEvent.click(saveBtn(view));
			await view.findByText('Saved for future scrapes.');
			expect(save).toHaveBeenLastCalledWith('ab123', { ...rule, expected_rule: rule });
		} else {
			expect(invalidateQueries).not.toHaveBeenCalled();
			expect(get).toHaveBeenCalledTimes(2);
			expect(save).toHaveBeenCalledOnce();
		}
	});

	it('handles mismatched labels, whitespace-only changes, entity-like spelling, read errors, and unmount abort', async () => {
		const old = { source_name: 'Former Name', first_name: 'Name', last_name: 'Former' };
		const v1 = await mount(old);
		expect(v1.view.getByText(/saved correction is for a different source label/)).toBeTruthy();
		expect(given(v1.view).value).toBe('');
		await fill(v1.view);
		await fireEvent.click(saveBtn(v1.view));
		await v1.view.findByText('Saved for future scrapes.');
		expect(v1.save).toHaveBeenCalledWith('ab123', { ...rule, expected_rule: old });
		v1.view.unmount();

		const prior = { ...rule, source_name: ' Lee\u0085Mary  Jane ' };
		const v2 = await mount(prior);
		expect(v2.view.queryByText(/saved correction is for a different source label/)).toBeNull();
		expect(given(v2.view).value).toBe('Mary Jane');
		await fireEvent.click(consent(v2.view));
		await fireEvent.click(saveBtn(v2.view));
		await v2.view.findByText('Saved for future scrapes.');
		expect(v2.save).toHaveBeenCalledWith('ab123', { ...rule, expected_rule: prior });
		v2.view.unmount();

		const v3 = await mount(null, { ...provenance, display_name: 'Lee &amp; Jane' });
		expect(v3.view.getByText('Lee &amp; Jane')).toBeTruthy();
		expect(v3.view.queryByText('Lee & Jane')).toBeNull();
		await fill(v3.view, '&amp; Jane', 'Lee');
		await fireEvent.click(saveBtn(v3.view));
		await v3.view.findByText('Saved for future scrapes.');
		expect(v3.save).toHaveBeenCalledWith('ab123', {
			source_name: 'Lee &amp; Jane',
			first_name: '&amp; Jane',
			last_name: 'Lee',
			expected_rule: null,
		});
		v3.view.unmount();

		const getErr = vi
			.spyOn(apiClient.scrapers, 'getNameOverride')
			.mockReset()
			.mockRejectedValueOnce(new Error('offline'))
			.mockResolvedValue({ rule: null });
		const saveErr = vi.spyOn(apiClient.scrapers, 'saveNameOverride').mockReset();
		const v4 = render(SourceNameCorrectionModal, { provenance, onClose: vi.fn() });
		await v4.findByRole('alert');
		expect(saveBtn(v4).disabled).toBe(true);
		await fireEvent.click(v4.getByRole('button', { name: 'Reload saved correction' }));
		await waitFor(() => expect(given(v4).disabled).toBe(false));
		expect(getErr).toHaveBeenCalledTimes(2);
		expect(saveErr).not.toHaveBeenCalled();
		v4.unmount();

		getErr
			.mockReset()
			.mockRejectedValue(
				new ApiError('unavailable', 'NAME_OVERRIDE_CONFIG_UNAVAILABLE', undefined, 503),
			);
		const onClose = vi.fn();
		const v5 = render(SourceNameCorrectionModal, { provenance, onClose });
		expect((await v5.findByRole('alert')).textContent).toContain(
			'saved configuration is unavailable or out of sync',
		);
		expect(v5.queryByRole('button', { name: 'Reload saved correction' })).toBeNull();
		expect(saveBtn(v5).disabled).toBe(true);
		await fireEvent.click(v5.getByRole('button', { name: 'Cancel' }));
		expect(onClose).toHaveBeenCalledOnce();
		v5.unmount();

		const pending = deferred<{ rule: ActressNameOverride | null }>();
		getErr.mockReset().mockReturnValue(pending.promise);
		const v6 = render(SourceNameCorrectionModal, { provenance, onClose: vi.fn() });
		await waitFor(() => expect(getErr).toHaveBeenCalledOnce());
		const signal = getErr.mock.calls[0][1]?.signal;
		v6.unmount();
		expect(signal?.aborted).toBe(true);
		pending.resolve({ rule });
		await Promise.resolve();
		expect(document.querySelector('[aria-labelledby="name-correction-title"]')).toBeNull();
	});
});
