<script lang="ts">
	import { Pencil, Trash2 } from 'lucide-svelte';
	import Button from '$lib/components/ui/Button.svelte';
	import type { Actress } from '$lib/api/types';
	import * as m from '$lib/paraglide/messages';

	interface Props {
		actress: Actress;
		deletePending: boolean;
		showLabels?: boolean;
		class?: string;
		onStartEdit: (actress: Actress) => void;
		onRemoveActress: (actress: Actress) => void;
	}

	let {
		actress,
		deletePending,
		showLabels = false,
		class: className = '',
		onStartEdit,
		onRemoveActress
	}: Props = $props();
</script>

<div class="flex items-center gap-2 {className}">
	<Button variant="outline" size="sm" onclick={() => onStartEdit(actress)}>
		<Pencil class="h-4 w-4" />
		{#if showLabels}{m.actresses_edit()}{/if}
	</Button>
	<Button
		variant="outline"
		size="sm"
		onclick={() => onRemoveActress(actress)}
		disabled={deletePending}
		class="text-destructive hover:bg-destructive/10"
	>
		<Trash2 class="h-4 w-4" />
		{#if showLabels}{m.actresses_delete()}{/if}
	</Button>
</div>
