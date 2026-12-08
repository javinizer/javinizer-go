import { describe, expect, it, vi } from 'vitest';
import '$lib/test-setup';
import { fireEvent, render, within } from '@testing-library/svelte';
import SelectionPanel from './SelectionPanel.svelte';

// jsdom has no Web Animations; svelte transitions need a minimal stand-in.
if (!Element.prototype.animate) {
	Element.prototype.animate = function () {
		const anim = {
			onfinish: null as (() => void) | null,
			oncancel: null as (() => void) | null,
			cancel() {},
			finish() {
				anim.onfinish?.();
			},
			addEventListener() {},
			removeEventListener() {},
		};
		queueMicrotask(() => anim.onfinish?.());
		return anim as unknown as Animation;
	};
}

const props = (files: string[], extra = {}) => ({
	files,
	movieIds: new Map([['/lib/a/ABC-123.mp4', 'ABC-123']]),
	onRemove: vi.fn(),
	onClear: vi.fn(),
	...extra,
});

describe('SelectionPanel', () => {
	it('explains how to select when empty', () => {
		const view = render(SelectionPanel, props([]));
		expect(view.getByText('No videos selected yet')).toBeTruthy();
		expect(view.getByText(/Tick a folder to add every JAV file/)).toBeTruthy();
		expect(view.queryByText('Clear All')).toBeNull();
	});

	it('groups files by folder with movie IDs and removes files, folders or everything', async () => {
		const p = props(['/lib/b/z.mp4', '/lib/a/ABC-123.mp4', '/lib/a/x10.mp4', '/lib/a/x2.mp4']);
		const view = render(SelectionPanel, p);
		expect(view.getByText('4 videos')).toBeTruthy();

		const groups = view.getAllByRole('button', { expanded: true });
		expect(groups.map((g) => g.getAttribute('title'))).toEqual(['/lib/a', '/lib/b']);
		const list = within(groups[0].closest('li')!);
		expect(list.getAllByTitle(/^\/lib\/a\//).map((el) => el.textContent)).toEqual([
			'ABC-123.mp4',
			'x2.mp4',
			'x10.mp4',
		]);
		expect(list.getByText('ABC-123', { selector: 'span.font-mono' })).toBeTruthy();

		await fireEvent.click(view.getByRole('button', { name: 'Remove x2.mp4' }));
		expect(p.onRemove).toHaveBeenLastCalledWith(['/lib/a/x2.mp4']);
		await fireEvent.click(view.getByRole('button', { name: 'Remove 1 file from b' }));
		expect(p.onRemove).toHaveBeenLastCalledWith(['/lib/b/z.mp4']);
		await fireEvent.click(view.getByText('Clear All'));
		expect(p.onClear).toHaveBeenCalled();
	});

	it('collapses large groups when there are several and lets users expand them', async () => {
		const many = Array.from({ length: 13 }, (_, i) => `/lib/big/v${i}.mp4`);
		const view = render(SelectionPanel, props([...many, '/lib/small/a.mp4']));
		const big = view.getByTitle('/lib/big');
		expect(big.getAttribute('aria-expanded')).toBe('false');
		expect(view.queryByText('v0.mp4')).toBeNull();
		await fireEvent.click(big);
		expect(big.getAttribute('aria-expanded')).toBe('true');
		expect(view.getByText('v0.mp4')).toBeTruthy();
	});

	it('shows folders still being searched', () => {
		const view = render(SelectionPanel, props([], { pendingFolders: 2 }));
		expect(view.getByRole('status').textContent).toContain('Finding JAV files in 2 folders');
	});
});
