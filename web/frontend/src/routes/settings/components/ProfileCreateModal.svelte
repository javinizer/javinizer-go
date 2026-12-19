<script lang="ts">
	import * as m from '$lib/paraglide/messages';
	import { untrack } from 'svelte';
	import { cubicOut } from 'svelte/easing';
	import { fade, scale } from 'svelte/transition';
	import { portalToBody } from '$lib/actions/portal';
	import { getErrorMessage } from '$lib/utils';
	import Card from '$lib/components/ui/Card.svelte';
	import Button from '$lib/components/ui/Button.svelte';
	import { X, CircleAlert } from 'lucide-svelte';
	import type { CreateProfileRequest, ProfileResponse } from '$lib/api/types';

	interface Props {
		open: boolean;
		mode: 'create' | 'duplicate';
		profiles: ProfileResponse[];
		initialCloneFrom?: string;
		inputClass: string;
		selectClass: string;
		onClose: () => void;
		onSubmit: (request: CreateProfileRequest) => Promise<void>;
	}

	let {
		open,
		mode,
		profiles,
		initialCloneFrom,
		inputClass,
		selectClass,
		onClose,
		onSubmit
	}: Props = $props();

	let name = $state('');
	let slug = $state('');
	let description = $state('');
	let cloneFrom = $state('');
	let submitting = $state(false);
	let error = $state<string | null>(null);
	let wasOpen = false;

	$effect(() => {
		if (open && !wasOpen) {
			untrack(() => {
				const cloneId = initialCloneFrom ?? '';
				const source = cloneId ? profiles.find((p) => p.id === cloneId) : undefined;
				name = mode === 'duplicate' && source ? `${source.name} Copy` : '';
				slug = '';
				description = mode === 'duplicate' && source ? source.description : '';
				cloneFrom = cloneId;
				error = null;
				submitting = false;
			});
		}
		wasOpen = open;
	});

	async function handleSubmit(event: SubmitEvent) {
		event.preventDefault();
		const trimmedName = name.trim();
		if (!trimmedName) {
			error = m.settings_profile_name_required();
			return;
		}
		submitting = true;
		error = null;
		try {
			const payload: CreateProfileRequest = {
				name: trimmedName,
				...(slug.trim() ? { slug: slug.trim() } : {}),
				...(description.trim() || mode === 'duplicate' ? { description } : {}),
				...(cloneFrom ? { clone_from: cloneFrom } : {})
			};
			await onSubmit(payload);
			onClose();
		} catch (err) {
			error = getErrorMessage(err, String(err));
		} finally {
			submitting = false;
		}
	}

	function handleWindowKeydown(event: KeyboardEvent) {
		if (open && event.key === 'Escape' && !submitting) {
			onClose();
		}
	}
</script>

<svelte:window onkeydown={handleWindowKeydown} />

{#if open}
	<div
		class="fixed inset-0 z-50 flex items-center justify-center p-4"
		use:portalToBody
		in:fade|local={{ duration: 150 }}
		out:fade|local={{ duration: 120 }}
	>
		<button
			type="button"
			aria-label={m.common_close()}
			class="fixed inset-0 bg-black/50 cursor-default"
			onclick={() => {
				if (!submitting) onClose();
			}}
			tabindex="-1"
		></button>

		<div
			class="relative z-10 w-full max-w-lg"
			in:scale|local={{ start: 0.97, duration: 190, easing: cubicOut }}
			out:scale|local={{ start: 1, opacity: 0.75, duration: 140, easing: cubicOut }}
			role="dialog"
			aria-modal="true"
			aria-labelledby="profile-create-modal-title"
		>
			<Card class="w-full">
				<div class="flex items-center justify-between p-6 border-b border-border">
					<h2 id="profile-create-modal-title" class="text-lg font-semibold">
						{mode === 'duplicate'
							? m.settings_profile_modal_duplicate_title()
							: m.settings_profile_modal_create_title()}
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

				<form onsubmit={handleSubmit}>
					<div class="p-6 space-y-4">
						{#if error}
							<div class="bg-destructive/10 border border-destructive text-destructive px-3 py-2 rounded-md text-sm flex items-start gap-2">
								<CircleAlert class="h-4 w-4 mt-0.5 shrink-0" />
								<span>{error}</span>
							</div>
						{/if}

						<div>
							<label for="create-profile-name" class="block text-sm font-medium mb-1">
								{m.settings_profile_name_label()}
							</label>
							<input
								id="create-profile-name"
								type="text"
								bind:value={name}
								placeholder={m.settings_profile_name_placeholder()}
								class={inputClass}
								disabled={submitting}
							/>
						</div>

						<div>
							<label for="create-profile-slug" class="block text-sm font-medium mb-1">
								{m.settings_profile_slug_label()}
							</label>
							<input
								id="create-profile-slug"
								type="text"
								bind:value={slug}
								placeholder={m.settings_profile_slug_placeholder()}
								class="{inputClass} font-mono"
								disabled={submitting}
							/>
						</div>

						<div>
							<label for="create-profile-description" class="block text-sm font-medium mb-1">
								{m.settings_profile_description_label()}
							</label>
							<input
								id="create-profile-description"
								type="text"
								bind:value={description}
								placeholder={m.settings_profile_description_placeholder()}
								class={inputClass}
								disabled={submitting}
							/>
						</div>

						<div>
							<label for="create-profile-clone-from" class="block text-sm font-medium mb-1">
								{m.settings_profile_modal_clone_from_label()}
							</label>
							<select
								id="create-profile-clone-from"
								bind:value={cloneFrom}
								class={selectClass}
								disabled={submitting}
							>
								<option value="">{m.settings_profile_modal_clone_none()}</option>
								{#each profiles as profile (profile.id)}
									<option value={profile.id}>{profile.name}</option>
								{/each}
							</select>
						</div>
					</div>

					<div class="flex items-center justify-end gap-2 p-6 border-t border-border">
						<Button variant="outline" onclick={onClose} disabled={submitting}>
							{#snippet children()}
								{m.common_cancel()}
							{/snippet}
						</Button>
						<Button type="submit" disabled={submitting}>
							{#snippet children()}
								{submitting
									? m.settings_profile_modal_creating()
									: m.settings_profile_modal_create_submit()}
							{/snippet}
						</Button>
					</div>
				</form>
			</Card>
		</div>
	</div>
{/if}
