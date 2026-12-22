import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, waitFor, within } from '@testing-library/svelte';
import { tick } from 'svelte';
import FileBrowser from './FileBrowser.svelte';
import { apiClient } from '$lib/api/client';
import type { BrowseResponse } from '$lib/api/types';
import {
	BROWSER_PATH_PLACEHOLDER,
	deferred,
	expectBrowserPath,
	makeBrowseEntry as entry,
	openPathInput,
} from '$lib/test-fixtures';

vi.mock('$lib/api/client', () => ({
	apiClient: {
		browse: vi.fn(),
		getThumbnailURL: vi.fn(
			(path: string, size: number) => `/thumb?path=${encodeURIComponent(path)}&size=${size}`,
		),
	},
}));

const current: BrowseResponse = {
	current_path: '/library/movies',
	parent_path: '/library',
	items: [
		entry('/library/movies/Sub', true),
		entry('/library/movies/ABC-123.mp4', false, { movie_id: 'ABC-123' }),
		entry('/library/movies/poster.jpg'),
		entry('/library/movies/notes.txt'),
	],
};

const parent: BrowseResponse = {
	current_path: '/library',
	parent_path: '/',
	items: [
		entry('/library/movies', true),
		entry('/library/other', true),
		entry('/library/loose.mp4'),
	],
};

function mockFilesystem() {
	vi.mocked(apiClient.browse).mockImplementation(async ({ path }) => {
		if (path === '/library') return parent;
		if (path === '/library/movies') return current;
		if (path === '/library/movies/Sub')
			return { current_path: path, parent_path: '/library/movies', items: [] };
		throw new Error('403 access denied: path outside allowed directories');
	});
}

beforeEach(() => {
	vi.clearAllMocks();
	localStorage.clear();
	mockFilesystem();
});
afterEach(cleanup);

const viewBtn = (name: string) =>
	document.querySelector<HTMLButtonElement>(`[aria-label="${name}"]`)!;

describe.each(['hydration', 'browse'] as const)(
	'FileBrowser selection pruning via %s',
	(source) => {
		it.each([
			['POSIX', '/library', '/library/'],
			['Windows', 'C:\\library', 'C:\\library\\'],
			['UNC', '\\\\server\\share', '\\\\server\\share\\'],
		])(
			'notifies once for stale %s selections and not on unchanged refresh',
			async (_name, directory, prefix) => {
				const kept = `${prefix}kept.mp4`;
				const other = '/other/kept.mp4';
				const nested = `${prefix}sub/deep.mp4`;
				const response: BrowseResponse = {
					current_path: directory,
					parent_path: '',
					items: [entry(kept, false, { name: 'kept.mp4', size: 0 })],
				};
				vi.mocked(apiClient.browse).mockResolvedValue(response);
				const onFileSelect = vi.fn();
				const { getByTitle } = render(FileBrowser, {
					initialPath: directory,
					...(source === 'hydration' ? { initialData: response } : {}),
					selectedFiles: [`${prefix}stale.mp4`, kept, other, nested],
					onFileSelect,
				});
				await waitFor(() =>
					expect(onFileSelect).toHaveBeenCalledExactlyOnceWith([kept, other, nested]),
				);
				expect(apiClient.browse).toHaveBeenCalledTimes(source === 'hydration' ? 0 : 1);
				await fireEvent.click(getByTitle('Refresh'));
				await tick();
				expect(apiClient.browse).toHaveBeenCalledTimes(source === 'hydration' ? 1 : 2);
				expect(onFileSelect).toHaveBeenCalledTimes(1);
			},
		);

		it('does not notify when selections are unchanged and supports pruning without callback', async () => {
			const response: BrowseResponse = { current_path: '/library', parent_path: '', items: [] };
			vi.mocked(apiClient.browse).mockResolvedValue(response);
			const onFileSelect = vi.fn();
			const { getByTitle, unmount } = render(FileBrowser, {
				initialPath: '/library',
				...(source === 'hydration' ? { initialData: response } : {}),
				selectedFiles: ['/other/kept.mp4', '/library/sub/deep.mp4'],
				onFileSelect,
			});
			await tick();
			await fireEvent.click(getByTitle('Refresh'));
			await tick();
			expect(onFileSelect).not.toHaveBeenCalled();
			unmount();

			vi.mocked(apiClient.browse).mockClear();
			render(FileBrowser, {
				initialPath: '/library',
				...(source === 'hydration' ? { initialData: response } : {}),
				selectedFiles: ['/library/stale.mp4'],
			});
			await tick();
			expect(apiClient.browse).toHaveBeenCalledTimes(source === 'hydration' ? 0 : 1);
		});
	},
);

