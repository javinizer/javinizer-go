<script lang="ts">
	import { AlertTriangle, Info } from 'lucide-svelte';
	import Card from '$lib/components/ui/Card.svelte';
	import Button from '$lib/components/ui/Button.svelte';
	import Modal from '$lib/components/ui/Modal.svelte';
	import { dialogs, dismissDialog } from '$lib/stores/dialog.svelte';
</script>

{#each dialogs as [id, dialog] (id)}
	<Modal
		show={true}
		role="alertdialog"
		maxWidthClass="max-w-md"
		ariaLabelledBy={`dialog-title-${id}`}
		ariaDescribedBy={`dialog-desc-${id}`}
		closeOnBackdrop={true}
		closeOnEscape={true}
		onClose={() => dismissDialog(id, dialog.buttons[0]?.value ?? 'cancel')}
	>
		<Card class="w-full">
			<div class="flex items-center gap-3 p-6 border-b">
				<div class="flex items-center justify-center w-10 h-10 rounded-full {dialog.variant === 'danger' ? 'bg-amber-100 dark:bg-amber-900/30' : 'bg-blue-100 dark:bg-blue-900/30'}">
					{#if dialog.variant === 'danger'}
						<AlertTriangle class="h-5 w-5 text-amber-600 dark:text-amber-400" />
					{:else}
						<Info class="h-5 w-5 text-blue-600 dark:text-blue-400" />
					{/if}
				</div>
				<h2 id={`dialog-title-${id}`} class="text-lg font-semibold">
					{dialog.title}
				</h2>
			</div>

			<div class="p-6">
				<p id={`dialog-desc-${id}`} class="text-sm text-muted-foreground whitespace-pre-line">
					{dialog.message}
				</p>
			</div>

			<div class="flex items-center justify-end gap-3 p-6 border-t">
				{#each dialog.buttons as button}
					<Button
						variant={button.variant ?? 'default'}
						onclick={() => dismissDialog(id, button.value)}
					>
						{button.label}
					</Button>
				{/each}
			</div>
		</Card>
	</Modal>
{/each}
