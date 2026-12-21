<script lang="ts" module>
	const openModalStack: symbol[] = [];
</script>

<script lang="ts">
	import type { Snippet } from 'svelte';
	import { quintOut } from 'svelte/easing';
	import { fade, scale } from 'svelte/transition';
	import { portalToBody } from '$lib/actions/portal';

	interface Props {
		show: boolean;
		onClose?: () => void;
		role?: 'dialog' | 'alertdialog';
		ariaLabel?: string;
		ariaLabelledBy?: string;
		ariaDescribedBy?: string;
		zClass?: string;
		backdropClass?: string;
		maxWidthClass?: string;
		panelClass?: string;
		closeOnBackdrop?: boolean;
		closeOnEscape?: boolean;
		canCloseEscape?: () => boolean;
		inert?: boolean;
		header?: Snippet;
		children: Snippet;
		footer?: Snippet;
	}

	let {
		show,
		onClose,
		role = 'dialog',
		ariaLabel,
		ariaLabelledBy,
		ariaDescribedBy,
		zClass = 'z-50',
		backdropClass = 'bg-black/50',
		maxWidthClass = 'max-w-lg',
		panelClass = '',
		closeOnBackdrop = false,
		closeOnEscape = false,
		canCloseEscape,
		inert = false,
		header,
		children,
		footer
	}: Props = $props();

	const modalId = Symbol();

	$effect(() => {
		if (!show) return;
		openModalStack.push(modalId);
		return () => {
			const index = openModalStack.lastIndexOf(modalId);
			if (index !== -1) openModalStack.splice(index, 1);
		};
	});

	function handleWindowKeydown(event: KeyboardEvent) {
		if (!show || !closeOnEscape || event.key !== 'Escape' || event.defaultPrevented) return;
		if (openModalStack[openModalStack.length - 1] !== modalId) return;
		if (canCloseEscape && !canCloseEscape()) return;
		event.preventDefault();
		onClose?.();
	}

	function handleBackdropClick(event: MouseEvent) {
		if (!closeOnBackdrop) return;
		if (event.target === event.currentTarget) {
			onClose?.();
		}
	}
</script>

<svelte:window onkeydown={handleWindowKeydown} />

{#if show}
	<!-- svelte-ignore a11y_click_events_have_key_events -->
	<div
		class="fixed inset-0 {backdropClass} {zClass} flex items-center justify-center p-4"
		use:portalToBody
		inert={inert || undefined}
		in:fade|local={{ duration: 140 }}
		out:fade|local={{ duration: 120 }}
		role="presentation"
		onclick={handleBackdropClick}
	>
		<!-- svelte-ignore a11y_click_events_have_key_events -->
		<div
			class="w-full {maxWidthClass} {panelClass}"
			in:scale|local={{ start: 0.97, duration: 180, easing: quintOut }}
			out:scale|local={{ start: 1, opacity: 0.7, duration: 130, easing: quintOut }}
			{role}
			aria-modal="true"
			aria-label={ariaLabel}
			aria-labelledby={ariaLabelledBy}
			aria-describedby={ariaDescribedBy}
			tabindex="-1"
			onclick={(e) => e.stopPropagation()}
		>
			{@render header?.()}
			{@render children()}
			{@render footer?.()}
		</div>
	</div>
{/if}
