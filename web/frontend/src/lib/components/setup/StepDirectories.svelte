<script lang="ts">
	import { FolderCheck } from 'lucide-svelte';
	import AllowedDirectoriesEditor from '$lib/components/AllowedDirectoriesEditor.svelte';
	import * as m from '$lib/paraglide/messages';

	let {
		dirs = $bindable(),
		error = null as string | null,
		submitting = false,
	}: {
		dirs: string[];
		error?: string | null;
		submitting?: boolean;
	} = $props();
</script>

<div class="step-head">
	<div class="step-badge"><FolderCheck class="h-5 w-5" /></div>
	<h1 class="step-title">{m.setup_directories_title()}</h1>
	<p class="step-sub">
		{m.setup_directories_sub()}
	</p>
</div>

{#if error}
	<div class="alert" role="alert">{error}</div>
{/if}

<div class="editor-wrap" class:disabled={submitting}>
	<AllowedDirectoriesEditor
		bind:directories={dirs}
		whitelistPaths={dirs}
		emptyHint={m.setup_directories_empty_hint()}
	/>
</div>

<style>
	.alert {
		margin-bottom: 1rem;
	}

	.editor-wrap.disabled {
		opacity: 0.6;
		pointer-events: none;
	}
</style>
