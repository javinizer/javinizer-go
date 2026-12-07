import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, waitFor, within } from '@testing-library/svelte';
import { tick } from 'svelte';
import FileBrowser from './FileBrowser.svelte';
import { apiClient } from '$lib/api/client';
import type { BrowseResponse, FileInfo } from '$lib/api/types';

vi.mock('$lib/api/client', () => ({
	apiClient: {
		browse: vi.fn(),
		getThumbnailURL: vi.fn(
			(path: string, size: number) => `/thumb?path=${encodeURIComponent(path)}&size=${size}`,
		),
	},
}));

const entry = (path: string, is_dir = false, extra: Partial<FileInfo> = {}): FileInfo => ({
	name: path.split('/').pop()!,
	path,
	is_dir,
	size: 2048,
	mod_time: '2024-01-01T00:00:00Z',
	...extra,
});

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

const view = (name: string) => document.querySelector<HTMLButtonElement>(`[aria-label="${name}"]`)!;

describe('FileBrowser view modes', () => {
	it('defaults to the list view and remembers the chosen view', async () => {
		const first = render(FileBrowser, { initialData: current });
		expect(view('List').getAttribute('aria-pressed')).toBe('true');
		await fireEvent.click(view('Thumbnails'));
		expect(localStorage.getItem('javinizer_filebrowser_view')).toBe('grid');
		first.unmount();

		render(FileBrowser, { initialData: current });
		expect(view('Thumbnails').getAttribute('aria-pressed')).toBe('true');
		expect(document.querySelector('[data-fb-grid]')).toBeTruthy();
	});

	it('limits folder pickers to list and column views', () => {
		localStorage.setItem('javinizer_filebrowser_view_picker', 'grid');
		render(FileBrowser, { initialData: current, folderOnly: true });
		expect(view('Thumbnails')).toBeNull();
		expect(view('List').getAttribute('aria-pressed')).toBe('true');
		expect(view('Columns')).toBeTruthy();
	});
});

describe('FileBrowser thumbnail view', () => {
	beforeEach(() => localStorage.setItem('javinizer_filebrowser_view', 'grid'));

	it('requests thumbnails for images and videos only and falls back to icons on failure', async () => {
		const { container } = render(FileBrowser, { initialData: current });
		const images = Array.from(container.querySelectorAll<HTMLImageElement>('[data-fb-grid] img'));
		expect(images.map((img) => decodeURIComponent(img.getAttribute('src')!))).toEqual([
			'/thumb?path=/library/movies/ABC-123.mp4&size=256',
			'/thumb?path=/library/movies/poster.jpg&size=256',
		]);
		await fireEvent.error(images[0]);
		expect(container.querySelectorAll('[data-fb-grid] img')).toHaveLength(1);
		expect(container.textContent).toContain('ABC-123');
	});

	it('selects videos from the tile checkbox and opens folders on click', async () => {
		const onFileSelect = vi.fn();
		const { getByRole, getByText } = render(FileBrowser, { initialData: current, onFileSelect });
		await fireEvent.click(getByRole('checkbox', { name: 'Select ABC-123.mp4' }));
		expect(onFileSelect).toHaveBeenLastCalledWith(['/library/movies/ABC-123.mp4']);
		await fireEvent.click(getByText('Sub').closest('button')!);
		await waitFor(() =>
			expect(apiClient.browse).toHaveBeenCalledWith({
				path: '/library/movies/Sub',
				scope: 'operation',
			}),
		);
	});

	it('resizes tiles with the slider and remembers the size', async () => {
		const { getByLabelText, container } = render(FileBrowser, { initialData: current });
		await fireEvent.input(getByLabelText('Thumbnail size'), { target: { value: '200' } });
		expect(localStorage.getItem('javinizer_filebrowser_tile_size')).toBe('200');
		const grid = container.querySelector<HTMLElement>('[data-fb-grid]')!;
		expect(grid.style.gridTemplateColumns).toContain('200px');
	});

	it('sorts with the sort menu outside the list view', async () => {
		const { getByLabelText, container } = render(FileBrowser, {
			initialData: {
				...current,
				items: [
					entry('/library/movies/b.mp4', false, { size: 1 }),
					entry('/library/movies/a.mp4', false, { size: 9 }),
				],
			},
		});
		const names = () =>
			Array.from(container.querySelectorAll('[data-fb-main]')).map(
				(b) => b.textContent?.trim().split(/\s/)[0],
			);
		expect(names()).toEqual(['a.mp4', 'b.mp4']);
		await fireEvent.change(getByLabelText(/Sort by/), { target: { value: 'size' } });
		expect(names()).toEqual(['a.mp4', 'b.mp4']);
		await fireEvent.click(getByLabelText('Toggle sort direction'));
		expect(names()).toEqual(['b.mp4', 'a.mp4']);
	});

	it('moves focus across tiles with the arrow keys', async () => {
		const { container } = render(FileBrowser, { initialData: current });
		const tiles = Array.from(container.querySelectorAll<HTMLElement>('[data-fb-main]'));
		tiles[0].focus();
		await fireEvent.keyDown(tiles[0], { key: 'ArrowRight' });
		expect(document.activeElement).toBe(tiles[1]);
		await fireEvent.keyDown(tiles[1], { key: 'ArrowLeft' });
		expect(document.activeElement).toBe(tiles[0]);
	});
});