describe('FileBrowser obsolete requests', () => {
	it.each(['success', 'error'])(
		'ignores an older %s after a newer path has loaded',
		async (outcome) => {
			const old = deferred<BrowseResponse>();
			const newer = deferred<BrowseResponse>();
			vi.mocked(apiClient.browse)
				.mockReturnValueOnce(old.promise)
				.mockReturnValueOnce(newer.promise);
			const onPathChange = vi.fn();
			const view = render(FileBrowser, { initialPath: '/old', onPathChange });
			await waitFor(() => expect(apiClient.browse).toHaveBeenCalledTimes(1));
			await view.rerender({ initialPath: '/new', onPathChange });
			await waitFor(() => expect(apiClient.browse).toHaveBeenCalledTimes(2));
			newer.resolve({ current_path: '/new', parent_path: '/', items: [] });
			await waitFor(() => expect(onPathChange).toHaveBeenCalledExactlyOnceWith('/new'));
			if (outcome === 'success') old.resolve({ current_path: '/old', parent_path: '/', items: [] });
			else old.reject(new Error('Obsolete browse failure'));
			await old.promise.catch(() => {});
			await tick();
			expect(onPathChange).toHaveBeenCalledExactlyOnceWith('/new');
			expectBrowserPath(view, '/new');
			expect(view.queryByText('Obsolete browse failure')).toBeNull();
		},
	);

	it('keeps loading while a newer request is pending after an obsolete failure', async () => {
		const old = deferred<BrowseResponse>();
		const newer = deferred<BrowseResponse>();
		vi.mocked(apiClient.browse).mockReturnValueOnce(old.promise).mockReturnValueOnce(newer.promise);
		const onPathChange = vi.fn();
		const view = render(FileBrowser, { initialPath: '/old', onPathChange });
		await waitFor(() => expect(apiClient.browse).toHaveBeenCalledTimes(1));
		await view.rerender({ initialPath: '/new', onPathChange });
		await waitFor(() => expect(apiClient.browse).toHaveBeenCalledTimes(2));
		old.reject(new Error('Obsolete browse failure'));
		await old.promise.catch(() => {});
		await tick();
		expect(onPathChange).not.toHaveBeenCalled();
		expect(view.queryByText('Obsolete browse failure')).toBeNull();
		await openPathInput(view);
		expect((view.getByTitle('Navigate to path') as HTMLButtonElement).disabled).toBe(true);
		newer.resolve({ current_path: '/new', parent_path: '/', items: [] });
		await waitFor(() => expect(onPathChange).toHaveBeenCalledExactlyOnceWith('/new'));
		expect((view.getByTitle('Navigate to path') as HTMLButtonElement).disabled).toBe(false);
	});

	it('does not publish a late response after unmount', async () => {
		const response = deferred<BrowseResponse>();
		vi.mocked(apiClient.browse).mockReturnValue(response.promise);
		const onPathChange = vi.fn();
		const view = render(FileBrowser, { initialPath: '/old', onPathChange });
		await waitFor(() => expect(apiClient.browse).toHaveBeenCalledTimes(1));
		await view.unmount();
		response.resolve({ current_path: '/old', parent_path: '/', items: [] });
		await response.promise;
		await tick();
		expect(onPathChange).not.toHaveBeenCalled();
	});
});

