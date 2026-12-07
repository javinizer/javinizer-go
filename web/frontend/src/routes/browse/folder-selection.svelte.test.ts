import { describe, expect, it, vi } from 'vitest';
import type { FileInfo, ScanResponse } from '$lib/api/types';
import { createFolderSelection } from './folder-selection.svelte';

const dir = (path: string): FileInfo => ({
	name: path.split('/').pop()!,
	path,
	is_dir: true,
	size: 0,
	mod_time: '',
});
const video = (path: string, matched = true): FileInfo => ({
	name: path.split('/').pop()!,
	path,
	is_dir: false,
	size: 1,
	mod_time: '',
	matched,
});
const flush = () => new Promise((resolve) => setTimeout(resolve, 0));

function setup(scan: (folder: string) => Promise<ScanResponse>, initial: string[] = []) {
	let selected = $state([...initial]);
	const onResolved = vi.fn();
	const selection = createFolderSelection({
		getSelected: () => selected,
		setSelected: (files) => {
			selected = files;
		},
		scan,
		onResolved,
	});
	return { selection, onResolved, selected: () => $state.snapshot(selected) };
}

describe('createFolderSelection', () => {
	it('adds every matched video in the folder and reports the result', async () => {
		const files = [
			video('/lib/a/x.mp4'),
			video('/lib/a/deep/y.mp4'),
			video('/lib/a/z.mp4', false),
			dir('/lib/a/deep'),
		];
		const { selection, onResolved, selected } = setup(
			async () => ({ files, count: files.length }),
			['/lib/a/x.mp4'],
		);
		selection.toggle(dir('/lib/a'));
		expect(selection.state('/lib/a')).toBe('loading');
		expect(selection.loadingCount).toBe(1);
		await flush();
		expect(selected()).toEqual(['/lib/a/x.mp4', '/lib/a/deep/y.mp4']);
		expect(selection.state('/lib/a')).toBe('all');
		expect(onResolved).toHaveBeenCalledWith(expect.objectContaining({ path: '/lib/a' }), {
			added: 1,
			matched: [files[0], files[1]],
		});
	});

	it('reports partial selections and unticks a fully selected folder', async () => {
		const { selection, selected } = setup(
			async () => ({ files: [video('/lib/a/x.mp4'), video('/lib/a/y.mp4')], count: 2 }),
			['/lib/other.mp4'],
		);
		selection.toggle(dir('/lib/a'));
		await flush();
		expect(selection.state('/lib')).toBe('partial');
		selection.toggle(dir('/lib/a'));
		expect(selected()).toEqual(['/lib/other.mp4']);
		expect(selection.state('/lib/a')).toBe('none');
	});

	it('treats individually selected files inside a folder as partial and fills the rest on tick', async () => {
		const scan = vi.fn(async () => ({
			files: [video('/lib/a/x.mp4'), video('/lib/a/y.mp4')],
			count: 2,
		}));
		const { selection, selected } = setup(scan, ['/lib/a/x.mp4']);
		expect(selection.state('/lib/a')).toBe('partial');
		expect(selection.state('/lib/ab')).toBe('none');
		selection.toggle(dir('/lib/a'));
		await flush();
		expect(scan).toHaveBeenCalledWith('/lib/a');
		expect(selected()).toEqual(['/lib/a/x.mp4', '/lib/a/y.mp4']);
	});

	it('drops the folder when nothing matched', async () => {
		const { selection, onResolved, selected } = setup(async () => ({
			files: [video('/lib/a/n.mp4', false)],
			count: 1,
		}));
		selection.toggle(dir('/lib/a'));
		await flush();
		expect(selected()).toEqual([]);
		expect(selection.state('/lib/a')).toBe('none');
		expect(onResolved).toHaveBeenCalledWith(expect.anything(), { added: 0, matched: [] });
	});

	it('reports scan errors and resets the folder', async () => {
		const error = new Error('denied');
		const { selection, onResolved } = setup(async () => Promise.reject(error));
		selection.toggle(dir('/lib/a'));
		await flush();
		expect(onResolved).toHaveBeenCalledWith(expect.anything(), { error });
		expect(selection.state('/lib/a')).toBe('none');
	});

	it('ignores results of a scan that was cancelled or cleared', async () => {
		let resolve!: (r: ScanResponse) => void;
		const scan = () => new Promise<ScanResponse>((r) => (resolve = r));
		const { selection, onResolved, selected } = setup(scan);

		selection.toggle(dir('/lib/a'));
		selection.toggle(dir('/lib/a'));
		expect(selection.state('/lib/a')).toBe('none');
		resolve({ files: [video('/lib/a/x.mp4')], count: 1 });
		await flush();
		expect(selected()).toEqual([]);

		selection.toggle(dir('/lib/b'));
		selection.clear();
		resolve({ files: [video('/lib/b/x.mp4')], count: 1 });
		await flush();
		expect(selected()).toEqual([]);
		expect(onResolved).not.toHaveBeenCalled();
	});
});
