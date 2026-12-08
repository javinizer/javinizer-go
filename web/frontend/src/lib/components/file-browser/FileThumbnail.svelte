<script lang="ts">
	import type { FileInfo } from '$lib/api/types';
	import { apiClient } from '$lib/api/client';
	import FileIcon from './FileIcon.svelte';
	import { hasThumbnail } from './file-browser-utils';

	interface Props {
		item: FileInfo;
		size: number;
		iconClass?: string;
		class?: string;
	}

	let { item, size, iconClass = 'h-12 w-12', class: className = '' }: Props = $props();

	const src = $derived(hasThumbnail(item) ? apiClient.getThumbnailURL(item.path, size, item.mod_time) : '');
	let failed = $state(false);
	let loaded = $state(false);

	$effect.pre(() => {
		void src;
		failed = false;
		loaded = false;
	});
</script>

<!-- The image is absolutely centred so max-w/max-h resolve against this box and
     portrait or landscape images are letterboxed rather than cropped. -->
<div class="relative grid h-full w-full place-items-center overflow-hidden {className}">
	{#if src && !failed}
		{#if !loaded}
			<div class="absolute inset-0 grid place-items-center">
				<FileIcon {item} class="{iconClass} opacity-40" />
			</div>
		{/if}
		<img
			{src}
			alt=""
			loading="lazy"
			decoding="async"
			draggable="false"
			onload={() => (loaded = true)}
			onerror={() => (failed = true)}
			class="absolute inset-0 m-auto max-h-full max-w-full rounded-sm object-contain shadow-sm transition-opacity duration-200 {loaded ? 'opacity-100' : 'opacity-0'}"
		/>
	{:else}
		<FileIcon {item} class={iconClass} />
	{/if}
</div>
