import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render } from '@testing-library/svelte';
import { apiClient } from '$lib/api/client';
import PathInput from './PathInput.svelte';

vi.mock('$lib/api/client', () => ({ apiClient: { autocompletePath: vi.fn() } }));

const folders = Array.from({ length: 63 }, (_, i) => ({
	name: `folder${i + 1}`,
	path: `/folder${i + 1}`,
	is_dir: true,
}));

beforeEach(() => {
	vi.useFakeTimers();
	vi.mocked(apiClient.autocompletePath).mockImplementation(
		async ({ path, offset = 0, limit = 25 }) => ({
			input_path: path,
			base_path: '/',
			total: folders.length,
			suggestions: folders.slice(offset, offset + limit),
		}),
	);
});

afterEach(() => {
	cleanup();
	vi.useRealTimers();
	vi.resetAllMocks();
});

it('keeps the keyboard highlight visible and selects across a page boundary', async () => {
	const { view, input } = await openSuggestions();
	const row = view.getByText('/folder24').closest('button')!;
	const list = row.parentElement!;
	Object.defineProperty(list, 'clientHeight', { value: 200 });
	Object.defineProperties(row, { offsetTop: { value: 690 }, offsetHeight: { value: 30 } });
	for (let i = 0; i < 23; i++) await fireEvent.keyDown(input, { key: 'ArrowDown' });
	expect(list.scrollTop).toBe(520);
	await fireEvent.keyDown(input, { key: 'ArrowDown' });
	await fireEvent.keyDown(input, { key: 'ArrowDown' });
	await fireEvent.keyDown(input, { key: 'Enter' });
	expect(input.value).toBe('/folder26');
});

it('honors a pending ArrowDown when the next page arrives', async () => {
	const { input } = await openSuggestions();
	let resolvePage!: (response: Awaited<ReturnType<typeof apiClient.autocompletePath>>) => void;
	vi.mocked(apiClient.autocompletePath).mockReturnValueOnce(
		new Promise((resolve) => {
			resolvePage = resolve;
		}),
	);
	for (let i = 0; i < 25; i++) await fireEvent.keyDown(input, { key: 'ArrowDown' });
	resolvePage({
		input_path: '/fol',
		base_path: '/',
		total: 63,
		suggestions: folders.slice(25, 50),
	});
	await vi.advanceTimersByTimeAsync(0);
	await fireEvent.keyDown(input, { key: 'Enter' });
	expect(input.value).toBe('/folder26');
});

it('opens above an input near the viewport bottom', async () => {
	const bounds = vi
		.spyOn(HTMLInputElement.prototype, 'getBoundingClientRect')
		.mockReturnValue(new DOMRect(30, 600, 400, 34));
	try {
		const { view } = await openSuggestions();
		const popup = view.getByText('63').closest<HTMLElement>('.ac-popover')!;
		expect(popup.style.bottom).toBe(`${window.innerHeight - 596}px`);
		expect(parseInt(popup.style.maxHeight)).toBeLessThanOrEqual(596);
	} finally {
		bounds.mockRestore();
	}
});

it.each(['input', 'blur', 'drill'])('ignores a pending page after %s', async (action) => {
	const { view, input } = await openSuggestions(action === 'drill');
	let resolvePage!: (response: Awaited<ReturnType<typeof apiClient.autocompletePath>>) => void;
	vi.mocked(apiClient.autocompletePath).mockReturnValueOnce(
		new Promise((resolve) => {
			resolvePage = resolve;
		}),
	);
	const first = view.getByText('/folder1').closest('button')!;
	const list = first.parentElement!;
	list.scrollTop = 500;
	await fireEvent.scroll(list);
	if (action === 'input') await fireEvent.input(input, { target: { value: '/new' } });
	if (action === 'blur') input.blur();
	if (action === 'drill') await fireEvent.mouseDown(first);
	resolvePage({
		input_path: '/fol',
		base_path: '/',
		total: 63,
		suggestions: folders.slice(25, 50),
	});
	await vi.advanceTimersByTimeAsync(0);
	expect(view.queryByText('/folder26')).toBeNull();
	if (action !== 'blur') expect(list.scrollTop).toBe(0);
	if (action === 'drill') expect(input.value).toBe('/folder1/');
});

async function openSuggestions(drillOnSelect = false) {
	const view = render(PathInput, { drillOnSelect, scope: 'configure', placeholder: 'Path' });
	const input = view.getByPlaceholderText('Path') as HTMLInputElement;
	input.focus();
	await fireEvent.input(input, { target: { value: '/fol' } });
	await vi.advanceTimersByTimeAsync(120);
	return { view, input };
}

it('keeps paging the selected folder after its displayed path is normalized', async () => {
	const { view } = await openSuggestions(true);
	await fireEvent.mouseDown(view.getByText('/folder1').closest('button')!);
	await view.rerender({ value: '/folder1' });
	const list = view.getByText('/folder25').closest('button')!.parentElement!;
	await fireEvent.scroll(list);
	expect(apiClient.autocompletePath).toHaveBeenLastCalledWith(
		expect.objectContaining({
			path: '/folder1/',
			offset: 25,
		}),
	);
});

it('shows the total and appends all matching folders as the list scrolls', async () => {
	const { view } = await openSuggestions();
	expect(view.getByText('63')).toBeTruthy();
	const list = view.getByText('/folder25').closest('button')!.parentElement!;
	expect(view.queryByText('/folder26')).toBeNull();
	Object.defineProperties(list, { scrollHeight: { value: 800 }, clientHeight: { value: 200 } });
	list.scrollTop = 590;
	await fireEvent.scroll(list);
	expect(view.getByText('/folder50')).toBeTruthy();
	expect(apiClient.autocompletePath).toHaveBeenLastCalledWith(
		expect.objectContaining({
			path: '/fol',
			scope: 'configure',
			offset: 25,
		}),
	);
	await fireEvent.scroll(list);
	expect(view.getByText('/folder63')).toBeTruthy();
	expect(view.getByText('/folder1')).toBeTruthy();
	await fireEvent.scroll(list);
	expect(apiClient.autocompletePath).toHaveBeenCalledTimes(3);
});
