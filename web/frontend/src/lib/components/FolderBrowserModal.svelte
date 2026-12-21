<script lang="ts">
	import type { Snippet } from 'svelte';
	import { X } from 'lucide-svelte';
	import * as m from '$lib/paraglide/messages';
	import Modal from '$lib/components/ui/Modal.svelte';
	import FileBrowser from '$lib/components/FileBrowser.svelte';
	import Button from '$lib/components/ui/Button.svelte';

	interface Props {
		show: boolean;
		title: string;
		description?: string;
		initialPath: string;
		selectedPath: string;
		selectedLabel?: string;
		confirmLabel: string;
		confirmDisabled?: boolean;
		confirmIcon?: Snippet;
		ariaLabel?: string;
		closeAriaLabel?: string;
		closeOnBackdrop?: boolean;
		closeOnEscape?: boolean;
		whitelistPaths?: string[];
		scope?: 'operation' | 'configure';
		onFileSelect?: (files: string[]) => void;
		onPathChange: (path: string) => void;
		onCancel: () => void;
		onConfirm: () => void;
	}

	let {
		show,
		title,
		description,
		initialPath,
		selectedPath,
		selectedLabel = m.browse_selected_path(),
		confirmLabel,
		confirmDisabled = false,
		confirmIcon,
		ariaLabel,
		closeAriaLabel = m.common_close(),
		closeOnBackdrop = false,
		closeOnEscape = false,
		whitelistPaths,
		scope,
		onFileSelect,
		onPathChange,
		onCancel,
		onConfirm
	}: Props = $props();
</script>

<Modal
	{show}
	onClose={onCancel}
	ariaLabel={ariaLabel ?? title}
	maxWidthClass="max-w-4xl"
	{closeOnBackdrop}
	{closeOnEscape}
	panelClass="flex max-h-[80vh] flex-col rounded-lg bg-background shadow-xl"
>
	<div class="flex items-center justify-between border-b p-6">
		<div>
			<h2 class="text-xl font-bold">{title}</h2>
			{#if description}
				<p class="mt-1 text-sm text-muted-foreground">{description}</p>
			{/if}
		</div>
		<button
			type="button"
			class="text-muted-foreground transition-colors hover:text-foreground"
			aria-label={closeAriaLabel}
			onclick={onCancel}
		>
			<X class="h-5 w-5" />
		</button>
	</div>

	<div class="flex-1 overflow-auto p-6">
		<FileBrowser
			{initialPath}
			{onFileSelect}
			{onPathChange}
			multiSelect={false}
			folderOnly={true}
			{whitelistPaths}
			{scope}
		/>
	</div>

	<div class="space-y-3 border-t p-6">
		<div class="flex items-center gap-2">
			<span class="shrink-0 text-sm font-medium text-muted-foreground">{selectedLabel}</span>
			<code class="min-w-0 flex-1 overflow-x-auto rounded bg-accent px-3 py-1.5 font-mono text-sm text-foreground">
				{selectedPath}
			</code>
		</div>
		<div class="flex items-center justify-end gap-2">
			<Button variant="outline" onclick={onCancel}>
				{#snippet children()}
					{m.common_cancel()}
				{/snippet}
			</Button>
			<Button onclick={onConfirm} disabled={confirmDisabled}>
				{#snippet children()}
					{@render confirmIcon?.()}
					{confirmLabel}
				{/snippet}
			</Button>
		</div>
	</div>
</Modal>