describe('FileBrowser entry filters and pagination', () => {
	const initialData: BrowseResponse = {
		current_path: '/library',
		parent_path: '/',
		items: [
			entry('/library/alpha', true),
			entry('/library/alpha.mp4', false, { size: 1 }),
			entry('/library/beta.txt', false, { size: 1 }),
		],
	};

	it('combines type and text filters and resets empty results', async () => {
		const view = render(FileBrowser, { initialData, showEntryFilter: true });
		await fireEvent.change(view.getByRole('combobox'), { target: { value: 'files' } });
		expect(view.queryByText('alpha')).toBeNull();
		expect(view.getByText('alpha.mp4')).toBeTruthy();
		expect(view.getByText('beta.txt')).toBeTruthy();
		await fireEvent.input(view.container.querySelector('input[placeholder*="Filter"]')!, {
			target: { value: 'beta' },
		});
		expect(view.queryByText('alpha.mp4')).toBeNull();
		await fireEvent.change(view.getByRole('combobox'), { target: { value: 'folders' } });
		expect(view.queryByText('beta.txt')).toBeNull();
		await fireEvent.click(view.getByText('Clear filter'));
		expect(view.getByText('alpha')).toBeTruthy();
		expect(view.getByText('alpha.mp4')).toBeTruthy();
	});

	it('retains type filter across refresh and omits type controls in folderOnly pickers', async () => {
		vi.mocked(apiClient.browse).mockResolvedValue({ ...initialData, current_path: '/other' });
		const view = render(FileBrowser, { initialData, showEntryFilter: true });
		await fireEvent.change(view.getByRole('combobox'), { target: { value: 'files' } });
		await fireEvent.click(view.getByTitle('Refresh'));
		await tick();
		expect((view.getByRole('combobox') as HTMLSelectElement).value).toBe('files');
		expect(view.queryByText('alpha')).toBeNull();
		view.unmount();

		const picker = render(FileBrowser, { initialData, showEntryFilter: true, folderOnly: true });
		expect(picker.queryByRole('combobox')).toBeNull();
		expect(picker.getByText('alpha')).toBeTruthy();
	});

	it('returns to page one when changing type and selects only visible videos', async () => {
		const items = Array.from({ length: 110 }, (_, i) => entry(`/library/folder-${i}`, true));
		items.push(entry('/library/video.mp4', false, { size: 1 }));
		const onFileSelect = vi.fn();
		const view = render(FileBrowser, {
			initialData: { current_path: '/library', parent_path: '/', items },
			showEntryFilter: true,
			onFileSelect,
		});
		await fireEvent.click(view.getAllByRole('button', { name: '›' })[0]);
		await fireEvent.change(view.getByRole('combobox'), { target: { value: 'files' } });
		expect(view.getByText('video.mp4')).toBeTruthy();
		expect(view.queryByText('folder-0')).toBeNull();
		await fireEvent.click(view.getByText('Select All'));
		expect(onFileSelect).toHaveBeenLastCalledWith(['/library/video.mp4']);
	});
});

