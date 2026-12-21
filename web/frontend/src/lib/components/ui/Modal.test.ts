import { beforeAll, describe, expect, it, vi } from 'vitest';
import { fireEvent, render } from '@testing-library/svelte';
import { createRawSnippet } from 'svelte';
import Modal from './Modal.svelte';

beforeAll(() => {
	if (!Element.prototype.animate) {
		Element.prototype.animate = () =>
			({
				finished: Promise.resolve(),
				cancel: () => {},
				finish: () => {},
				play: () => {},
				pause: () => {},
				onfinish: null,
				oncancel: null,
			}) as unknown as Animation;
	}
});

function textSnippet(text: string) {
	return createRawSnippet(() => ({
		render: () => `<button type="button">${text}</button>`,
	}));
}

describe('Modal stacked Escape handling', () => {
	it('closes only the topmost modal when an alertdialog opens over a dialog', async () => {
		const onCloseConfirm = vi.fn();
		const onCloseParent = vi.fn();

		const parent = render(Modal, {
			props: {
				show: true,
				role: 'dialog',
				closeOnEscape: true,
				onClose: onCloseParent,
				children: textSnippet('parent'),
			},
		});

		const confirm = render(Modal, {
			props: {
				show: true,
				role: 'alertdialog',
				closeOnEscape: true,
				onClose: onCloseConfirm,
				children: textSnippet('confirm'),
			},
		});

		const confirmButton = confirm.getByRole('button', { name: 'confirm' });
		await fireEvent.keyDown(confirmButton, { key: 'Escape' });

		expect(onCloseConfirm).toHaveBeenCalledTimes(1);
		expect(onCloseParent).not.toHaveBeenCalled();

		confirm.unmount();

		await fireEvent.keyDown(parent.getByRole('button', { name: 'parent' }), { key: 'Escape' });
		expect(onCloseParent).toHaveBeenCalledTimes(1);
	});

	it('closes only the topmost modal even when the alertdialog listener mounted earlier', async () => {
		const onCloseConfirm = vi.fn();
		const onCloseParent = vi.fn();

		const confirm = render(Modal, {
			props: {
				show: false,
				role: 'alertdialog',
				closeOnEscape: true,
				onClose: onCloseConfirm,
				children: textSnippet('confirm-early'),
			},
		});

		const parent = render(Modal, {
			props: {
				show: true,
				role: 'dialog',
				closeOnEscape: true,
				onClose: onCloseParent,
				children: textSnippet('parent-late'),
			},
		});

		await confirm.rerender({ show: true });

		await fireEvent.keyDown(confirm.getByRole('button', { name: 'confirm-early' }), {
			key: 'Escape',
		});
		expect(onCloseConfirm).toHaveBeenCalledTimes(1);
		expect(onCloseParent).not.toHaveBeenCalled();

		await confirm.rerender({ show: false });

		await fireEvent.keyDown(parent.getByRole('button', { name: 'parent-late' }), { key: 'Escape' });
		expect(onCloseParent).toHaveBeenCalledTimes(1);
	});
});
