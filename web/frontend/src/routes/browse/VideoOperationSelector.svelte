<script lang="ts">
	import * as m from '$lib/paraglide/messages';
	import { fade } from 'svelte/transition';
	import { MediaQuery } from 'svelte/reactivity';
	import { FolderOutput, FolderPen, FilePenLine, ShieldCheck, FileText } from 'lucide-svelte';
	import type { VideoOperation } from '$lib/api/types';

	let { value = $bindable<VideoOperation | null>(), errorId, renameFile }: { value: VideoOperation | null; errorId?: string; renameFile?: boolean } = $props();
	let describedBy = $derived(errorId ? `video-operation-help ${errorId}` : 'video-operation-help');
	let radios: HTMLInputElement[] = $state([]);
	const reducedMotion = new MediaQuery('(prefers-reduced-motion: reduce)');
	const ms = (duration: number) => (reducedMotion.current ? 0 : duration);
	// #229: the rename-in-place description reflects the rename_file setting —
	// with rename_file=false only the (dedicated) folder is renamed.
	const options = $derived([
		{ value: 'organize' as const, label: m.browse_plan_organize(), description: m.browse_plan_organize_desc(), icon: FolderOutput },
		{ value: 'rename-in-place' as const, label: m.browse_plan_rename_in_place(), description: renameFile === false ? m.browse_plan_rename_in_place_desc_files_off() : m.browse_plan_rename_in_place_desc(), icon: FolderPen },
		{ value: 'rename-file' as const, label: m.browse_plan_rename_file(), description: m.browse_plan_rename_file_desc(), icon: FilePenLine },
		{ value: 'leave-in-place' as const, label: m.browse_plan_leave_in_place(), description: m.browse_plan_leave_in_place_desc(), icon: ShieldCheck },
		{ value: 'metadata-artwork' as const, label: m.browse_plan_metadata_artwork(), description: m.browse_plan_metadata_artwork_desc(), icon: FileText }
	]);
	const description = $derived(options.find((o) => o.value === value)?.description ?? m.browse_plan_video_operation_desc());

	function handleKeydown(event: KeyboardEvent, index: number) {
		let next = index;
		if (event.key === 'ArrowRight' || event.key === 'ArrowDown') next = (index + 1) % options.length;
		else if (event.key === 'ArrowLeft' || event.key === 'ArrowUp') next = (index - 1 + options.length) % options.length;
		else if (event.key === 'Home') next = 0;
		else if (event.key === 'End') next = options.length - 1;
		else return;
		event.preventDefault();
		value = options[next].value;
		queueMicrotask(() => radios[next]?.focus());
	}
</script>

<fieldset class="min-w-0" aria-describedby={describedBy}>
	<legend class="sr-only">{m.browse_plan_video_operation()}</legend>
	<div class="grid grid-cols-1 gap-1 rounded-lg border border-border bg-muted-soft p-1 sm:grid-cols-2 lg:grid-cols-5">
		{#each options as option, index}
			{@const selected = value === option.value}
			<label class="op-choice min-w-0" title={option.description}>
				<input bind:this={radios[index]} class="peer sr-only" type="radio" name="video-operation" value={option.value} bind:group={value} onkeydown={(event) => handleKeydown(event, index)} />
				<span
					class="flex h-9 cursor-pointer select-none items-center gap-2 rounded-md px-2.5 text-[0.8125rem] font-medium peer-focus-visible:ring-2 peer-focus-visible:ring-ring peer-focus-visible:ring-offset-1 peer-focus-visible:ring-offset-background
						{selected ? 'bg-background text-foreground shadow-sm ring-1 ring-primary-soft' : 'text-muted-foreground hover:bg-canvas-soft hover:text-foreground'}"
				>
					<option.icon class="h-4 w-4 shrink-0 {selected ? 'text-primary' : ''}" aria-hidden="true" />
					<span class="truncate">{option.label}</span>
				</span>
			</label>
		{/each}
	</div>
	<div class="relative mt-1.5 min-h-5">
		{#key description}
			<p id="video-operation-help" class="text-xs leading-5 text-muted-foreground" in:fade={{ duration: ms(180), delay: ms(60) }}>{description}</p>
		{/key}
	</div>
</fieldset>

<style>
	.op-choice span {
		transition:
			background-color 180ms ease,
			color 180ms ease,
			box-shadow 180ms ease;
	}
	@media (prefers-reduced-motion: reduce) {
		.op-choice span {
			transition: none;
		}
	}
</style>
