<script lang="ts">
	import type { FileInfo } from '$lib/api/types';
	import * as m from '$lib/paraglide/messages';
	import SelectBox from './SelectBox.svelte';
	import { ariaChecked, type SelectState } from './file-browser-utils';

	interface Props {
		item: FileInfo;
		state: SelectState;
		class?: string;
		onclick: (event: MouseEvent) => void;
	}

	let { item, state, class: className = '', onclick }: Props = $props();
</script>

<button
	type="button"
	role="checkbox"
	aria-checked={ariaChecked(state)}
	aria-busy={state === 'loading'}
	aria-label={item.is_dir ? m.filebrowser_select_folder({ name: item.name }) : m.filebrowser_select_item({ name: item.name })}
	title={item.is_dir ? m.filebrowser_select_folder_hint() : undefined}
	{onclick}
	class="group/check grid place-items-center focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring {className}"
>
	<SelectBox {state} />
</button>