describe('FileBrowser address bar editing', () => {
	const initialData: BrowseResponse = {
		current_path: '/library/movies',
		parent_path: '/library',
		items: [],
	};
	const flushTimers = () => new Promise((resolve) => setTimeout(resolve, 0));

	it('keeps source editable alongside breadcrumbs through Escape, Enter and history navigation', async () => {
		vi.mocked(apiClient.browse).mockImplementation(async ({ path }) => ({
			current_path: path,
			parent_path: '/',
			items: [],
		}));
		const view = render(FileBrowser, { initialData });
		const input = view.getByPlaceholderText(BROWSER_PATH_PLACEHOLDER) as HTMLInputElement;
		expect(input.value).toBe('/library/movies');
		expect(view.queryByTitle('Edit path')).toBeNull();
		await fireEvent.input(input, { target: { value: '/discard' } });
		await fireEvent.keyDown(input, { key: 'Escape' });
		expect(input.value).toBe('/library/movies');
		expect(apiClient.browse).not.toHaveBeenCalled();

		await fireEvent.click(view.getByRole('button', { name: 'library' }));
		await waitFor(() => expect(input.value).toBe('/library'));
		await fireEvent.input(input, { target: { value: '/new' } });
		await fireEvent.keyDown(input, { key: 'Enter' });
		await waitFor(() => expectBrowserPath(view, '/new'));
		expect(view.getByRole('button', { name: 'new' })).toBeTruthy();
		await fireEvent.click(view.getByTitle('Back'));
		await waitFor(() => expect(input.value).toBe('/library'));
		await fireEvent.click(view.getByTitle('Forward'));
		await waitFor(() => expect(input.value).toBe('/new'));
	});

	it('resumes path suggestions after Escape and manages folderOnly edit focus lifecycle', async () => {
		const view = render(FileBrowser, { initialData, whitelistPaths: ['/archive'] });
		const input = view.getByPlaceholderText(BROWSER_PATH_PLACEHOLDER);
		input.focus();
		await fireEvent.input(input, { target: { value: '/ar' } });
		expect(view.getByText('/archive')).toBeTruthy();
		await fireEvent.keyDown(input, { key: 'Escape' });
		expect(view.queryByText('/archive')).toBeNull();
		await fireEvent.input(input, { target: { value: '/ar' } });
		expect(view.getByText('/archive')).toBeTruthy();
		view.unmount();

		const picker = render(FileBrowser, { initialData, folderOnly: true });
		const pencil = picker.getByTitle('Edit path');
		pencil.focus();
		const address = pencil.closest('[class*="order-last"]')!;
		await fireEvent.click(pencil);
		await fireEvent.focusOut(address, { relatedTarget: null });
		await flushTimers();
		const editInput = picker.getByPlaceholderText(BROWSER_PATH_PLACEHOLDER) as HTMLInputElement;
		expect(document.activeElement).toBe(editInput);
		expect(editInput.value).toBe('/library/movies');

		const outside = picker.getByTitle('Refresh');
		outside.focus();
		await fireEvent.focusOut(editInput, { relatedTarget: outside });
		await flushTimers();
		await tick();
		expect(picker.queryByPlaceholderText(BROWSER_PATH_PLACEHOLDER)).toBeNull();
		expect(picker.getByRole('button', { name: 'movies' })).toBeTruthy();
	});
});