describe('FileBrowser column view', () => {
	beforeEach(() => localStorage.setItem('javinizer_filebrowser_view', 'columns'));

	const column = (path: string) =>
		document.querySelector<HTMLElement>(`[data-fb-column][aria-label="${path}"]`);

	it('shows listable parent folders as columns and stops at folders outside the allowed directories', async () => {
		render(FileBrowser, { initialData: current });
		await waitFor(() => expect(column('/library')?.textContent).toContain('other'));
		expect(column('/')).toBeNull();
		expect(column('/library/movies')).toBeTruthy();
		const open = within(column('/library')!)
			.getAllByRole('button')
			.filter((b) => b.getAttribute('aria-current') === 'location');
		expect(open.map((b) => b.textContent?.trim())).toEqual(['movies']);
	});

	it('opens folders on a single click and navigates from parent columns', async () => {
		render(FileBrowser, { initialData: current });
		await waitFor(() => expect(column('/library')).toBeTruthy());
		await fireEvent.click(within(column('/library/movies')!).getByText('Sub'));
		await waitFor(() =>
			expect(apiClient.browse).toHaveBeenCalledWith({
				path: '/library/movies/Sub',
				scope: 'operation',
			}),
		);
	});

	it('previews the clicked file and toggles its selection from the preview pane', async () => {
		const onFileSelect = vi.fn();
		const { getByRole, getByText } = render(FileBrowser, { initialData: current, onFileSelect });
		await fireEvent.click(within(column('/library/movies')!).getByText('ABC-123.mp4'));
		expect(onFileSelect).toHaveBeenLastCalledWith(['/library/movies/ABC-123.mp4']);
		expect(getByText('Movie ID')).toBeTruthy();
		const toggle = getByRole('button', { name: 'Selected' });
		await fireEvent.click(toggle);
		expect(onFileSelect).toHaveBeenLastCalledWith([]);
		expect(getByRole('button', { name: 'Select for scraping' })).toBeTruthy();

		await fireEvent.click(within(column('/library/movies')!).getByText('poster.jpg'));
		expect(getByText('JPG · 2 KB')).toBeTruthy();
		expect(document.querySelector('[aria-label="poster.jpg"] button')).toBeNull();
	});

	it('reloads the parent columns on refresh', async () => {
		const { getByTitle } = render(FileBrowser, { initialData: current });
		await waitFor(() => expect(column('/library')).toBeTruthy());
		const parentLoads = () =>
			vi.mocked(apiClient.browse).mock.calls.filter(([req]) => req.path === '/library').length;
		expect(parentLoads()).toBe(1);
		await fireEvent.click(getByTitle('Refresh'));
		await waitFor(() => expect(parentLoads()).toBe(2));
	});

	it('refetches a cached parent column once when it is missing the folder we came from', async () => {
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

	it('uses the arrow keys to open folders and go back up', async () => {
		render(FileBrowser, { initialData: current });
		await waitFor(() => expect(column('/library')).toBeTruthy());
		const sub = within(column('/library/movies')!).getByText('Sub').closest('button')!;
		await fireEvent.keyDown(sub, { key: 'ArrowRight' });
		await waitFor(() =>
			expect(apiClient.browse).toHaveBeenCalledWith({
				path: '/library/movies/Sub',
				scope: 'operation',
			}),
		);
		const video = within(column('/library/movies/Sub') ?? document.body).queryByText('ABC-123.mp4');
		expect(video).toBeNull();
		const anyRow = document.querySelector<HTMLElement>('[data-fb-column]')!;
		await fireEvent.keyDown(anyRow, { key: 'ArrowLeft' });
		await waitFor(() =>
			expect(apiClient.browse).toHaveBeenCalledWith({
				path: '/library/movies',
				scope: 'operation',
			}),
		);
	});
});

describe('FileBrowser folder selection and auto-select', () => {
	const folderSelection = (state: Record<string, 'none' | 'partial' | 'all' | 'loading'> = {}) => ({
		state: vi.fn((path: string) => state[path] ?? 'none'),
		toggle: vi.fn(),
	});

	it('only shows folder checkboxes when the host supports folder selection', () => {
		const { queryByRole, unmount } = render(FileBrowser, { initialData: current });
		expect(queryByRole('checkbox', { name: 'Select all JAV files in Sub' })).toBeNull();
		unmount();
		const view = render(FileBrowser, { initialData: current, folderSelection: folderSelection() });
		expect(view.getByRole('checkbox', { name: 'Select all JAV files in Sub' })).toBeTruthy();
	});

	it('ticks folders through the host, opens them on a plain click and selects them on modifier-click', async () => {
		const selection = folderSelection();
		const { getByRole, getByText } = render(FileBrowser, {
			initialData: current,
			folderSelection: selection,
		});
		await fireEvent.click(getByRole('checkbox', { name: 'Select all JAV files in Sub' }));
		expect(selection.toggle).toHaveBeenLastCalledWith(
			expect.objectContaining({ path: '/library/movies/Sub' }),
		);
		expect(apiClient.browse).not.toHaveBeenCalled();

		await fireEvent.click(getByText('Sub').closest('button')!, { metaKey: true });
		expect(selection.toggle).toHaveBeenCalledTimes(2);
		expect(apiClient.browse).not.toHaveBeenCalled();

		await fireEvent.click(getByText('Sub').closest('button')!);
		await waitFor(() =>
			expect(apiClient.browse).toHaveBeenCalledWith({
				path: '/library/movies/Sub',
				scope: 'operation',
			}),
		);
	});

	it('renders partial and loading folder states', () => {
		const { getByRole } = render(FileBrowser, {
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
			getByRole('checkbox', { name: 'Select all JAV files in Sub' }).getAttribute('aria-checked'),
		).toBe('mixed');
		const loading = getByRole('checkbox', { name: 'Select all JAV files in Other' });
		expect(loading.getAttribute('aria-busy')).toBe('true');
	});

	it('toggles the focused row with the space bar', async () => {
		const selection = folderSelection();
		const onFileSelect = vi.fn();
		const { container } = render(FileBrowser, {
			initialData: current,
			folderSelection: selection,
			onFileSelect,
		});
		const rows = Array.from(container.querySelectorAll<HTMLElement>('[data-fb-main]'));
		await fireEvent.keyDown(rows[0], { key: ' ' });
		expect(selection.toggle).toHaveBeenCalledWith(
			expect.objectContaining({ path: '/library/movies/Sub' }),
		);
		await fireEvent.keyDown(rows[1], { key: ' ' });
		expect(onFileSelect).toHaveBeenLastCalledWith(['/library/movies/ABC-123.mp4']);
	});

	it('asks the host to add all JAV files, honouring the subfolder toggle and filter', async () => {
		const onAutoSelect = vi.fn();
		const { getByRole, getByLabelText, getByPlaceholderText, rerender } = render(FileBrowser, {
			initialData: current,
			onAutoSelect,
		});
		await fireEvent.input(getByPlaceholderText(/Filter/), { target: { value: 'ABC' } });
		await fireEvent.click(getByRole('button', { name: 'Add all JAV files' }));
		expect(onAutoSelect).toHaveBeenLastCalledWith({
			path: '/library/movies',
			recursive: false,
			filter: 'ABC',
			visibleFiles: [expect.objectContaining({ path: '/library/movies/ABC-123.mp4' })],
		});
		await fireEvent.click(getByLabelText('Include subfolders'));
		await fireEvent.click(getByRole('button', { name: 'Add all JAV files' }));
		expect(onAutoSelect).toHaveBeenLastCalledWith(expect.objectContaining({ recursive: true }));

		await rerender({ autoSelecting: true });
		expect(
			(getByRole('button', { name: 'Finding JAV files…' }) as HTMLButtonElement).disabled,
		).toBe(true);
	});

	it('reports every listing so the host can remember movie IDs', async () => {
		const onItemsLoad = vi.fn();
		render(FileBrowser, { initialData: current, onItemsLoad });
		expect(onItemsLoad).toHaveBeenCalledWith(current.items);
	});
});

describe('FileBrowser selection is consistent across views', () => {
	const views = ['list', 'columns', 'grid'] as const;
	const currentScope = (mode: (typeof views)[number]) =>
		within(
			mode === 'columns'
				? document.querySelector<HTMLElement>('[data-fb-column][aria-label="/library/movies"]')!
				: document.querySelector<HTMLElement>('[data-fb-scroll]')!,
		);

	it.each(views)('%s view: same checkboxes, toggling, selected tint and dimming', async (mode) => {
		localStorage.setItem('javinizer_filebrowser_view', mode);
		const folderSelection = { state: vi.fn(() => 'partial' as const), toggle: vi.fn() };
		const onFileSelect = vi.fn();
		render(FileBrowser, { initialData: current, onFileSelect, folderSelection, selectedFiles: [] });
		const scope = currentScope(mode);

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
	});

	it('gives ancestor columns the same checkboxes as the current folder', async () => {
		localStorage.setItem('javinizer_filebrowser_view', 'columns');
		const folderSelection = { state: vi.fn(() => 'none' as const), toggle: vi.fn() };
		const onFileSelect = vi.fn();
		render(FileBrowser, { initialData: current, onFileSelect, folderSelection });
		await waitFor(() =>
			expect(
				document.querySelector('[data-fb-column][aria-label="/library"]')?.textContent,
			).toContain('other'),
		);
		const parentColumn = within(
			document.querySelector<HTMLElement>('[data-fb-column][aria-label="/library"]')!,
		);
		await fireEvent.click(
			parentColumn.getByRole('checkbox', { name: 'Select all JAV files in other' }),
		);
		expect(folderSelection.toggle).toHaveBeenCalledWith(
			expect.objectContaining({ path: '/library/other' }),
		);
		await fireEvent.click(parentColumn.getByRole('checkbox', { name: 'Select loose.mp4' }));
		expect(onFileSelect).toHaveBeenLastCalledWith(['/library/loose.mp4']);
	});
});

describe('FileBrowser loading states', () => {
	it('shows skeleton rows on first load, then the listing', async () => {
		let resolve!: (value: BrowseResponse) => void;
		vi.mocked(apiClient.browse).mockReturnValue(new Promise((r) => (resolve = r)));
		const { findByRole, findByText } = render(FileBrowser, { initialPath: '/library/movies' });
		const skeleton = await findByRole('status');
		expect(skeleton.getAttribute('aria-busy')).toBe('true');
		resolve(current);
		expect(await findByText('ABC-123.mp4')).toBeTruthy();
		expect(skeleton.isConnected).toBe(false);
	});

	it('keeps the previous listing visible, dimmed, while the next folder loads', async () => {
		let resolve!: (value: BrowseResponse) => void;
		vi.mocked(apiClient.browse).mockReturnValue(new Promise((r) => (resolve = r)));
		const { getByText, queryByRole, findByText } = render(FileBrowser, { initialData: current });
		await fireEvent.click(getByText('Sub').closest('button')!);
		const body = getByText('ABC-123.mp4').closest('[aria-busy]')!;
		expect(body.getAttribute('aria-busy')).toBe('true');
		expect(queryByRole('status')).toBeNull();
		resolve({
			current_path: '/library/movies/Sub',
			parent_path: '/library/movies',
			items: [entry('/library/movies/Sub/x.mp4')],
		});
		expect(await findByText('x.mp4')).toBeTruthy();
		expect(body.getAttribute('aria-busy')).toBe('false');
	});
});
