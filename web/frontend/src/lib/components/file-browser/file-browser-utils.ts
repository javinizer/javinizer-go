import type { FileInfo } from '$lib/api/types';
import { formatDate } from '$lib/i18n/format';
import * as m from '$lib/paraglide/messages';

export type ViewMode = 'list' | 'columns' | 'grid';

export const VIDEO_EXTENSIONS = new Set([
	'.mp4',
	'.mkv',
	'.avi',
	'.wmv',
	'.flv',
	'.mov',
	'.m4v',
	'.webm',
	'.mpg',
	'.mpeg',
	'.m2ts',
	'.ts',
]);

export const IMAGE_EXTENSIONS = new Set(['.jpg', '.jpeg', '.png', '.gif', '.webp']);

function extensionOf(name: string): string {
	const dot = name.lastIndexOf('.');
	return dot > 0 ? name.slice(dot).toLowerCase() : '';
}

export function isVideoFile(name: string): boolean {
	return VIDEO_EXTENSIONS.has(extensionOf(name));
}

export function isImageFile(name: string): boolean {
	return IMAGE_EXTENSIONS.has(extensionOf(name));
}

export function hasThumbnail(item: FileInfo): boolean {
	return !item.is_dir && (isVideoFile(item.name) || isImageFile(item.name));
}

export function thumbnailBucket(
	displayPx: number,
	dpr = typeof window === 'undefined' ? 1 : window.devicePixelRatio || 1,
): number {
	const wanted = Math.ceil((displayPx * Math.min(dpr, 2)) / 128) * 128;
	return Math.min(512, Math.max(128, wanted));
}

export function fileKind(item: FileInfo): string {
	if (item.is_dir) return m.filebrowser_kind_folder();
	if (isVideoFile(item.name)) return m.filebrowser_kind_video();
	const ext = extensionOf(item.name);
	return ext ? ext.slice(1).toUpperCase() : m.filebrowser_kind_file();
}

export function formatFileDate(dateStr: string): string {
	const date = new Date(dateStr);
	const now = new Date();
	const days = Math.floor((now.getTime() - date.getTime()) / (1000 * 60 * 60 * 24));
	if (days === 0) return formatDate(date, { hour: '2-digit', minute: '2-digit' });
	if (days === 1) return m.filebrowser_yesterday();
	if (days < 7) return formatDate(date, { weekday: 'short' });
	return formatDate(date, {
		month: 'short',
		day: 'numeric',
		year: date.getFullYear() !== now.getFullYear() ? 'numeric' : undefined,
	});
}

export function formatFullDate(dateStr: string): string {
	return formatDate(new Date(dateStr), { dateStyle: 'full', timeStyle: 'short' });
}

export type Crumb = { label: string; path: string; root: boolean };

export function breadcrumbsFor(path: string): Crumb[] {
	if (!path) return [];
	const unc = path.match(/^(?:\\\\|\/\/)[^\\/]+[\\/][^\\/]+/);
	const drive = unc ? null : path.match(/^[A-Za-z]:/);
	const sep = unc || drive ? '\\' : '/';
	let rootPath: string;
	let rest: string;
	let acc: string;
	if (unc) {
		rootPath = unc[0];
		rest = path.slice(unc[0].length);
		acc = rootPath;
	} else if (drive) {
		rootPath = drive[0] + '\\';
		rest = path.slice(drive[0].length);
		acc = drive[0];
	} else {
		rootPath = '/';
		rest = path;
		acc = '';
	}
	const crumbs: Crumb[] = [
		{ label: unc ? unc[0] : drive ? drive[0] : '/', path: rootPath, root: true },
	];
	for (const part of rest.split(/[\\/]/).filter(Boolean)) {
		acc = acc + sep + part;
		crumbs.push({ label: part, path: acc, root: false });
	}
	return crumbs;
}

export function sortForColumn(items: FileInfo[]): FileInfo[] {
	return [...items].sort((a, b) => {
		if (a.is_dir !== b.is_dir) return a.is_dir ? -1 : 1;
		return a.name.localeCompare(b.name, undefined, { numeric: true, sensitivity: 'base' });
	});
}

export type SelectState = 'none' | 'partial' | 'all' | 'loading';

export interface FolderSelection {
	state: (path: string) => SelectState;
	toggle: (folder: FileInfo) => void;
}

export interface ItemActions {
	selectable: boolean;
	canSelect: (item: FileInfo) => boolean;
	selectState: (item: FileInfo) => SelectState;
	isInteractive: (item: FileInfo) => boolean;
	onClick: (item: FileInfo, event: MouseEvent) => void;
	onToggle: (item: FileInfo, event: MouseEvent) => void;
	onOpen: (item: FileInfo) => void;
}

export function isInsideFolder(path: string, folder: string): boolean {
	if (!folder || path.length <= folder.length || !path.startsWith(folder)) return false;
	if (/[\\/]$/.test(folder)) return true;
	const sep = path[folder.length];
	return sep === '/' || sep === '\\';
}

/** Every folder `isInsideFolder` treats as containing `path`, with and without a trailing separator. */
export function ancestorDirsOf(path: string): string[] {
	const dirs: string[] = [];
	if (path[0] === '/' || path[0] === '\\') dirs.push(path[0]);
	for (let i = 1; i < path.length; i++) {
		if (path[i] !== '/' && path[i] !== '\\') continue;
		dirs.push(path.slice(0, i), path.slice(0, i + 1));
	}
	return dirs;
}

export function dirName(path: string): string {
	const idx = Math.max(path.lastIndexOf('/'), path.lastIndexOf('\\'));
	if (idx < 0) return '';
	const dir = path.slice(0, idx);
	return idx === 0 || /^[A-Za-z]:$/.test(dir) ? path.slice(0, idx + 1) : dir;
}

export function baseName(path: string): string {
	const trimmed = path.replace(/[\\/]+$/, '');
	return trimmed.slice(Math.max(trimmed.lastIndexOf('/'), trimmed.lastIndexOf('\\')) + 1) || path;
}

export type SortField = 'name' | 'mod_time' | 'size';
export type SortDirection = 'asc' | 'desc';

export interface AncestorColumn {
	path: string;
	status: 'loading' | 'ready';
	items: FileInfo[];
	activePath: string;
}

export function ariaChecked(state: SelectState): 'true' | 'false' | 'mixed' {
	return state === 'all' ? 'true' : state === 'none' ? 'false' : 'mixed';
}

export interface AutoSelectRequest {
	path: string;
	recursive: boolean;
	visibleFiles: FileInfo[];
	filter: string;
}

export function selectionTone(state: SelectState): string {
	if (state === 'all')
		return 'bg-primary-tint text-foreground shadow-[inset_2px_0_0_hsl(var(--primary))]';
	if (state === 'partial') return 'bg-primary-faint';
	return '';
}

export const DIMMED = 'opacity-50';