describe('FileBrowser view modes, thumbnails, columns, folder selection and loading', () => {
	const column = (path: string) =>
		document.querySelector<HTMLElement>(`[data-fb-column][aria-label="${path}"]`);
	const folderSelection = (state: Record<string, 'none' | 'partial' | 'all' | 'loading'> = {}) => ({
		state: vi.fn((path: string) => state[path] ?? 'none'),
		toggle: vi.fn(),
	});

	it('defaults to list view, remembers chosen view, and restricts folder pickers', async () => {
		const first = render(FileBrowser, { initialData: current });
		expect(viewBtn('List').getAttribute('aria-pressed')).toBe('true');
		await fireEvent.click(viewBtn('Thumbnails'));
		expect(localStorage.getItem('javinizer_filebrowser_view')).toBe('grid');
		first.unmount();

		const second = render(FileBrowser, { initialData: current });
		expect(viewBtn('Thumbnails').getAttribute('aria-pressed')).toBe('true');
		expect(document.querySelector('[data-fb-grid]')).toBeTruthy();
		second.unmount();

		localStorage.setItem('javinizer_filebrowser_view_picker', 'grid');
		render(FileBrowser, { initialData: current, folderOnly: true });
		expect(viewBtn('Thumbnails')).toBeNull();
		expect(viewBtn('List').getAttribute('aria-pressed')).toBe('true');
		expect(viewBtn('Columns')).toBeTruthy();
	});

	it('thumbnail view: thumbnails/fallback, selection, tile resize, sort menu, and arrow keys', async () => {
		localStorage.setItem('javinizer_filebrowser_view', 'grid');
		const onFileSelect = vi.fn();
		const { container, getByRole, getByText, getByLabelText, unmount } = render(FileBrowser, {
			initialData: current,
			onFileSelect,
		});
		const images = Array.from(container.querySelectorAll<HTMLImageElement>('[data-fb-grid] img'));
		expect(images.map((img) => decodeURIComponent(img.getAttribute('src')!))).toEqual([
			'/thumb?path=/library/movies/ABC-123.mp4&size=256',
			'/thumb?path=/library/movies/poster.jpg&size=256',
		]);
		await fireEvent.error(images[0]);
		expect(container.querySelectorAll('[data-fb-grid] img')).toHaveLength(1);
		expect(container.textContent).toContain('ABC-123');

		await fireEvent.click(getByRole('checkbox', { name: 'Select ABC-123.mp4' }));
		expect(onFileSelect).toHaveBeenLastCalledWith(['/library/movies/ABC-123.mp4']);
		await fireEvent.input(getByLabelText('Thumbnail size'), { target: { value: '200' } });
		expect(localStorage.getItem('javinizer_filebrowser_tile_size')).toBe('200');
		expect(
			container.querySelector<HTMLElement>('[data-fb-grid]')!.style.gridTemplateColumns,
		).toContain('200px');

		const tiles = Array.from(container.querySelectorAll<HTMLElement>('[data-fb-main]'));
		tiles[0].focus();
		await fireEvent.keyDown(tiles[0], { key: 'ArrowRight' });
		expect(document.activeElement).toBe(tiles[1]);
		await fireEvent.keyDown(tiles[1], { key: 'ArrowLeft' });
		expect(document.activeElement).toBe(tiles[0]);

		await fireEvent.click(getByText('Sub').closest('button')!);
		await waitFor(() =>
			expect(apiClient.browse).toHaveBeenCalledWith({
				path: '/library/movies/Sub',
				scope: 'operation',
			}),
		);
		unmount();

		const sorted = render(FileBrowser, {
			initialData: {
				...current,
				items: [
					entry('/library/movies/b.mp4', false, { size: 1 }),
					entry('/library/movies/a.mp4', false, { size: 9 }),
				],
			},
		});
		const names = () =>
			Array.from(sorted.container.querySelectorAll('[data-fb-main]')).map(
				(b) => b.textContent?.trim().split(/\s/)[0],
			);
		expect(names()).toEqual(['a.mp4', 'b.mp4']);
		await fireEvent.change(sorted.getByLabelText(/Sort by/), { target: { value: 'size' } });
		expect(names()).toEqual(['a.mp4', 'b.mp4']);
		await fireEvent.click(sorted.getByLabelText('Toggle sort direction'));
		expect(names()).toEqual(['b.mp4', 'a.mp4']);
	});

	it('column view: ancestor columns, preview pane, refresh, cache refetch, and arrow keys', async () => {
		localStorage.setItem('javinizer_filebrowser_view', 'columns');
		const onFileSelect = vi.fn();
		const { getByRole, getByText, getByTitle, unmount } = render(FileBrowser, {
			initialData: current,
			onFileSelect,
		});
		await waitFor(() => expect(column('/library')?.textContent).toContain('other'));
		expect(column('/')).toBeNull();
		expect(column('/library/movies')).toBeTruthy();
		expect(
			within(column('/library')!)
				.getAllByRole('button')
				.filter((b) => b.getAttribute('aria-current') === 'location')
				.map((b) => b.textContent?.trim()),
		).toEqual(['movies']);

		await fireEvent.click(within(column('/library/movies')!).getByText('ABC-123.mp4'));
		expect(onFileSelect).toHaveBeenLastCalledWith(['/library/movies/ABC-123.mp4']);
		expect(getByText('Movie ID')).toBeTruthy();
		await fireEvent.click(getByRole('button', { name: 'Selected' }));
		expect(onFileSelect).toHaveBeenLastCalledWith([]);
		expect(getByRole('button', { name: 'Select for scraping' })).toBeTruthy();

		await fireEvent.click(within(column('/library/movies')!).getByText('poster.jpg'));
		expect(getByText('JPG · 2 KB')).toBeTruthy();
		expect(document.querySelector('[aria-label="poster.jpg"] button')).toBeNull();

		const parentLoads = () =>
			vi.mocked(apiClient.browse).mock.calls.filter(([req]) => req.path === '/library').length;
		expect(parentLoads()).toBe(1);
		await fireEvent.click(getByTitle('Refresh'));
		await waitFor(() => expect(parentLoads()).toBe(2));

		const sub = within(column('/library/movies')!).getByText('Sub').closest('button')!;
		await fireEvent.keyDown(sub, { key: 'ArrowRight' });
		await waitFor(() =>
			expect(apiClient.browse).toHaveBeenCalledWith({
				path: '/library/movies/Sub',
				scope: 'operation',
			}),
		);
		expect(
			within(column('/library/movies/Sub') ?? document.body).queryByText('ABC-123.mp4'),
		).toBeNull();
		await fireEvent.keyDown(document.querySelector<HTMLElement>('[data-fb-column]')!, {
			key: 'ArrowLeft',
		});
		await waitFor(() =>
			expect(apiClient.browse).toHaveBeenCalledWith({
				path: '/library/movies',
				scope: 'operation',
			}),
		);
		unmount();

		let parentCalls = 0;
		vi.mocked(apiClient.browse).mockImplementation(async ({ path }) => {
			if (path === '/library') {
				parentCalls++;
				return parentCalls === 1 ? { ...parent, items: [entry('/library/other', true)] } : parent;
			}
			if (path === '/library/movies') return current;
			throw new Error('403');
		});
		render(FileBrowser, { initialData: current });
		await waitFor(() => expect(column('/library')?.textContent).toContain('movies'));
		await tick();
		expect(parentCalls).toBe(2);
	});

	it('folder selection, space bar toggle, auto-select, and onItemsLoad', async () => {
		const { queryByRole, unmount } = render(FileBrowser, { initialData: current });
		expect(queryByRole('checkbox', { name: 'Select all JAV files in Sub' })).toBeNull();
		unmount();

		const selection = folderSelection();
		const onFileSelect = vi.fn();
		const onAutoSelect = vi.fn();
		const onItemsLoad = vi.fn();
		const view = render(FileBrowser, {
			initialData: current,
			folderSelection: selection,
			onFileSelect,
			onAutoSelect,
			onItemsLoad,
		});
		expect(onItemsLoad).toHaveBeenCalledWith(current.items);
		await fireEvent.click(view.getByRole('checkbox', { name: 'Select all JAV files in Sub' }));
		expect(selection.toggle).toHaveBeenLastCalledWith(
			expect.objectContaining({ path: '/library/movies/Sub' }),
		);
		expect(apiClient.browse).not.toHaveBeenCalled();

		await fireEvent.click(view.getByText('Sub').closest('button')!, { metaKey: true });
		expect(selection.toggle).toHaveBeenCalledTimes(2);
		expect(apiClient.browse).not.toHaveBeenCalled();

		const rows = Array.from(view.container.querySelectorAll<HTMLElement>('[data-fb-main]'));
		await fireEvent.keyDown(rows[0], { key: ' ' });
		expect(selection.toggle).toHaveBeenCalledTimes(3);
		await fireEvent.keyDown(rows[1], { key: ' ' });
		expect(onFileSelect).toHaveBeenLastCalledWith(['/library/movies/ABC-123.mp4']);

		await fireEvent.input(view.getByPlaceholderText(/Filter/), { target: { value: 'ABC' } });
		await fireEvent.click(view.getByRole('button', { name: 'Add all JAV files' }));
		expect(onAutoSelect).toHaveBeenLastCalledWith({
			path: '/library/movies',
			recursive: false,
			filter: 'ABC',
			visibleFiles: [expect.objectContaining({ path: '/library/movies/ABC-123.mp4' })],
		});
		await fireEvent.click(view.getByLabelText('Include subfolders'));
		await fireEvent.click(view.getByRole('button', { name: 'Add all JAV files' }));
		expect(onAutoSelect).toHaveBeenLastCalledWith(expect.objectContaining({ recursive: true }));
		await view.rerender({ autoSelecting: true });
		expect(
			(view.getByRole('button', { name: 'Finding JAV files…' }) as HTMLButtonElement).disabled,
		).toBe(true);
		view.unmount();

		const statesView = render(FileBrowser, {
			initialData: {
				...current,
				items: [entry('/library/movies/Sub', true), entry('/library/movies/Other', true)],
			},
			folderSelection: folderSelection({
				'/library/movies/Sub': 'partial',
				'/library/movies/Other': 'loading',
			}),
		});
		expect(
			statesView
				.getByRole('checkbox', { name: 'Select all JAV files in Sub' })
				.getAttribute('aria-checked'),
		).toBe('mixed');
		expect(
			statesView
				.getByRole('checkbox', { name: 'Select all JAV files in Other' })
				.getAttribute('aria-busy'),
		).toBe('true');
	});

	it.each(['list', 'columns', 'grid'] as const)(
		'%s view: consistent checkboxes, toggling, tint, dimming, and ancestor checkboxes',
		async (mode) => {
			localStorage.setItem('javinizer_filebrowser_view', mode);
			const selection = folderSelection({ '/library/movies/Sub': 'partial' });
			const onFileSelect = vi.fn();
			render(FileBrowser, {
				initialData: current,
				onFileSelect,
				folderSelection: selection,
				selectedFiles: [],
			});
			const scope = within(
				mode === 'columns'
					? column('/library/movies')!
					: document.querySelector<HTMLElement>('[data-fb-scroll]')!,
			);
			const video = scope.getByRole('checkbox', { name: 'Select ABC-123.mp4' });
			expect(
				scope
					.getByRole('checkbox', { name: 'Select all JAV files in Sub' })
					.getAttribute('aria-checked'),
			).toBe('mixed');
			expect(scope.queryByRole('checkbox', { name: 'Select poster.jpg' })).toBeNull();
			expect(scope.queryByRole('checkbox', { name: 'Select notes.txt' })).toBeNull();
			await fireEvent.click(video);
			expect(onFileSelect).toHaveBeenLastCalledWith(['/library/movies/ABC-123.mp4']);
			expect(video.getAttribute('aria-checked')).toBe('true');
			await fireEvent.click(scope.getByText('ABC-123.mp4').closest('button')!);
			expect(onFileSelect).toHaveBeenLastCalledWith([]);
			await fireEvent.click(video);
			const row = scope.getByText('ABC-123.mp4').closest('[data-fb-row]')!;
			expect(row.matches('.bg-primary-tint') || !!row.querySelector('.bg-primary-tint')).toBe(true);
			expect(scope.getByText('notes.txt').closest('.opacity-50')).toBeTruthy();

			if (mode === 'columns') {
				await waitFor(() => expect(column('/library')?.textContent).toContain('other'));
				const parentCol = within(column('/library')!);
				await fireEvent.click(
					parentCol.getByRole('checkbox', { name: 'Select all JAV files in other' }),
				);
				expect(selection.toggle).toHaveBeenCalledWith(
					expect.objectContaining({ path: '/library/other' }),
				);
				await fireEvent.click(parentCol.getByRole('checkbox', { name: 'Select loose.mp4' }));
				expect(onFileSelect).toHaveBeenLastCalledWith([
					'/library/movies/ABC-123.mp4',
					'/library/loose.mp4',
				]);
			}
		},
	);

	it('shows skeleton on first load and dims previous listing during folder navigation', async () => {
		const first = deferred<BrowseResponse>();
		vi.mocked(apiClient.browse).mockReturnValue(first.promise);
		const view = render(FileBrowser, { initialPath: '/library/movies' });
		const skeleton = await view.findByRole('status');
		expect(skeleton.getAttribute('aria-busy')).toBe('true');
		first.resolve(current);
		expect(await view.findByText('ABC-123.mp4')).toBeTruthy();
		expect(skeleton.isConnected).toBe(false);
		view.unmount();

		const next = deferred<BrowseResponse>();
		vi.mocked(apiClient.browse).mockReturnValue(next.promise);
		const nav = render(FileBrowser, { initialData: current });
		await fireEvent.click(nav.getByText('Sub').closest('button')!);
		const body = nav.getByText('ABC-123.mp4').closest('[aria-busy]')!;
		expect(body.getAttribute('aria-busy')).toBe('true');
		expect(nav.queryByRole('status')).toBeNull();
		next.resolve({
			current_path: '/library/movies/Sub',
			parent_path: '/library/movies',
			items: [entry('/library/movies/Sub/x.mp4')],
		});
		expect(await nav.findByText('x.mp4')).toBeTruthy();
		expect(body.getAttribute('aria-busy')).toBe('false');
	});
});
