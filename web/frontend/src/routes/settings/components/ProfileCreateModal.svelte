<script lang="ts">
	import * as m from '$lib/paraglide/messages';
	import { untrack } from 'svelte';
	import { getErrorMessage } from '$lib/utils';
	import ProfileFormModal from './ProfileFormModal.svelte';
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
</script>

<ProfileFormModal
	{open}
	titleId="profile-create-modal-title"
	title={mode === 'duplicate'
		? m.settings_profile_modal_duplicate_title()
		: m.settings_profile_modal_create_title()}
	{submitting}
	{error}
	submitLabel={submitting
		? m.settings_profile_modal_creating()
		: m.settings_profile_modal_create_submit()}
	{onClose}
	onSubmit={handleSubmit}
>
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
</ProfileFormModal>
