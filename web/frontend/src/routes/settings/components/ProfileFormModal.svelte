<script lang="ts">
	import type { Snippet } from 'svelte';
	import * as m from '$lib/paraglide/messages';
	import Modal from '$lib/components/ui/Modal.svelte';
	import Card from '$lib/components/ui/Card.svelte';
	import Button from '$lib/components/ui/Button.svelte';
	import { X, CircleAlert } from 'lucide-svelte';

	interface Props {
		open: boolean;
		titleId: string;
		title: string;
		submitting: boolean;
		error: string | null;
		submitLabel: string;
		onClose: () => void;
		onSubmit: (event: SubmitEvent) => void;
		children: Snippet;
	}

	let {
		open,
		titleId,
		title,
		submitting,
		error,
		submitLabel,
		onClose,
		onSubmit,
		children
	}: Props = $props();
</script>

<Modal
	show={open}
	onClose={() => {
		if (!submitting) onClose();
	}}
	maxWidthClass="max-w-lg"
	ariaLabelledBy={titleId}
	closeOnBackdrop={true}
	closeOnEscape={true}
	canCloseEscape={() => !submitting}
>
	<Card class="w-full">
		<div class="flex items-center justify-between p-6 border-b border-border">
			<h2 id={titleId} class="text-lg font-semibold">
				{title}
			</h2>
			<button
				type="button"
				class="text-muted-foreground hover:text-foreground transition-colors p-1 rounded"
				onclick={onClose}
				disabled={submitting}
				aria-label={m.common_close()}
			>
				<X class="h-5 w-5" />
			</button>
		</div>

		<form onsubmit={onSubmit}>
			<div class="p-6 space-y-4">
				{#if error}
					<div class="bg-destructive/10 border border-destructive text-destructive px-3 py-2 rounded-md text-sm flex items-start gap-2">
						<CircleAlert class="h-4 w-4 mt-0.5 shrink-0" />
						<span>{error}</span>
					</div>
				{/if}

				{@render children()}
			</div>

			<div class="flex items-center justify-end gap-2 p-6 border-t border-border">
				<Button variant="outline" onclick={onClose} disabled={submitting}>
					{#snippet children()}
						{m.common_cancel()}
					{/snippet}
				</Button>
				<Button type="submit" disabled={submitting}>
					{#snippet children()}
						{submitLabel}
					{/snippet}
				</Button>
			</div>
		</form>
	</Card>
</Modal>
