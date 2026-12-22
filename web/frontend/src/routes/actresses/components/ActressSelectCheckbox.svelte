<script lang="ts">
	import type { Actress } from '$lib/api/types';
	import * as m from '$lib/paraglide/messages';

	interface Props {
		actress: Actress;
		checked: boolean;
		onToggle: (actress: Actress) => void;
	}

	let { actress, checked, onToggle }: Props = $props();
</script>

<input
	type="checkbox"
	{checked}
	disabled={!actress.id}
	onchange={() => onToggle(actress)}
	aria-label={m.actresses_select_for_merge_aria()}
	class="rounded border-input"
/>
