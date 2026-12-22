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

<div class="mb-6">
	<div class="mb-[0.85rem] inline-flex h-11 w-11 items-center justify-center rounded-xl bg-primary/12 text-primary">
		<FolderCheck class="h-5 w-5" />
	</div>
	<h1 class="text-[1.6rem] leading-[1.15] font-bold tracking-[-0.02em]">{m.setup_directories_title()}</h1>
	<p class="mt-[0.4rem] text-[0.92rem] leading-normal text-muted-foreground">{m.setup_directories_sub()}</p>
</div>

{#if error}
	<div class="mb-4 rounded-lg border border-destructive/40 bg-destructive/10 px-3 py-[0.55rem] text-[0.85rem] text-destructive" role="alert">
		{error}
	</div>
{/if}

<div class={submitting ? 'pointer-events-none opacity-60' : ''}>
	<AllowedDirectoriesEditor
		bind:directories={dirs}
		whitelistPaths={dirs}
		emptyHint={m.setup_directories_empty_hint()}
	/>
</div>
