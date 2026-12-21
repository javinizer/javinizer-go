<script lang="ts">
	import FolderBrowserModal from '$lib/components/FolderBrowserModal.svelte';
	import * as m from '$lib/paraglide/messages';

	interface Props {
		show: boolean;
		destinationPath: string;
		tempDestinationPath: string;
		onCancel: () => void;
		onConfirm: () => void;
	}

	let {
		show = $bindable(false),
		destinationPath,
		tempDestinationPath = $bindable(''),
		onCancel,
		onConfirm
	}: Props = $props();

	function handleDestinationPathChange(path: string) {
		tempDestinationPath = path;
	}
</script>

<FolderBrowserModal
	{show}
	title={m.review_select_destination_folder()}
	description={m.common_select_folder_desc()}
	initialPath={destinationPath || '/'}
	selectedPath={tempDestinationPath || destinationPath || '/'}
	confirmLabel={m.browse_use_this_folder()}
	onPathChange={handleDestinationPathChange}
	{onCancel}
	{onConfirm}
/>
