import type { FileInfo } from '$lib/api/types';

export function pruneStaleFileSelections(
	selectedFiles: readonly string[],
	currentDirectory: string,
	items: readonly Pick<FileInfo, 'path' | 'is_dir'>[],
): string[] {
	const presentPaths = new Set(items.filter((item) => !item.is_dir).map((item) => item.path));
	const normalizeDirectory = (directory: string): string =>
		directory.replace(/[\\/]+$/, '') || directory;
	return selectedFiles.filter((path) => {
		const parent = path.substring(0, Math.max(path.lastIndexOf('/'), path.lastIndexOf('\\')));
		return (
			normalizeDirectory(parent) !== normalizeDirectory(currentDirectory) || presentPaths.has(path)
		);
	});
}
