import { SvelteMap } from 'svelte/reactivity';
import type { FileInfo, ScanResponse } from '$lib/api/types';
import {
	ancestorDirsOf,
	isInsideFolder,
	type FolderSelection,
	type SelectState,
} from '$lib/components/file-browser/file-browser-utils';

interface FolderEntry {
	status: 'loading' | 'ready';
	files: string[];
}

export interface FolderSelectionDeps {
	/** Must read reactive state: folder checkbox states derive from it. */
	getSelected: () => string[];
	setSelected: (files: string[]) => void;
	scan: (folder: string) => Promise<ScanResponse>;
	onResolved: (
		folder: FileInfo,
		result: { added: number; matched: FileInfo[] } | { error: unknown },
	) => void;
}

export function createFolderSelection(deps: FolderSelectionDeps) {
	const folders = new SvelteMap<string, FolderEntry>();
	const tokens = new Map<string, number>();
	function cancelScan(path: string): number {
		const token = (tokens.get(path) ?? 0) + 1;
		tokens.set(path, token);
		return token;
	}

	const selection = $derived.by(() => {
		const files = new Set<string>();
		const dirs = new Set<string>();
		for (const file of deps.getSelected()) {
			files.add(file);
			for (const dir of ancestorDirsOf(file)) dirs.add(dir);
		}
		return { files, dirs };
	});

	function state(path: string): SelectState {
		const entry = folders.get(path);
		if (entry?.status === 'loading') return 'loading';
		if (entry && entry.files.length > 0) {
			const resolvedSelected = entry.files.filter((f) => selection.files.has(f)).length;
			if (resolvedSelected === entry.files.length) return 'all';
			if (resolvedSelected > 0) return 'partial';
		}
		return selection.dirs.has(path) ? 'partial' : 'none';
	}

	function deselect(path: string) {
		const resolved = new Set(folders.get(path)?.files ?? []);
		deps.setSelected(
			deps.getSelected().filter((f) => !resolved.has(f) && !isInsideFolder(f, path)),
		);
		folders.delete(path);
	}

	async function select(folder: FileInfo) {
		const token = cancelScan(folder.path);
		folders.set(folder.path, { status: 'loading', files: [] });
		try {
			const response = await deps.scan(folder.path);
			if (tokens.get(folder.path) !== token) return;
			const matched = response.files.filter((f) => f.matched && !f.is_dir);
			const before = new Set(deps.getSelected());
			const added = matched.filter((f) => !before.has(f.path)).map((f) => f.path);
			if (matched.length > 0) {
				folders.set(folder.path, { status: 'ready', files: matched.map((f) => f.path) });
				if (added.length > 0) deps.setSelected([...deps.getSelected(), ...added]);
			} else {
				folders.delete(folder.path);
			}
			deps.onResolved(folder, { added: added.length, matched });
		} catch (error) {
			if (tokens.get(folder.path) !== token) return;
			folders.delete(folder.path);
			deps.onResolved(folder, { error });
		}
	}

	function toggle(folder: FileInfo) {
		const current = state(folder.path);
		if (current === 'loading') {
			cancelScan(folder.path);
			folders.delete(folder.path);
		} else if (current === 'all') {
			deselect(folder.path);
		} else {
			void select(folder);
		}
	}

	function clear() {
		for (const path of folders.keys()) cancelScan(path);
		folders.clear();
	}

	const api: FolderSelection & {
		clear: () => void;
		readonly loadingCount: number;
	} = {
		state,
		toggle,
		clear,
		get loadingCount() {
			let n = 0;
			for (const entry of folders.values()) if (entry.status === 'loading') n++;
			return n;
		},
	};
	return api;
}
