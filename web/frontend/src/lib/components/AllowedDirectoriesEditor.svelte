<script lang="ts">
	import * as m from '$lib/paraglide/messages';
	import PathInput from '$lib/components/PathInput.svelte';
	import FolderBrowserModal from '$lib/components/FolderBrowserModal.svelte';
	import Button from '$lib/components/ui/Button.svelte';
	import { toastStore } from '$lib/stores/toast';
	import { FolderPlus, Trash2, Star, Folder, FolderOpen, Info } from 'lucide-svelte';

	interface Props {
		directories: string[];
		placeholder?: string;
		emptyHint?: string;
		showDefaultBadge?: boolean;
		whitelistPaths?: string[];
		class?: string;
	}

	let {
		directories = $bindable(),
		placeholder = m.editor_dir_placeholder(),
		emptyHint = m.editor_dir_empty_hint(),
		showDefaultBadge = true,
		whitelistPaths = [],
		class: className = '',
	}: Props = $props();

	let newDir = $state('');
	let showBrowser = $state(false);
	let browserPath = $state('');
	let browserInitialPath = $state('');

	function addDir(e?: Event) {
		e?.preventDefault();
		const path = newDir.trim();
		if (!path) return;
		if (directories.includes(path)) {
			toastStore.error(m.editor_dir_already_list(), 3000);
			return;
		}
		directories = [...directories, path];
		newDir = '';
	}

	function displayPath(dir: string): string {
		if (dir === '.') return m.editor_dir_current_directory();
		return dir;
	}

	function pathTooltip(dir: string): string {
		if (dir === '.') return m.editor_dir_dot_tooltip();
		return dir;
	}

	function removeDir(index: number) {
		directories = directories.filter((_, i) => i !== index);
	}

	function openBrowser() {
		// Start at the typed path, else the first allowed dir, else the user's
		// home (~) — a useful default when the allowlist is empty (first-time
		// setup) rather than '/' which buries videos folders several levels deep.
		browserInitialPath = newDir.trim() || whitelistPaths[0] || '~';
		browserPath = browserInitialPath;
		showBrowser = true;
	}

	function handleBrowserPathChange(path: string) {
		browserPath = path;
	}

	function confirmBrowse() {
		showBrowser = false;
		newDir = browserPath;
		addDir();
	}

	function cancelBrowse() {
		showBrowser = false;
	}
</script>

<div class={className}>
	{#if directories.length === 0}
		<div class="mb-4 rounded-lg border border-dashed border-border bg-muted/20 px-4 py-6 text-center">
			<div class="mx-auto mb-3 flex h-11 w-11 items-center justify-center rounded-full bg-primary/10 text-primary">
				<FolderPlus class="h-5 w-5" />
			</div>
			<p class="text-sm text-muted-foreground">{emptyHint}</p>
		</div>
	{:else}
		<ul class="mb-4 space-y-2">
			{#each directories as dir, index (dir + '-' + index)}
				<li class="group flex items-center gap-3 rounded-lg border border-border bg-background px-3 py-2.5 transition-colors hover:border-primary/40">
					{#if showDefaultBadge && index === 0}
						<span
							class="inline-flex shrink-0 items-center gap-1 rounded-full bg-amber-500/15 px-2 py-0.5 text-xs font-medium text-amber-700 dark:text-amber-400"
							title={m.editor_dir_default_badge_tooltip()}
						>
							<Star class="h-3 w-3" />
							{m.editor_dir_default_badge()}
						</span>
					{:else}
						<Folder class="h-4 w-4 shrink-0 text-muted-foreground" />
					{/if}
					<span class="min-w-0 flex-1 truncate font-mono text-sm" title={pathTooltip(dir)}>{displayPath(dir)}</span>
					{#if dir === '.'}
						<span class="shrink-0 text-muted-foreground" title={pathTooltip(dir)} aria-label={m.editor_dir_dot_aria()}>
							<Info class="h-3.5 w-3.5" />
						</span>
					{/if}
					<button
						type="button"
						class="shrink-0 text-muted-foreground opacity-60 transition-colors hover:text-destructive group-hover:opacity-100"
						title={m.editor_dir_remove_tooltip()}
						aria-label={m.editor_dir_remove_aria({ dir })}
						onclick={() => removeDir(index)}
					>
						<Trash2 class="h-4 w-4" />
					</button>
				</li>
			{/each}
		</ul>
	{/if}

	<form onsubmit={addDir} class="flex items-center gap-2">
		<PathInput
			bind:value={newDir}
			{placeholder}
			{whitelistPaths}
			class="h-9"
			onnavigate={() => addDir()}
			scope="configure"
		/>
		<Button
			variant="outline"
			size="sm"
			type="button"
			onclick={openBrowser}
			title={m.editor_dir_browse_tooltip()}
			aria-label={m.editor_dir_browse_tooltip()}
		>
			{#snippet children()}
				<FolderOpen class="h-4 w-4" />
				<span class="hidden sm:inline">{m.editor_dir_browse_button()}</span>
			{/snippet}
		</Button>
		<Button
			variant="outline"
			size="sm"
			type="submit"
			onclick={addDir}
			disabled={!newDir.trim()}
			title={m.editor_dir_add_tooltip()}
		>
			{#snippet children()}
				<FolderPlus class="h-4 w-4" />
				<span class="hidden sm:inline">{m.editor_dir_add_button()}</span>
			{/snippet}
		</Button>
	</form>
	<p class="mt-2 text-xs text-muted-foreground">
		{m.editor_dir_hint()}
	</p>
</div>

<FolderBrowserModal
	show={showBrowser}
	title={m.editor_dir_select_title()}
	description={m.editor_dir_select_desc()}
	ariaLabel={m.editor_dir_browse_aria()}
	closeAriaLabel={m.editor_dir_close_browser_aria()}
	initialPath={browserInitialPath}
	selectedPath={browserPath || browserInitialPath}
	selectedLabel={m.editor_dir_selected_label()}
	confirmLabel={m.editor_dir_add_directory_button()}
	confirmDisabled={!browserPath.trim()}
	closeOnBackdrop={true}
	closeOnEscape={true}
	{whitelistPaths}
	scope="configure"
	onPathChange={handleBrowserPathChange}
	onCancel={cancelBrowse}
	onConfirm={confirmBrowse}
>
	{#snippet confirmIcon()}
		<FolderPlus class="mr-1 h-4 w-4" />
	{/snippet}
</FolderBrowserModal>
