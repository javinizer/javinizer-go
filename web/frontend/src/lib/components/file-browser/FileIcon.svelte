<script lang="ts">
	import type { FileInfo } from '$lib/api/types';
	import { Folder, File, FilePlay, FileImage } from 'lucide-svelte';
	import { isImageFile, isVideoFile } from './file-browser-utils';

	let { item, class: className = 'h-4 w-4' }: { item: FileInfo; class?: string } = $props();
</script>

{#if item.is_dir}
	<Folder class="{className} shrink-0 fill-blue-500/20 text-blue-500" aria-hidden="true" />
{:else if isVideoFile(item.name)}
	<FilePlay class="{className} shrink-0 text-emerald-500" aria-hidden="true" />
{:else if isImageFile(item.name)}
	<FileImage class="{className} shrink-0 text-violet-500" aria-hidden="true" />
{:else}
	<File class="{className} shrink-0 text-muted-foreground" aria-hidden="true" />
{/if}
