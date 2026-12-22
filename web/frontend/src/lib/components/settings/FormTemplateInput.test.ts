import { describe, it, expect, vi } from 'vitest';
import { render, fireEvent, waitFor } from '@testing-library/svelte';
import type { ComponentProps } from 'svelte';
import FormTemplateInput from './FormTemplateInput.svelte';

type Props = ComponentProps<typeof FormTemplateInput>;
const makeProps = (overrides: Partial<Props> = {}): Props => ({
	label: 'Folder Naming Template',
	value: '',
	onchange: vi.fn(),
	showTagList: true,
	layout: 'stacked',
	...overrides,
});
const buttonByText = (container: HTMLElement, text: string) => {
	const btn = Array.from(container.querySelectorAll('button')).find(
		(b) => b.textContent?.trim() === text,
	);
	if (!btn) throw new Error(`button with text "${text}" not found`);
	return btn as HTMLButtonElement;
};
const openTags = async (container: HTMLElement) => {
	await fireEvent.click(buttonByText(container, 'Show available tags'));
};

describe('FormTemplateInput', () => {
	it('renders label/value and hides tag picker when showTagList=false', () => {
		const v1 = render(FormTemplateInput, { props: makeProps({ value: '<ID>' }) });
		expect(v1.container.textContent).toContain('Folder Naming Template');
		expect((v1.container.querySelector('input') as HTMLInputElement).value).toBe('<ID>');
		v1.unmount();

		const v2 = render(FormTemplateInput, { props: makeProps({ showTagList: false }) });
		expect(v2.container.textContent).not.toContain('Show available tags');
	});

	it.each([
		['empty value', '', false, '<RELEASEDATE>'],
		['focused end of existing value', 'IPX-123', true, 'IPX-123<RELEASEDATE>'],
		['unfocused existing value appends', '<ID> - <TITLE>', false, '<ID> - <TITLE><RELEASEDATE>'],
	])('inserts tag into %s', async (_name, value, focusEnd, want) => {
		const onchange = vi.fn();
		const { container } = render(FormTemplateInput, { props: makeProps({ value, onchange }) });
		const input = container.querySelector('input') as HTMLInputElement;
		if (focusEnd) {
			input.focus();
			input.setSelectionRange(input.value.length, input.value.length);
		}
		await openTags(container);
		await waitFor(() => expect(buttonByText(container, '<RELEASEDATE>')).toBeTruthy());
		await fireEvent.click(buttonByText(container, '<RELEASEDATE>'));
		expect(onchange).toHaveBeenCalledWith(want);
		expect(input.value).toBe(want);
	});

	it('renders default tags without <INDEX>/<PART>, custom tags, and non-clickable code chips', async () => {
		const v1 = render(FormTemplateInput, { props: makeProps({ value: '' }) });
		await openTags(v1.container);
		await waitFor(() => expect(v1.container.querySelector('button.font-mono')).toBeTruthy());
		const chips = Array.from(v1.container.querySelectorAll('button.font-mono')).map(
			(b) => b.textContent,
		);
		for (const present of ['<RELEASEDATE>', '<RESOLUTION>', '<SET>'])
			expect(chips).toContain(present);
		for (const absent of ['<INDEX>', '<PART>', '<PARTSUFFIX>']) expect(chips).not.toContain(absent);
		v1.unmount();

		const v2 = render(FormTemplateInput, {
			props: makeProps({ value: '', tags: ['<ID>', '<INDEX>'] }),
		});
		await openTags(v2.container);
		await waitFor(() => expect(buttonByText(v2.container, '<INDEX>')).toBeTruthy());
		expect(
			Array.from(v2.container.querySelectorAll('button.font-mono')).map((b) => b.textContent),
		).toEqual(['<ID>', '<INDEX>']);
		v2.unmount();

		const onchange = vi.fn();
		const v3 = render(FormTemplateInput, {
			props: makeProps({ value: '', onchange, clickableTags: false }),
		});
		await openTags(v3.container);
		await waitFor(() => expect(v3.container.querySelector('code.font-mono')).toBeTruthy());
		expect(v3.container.querySelectorAll('button.font-mono')).toHaveLength(0);
		await fireEvent.click(v3.container.querySelector('code.font-mono')!);
		expect(onchange).not.toHaveBeenCalled();
	});
});
