<script lang="ts">
	import { LoaderCircle, Square, SquareCheck, SquareMinus } from 'lucide-svelte';
	import type { SelectState } from './file-browser-utils';

	let { state, class: className = 'h-4 w-4' }: { state: SelectState; class?: string } = $props();
</script>

{#if state === 'loading'}
	<LoaderCircle class="{className} animate-spin text-primary" />
{:else if state === 'partial'}
	<SquareMinus class="{className} text-primary" />
{:else if state === 'all'}
	<SquareCheck class="{className} text-primary" />
{:else}
	<Square class="{className} text-muted-foreground/70 group-hover/check:text-foreground" />
{/if}
