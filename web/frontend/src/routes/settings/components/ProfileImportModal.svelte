<script lang="ts">
	import * as m from '$lib/paraglide/messages';
	import { untrack } from 'svelte';
	import { getErrorMessage } from '$lib/utils';
	import ProfileFormModal from './ProfileFormModal.svelte';

	interface Props {
		open: boolean;
		inputClass: string;
		onClose: () => void;
		onSubmit: (yaml: string) => Promise<void>;
	}

	let { open, inputClass, onClose, onSubmit }: Props = $props();

	let yamlText = $state('');
	let submitting = $state(false);
	let error = $state<string | null>(null);
	let wasOpen = false;

	$effect(() => {
		if (open && !wasOpen) {
			untrack(() => {
				yamlText = '';
				error = null;
				submitting = false;
			});
		}
		wasOpen = open;
	});

	async function readFileText(file: File): Promise<string> {
		if (typeof file.text === 'function') {
			return file.text();
		}
		return new Promise((resolve, reject) => {
			const reader = new FileReader();
			reader.onload = () => resolve(typeof reader.result === 'string' ? reader.result : '');
			reader.onerror = () => reject(reader.error ?? new Error('Failed to read file'));
			reader.readAsText(file);
		});
	}

	async function handleFileChange(event: Event) {
		const input = event.currentTarget as HTMLInputElement;
		const file = input.files?.[0];
		if (!file) return;
		try {
			yamlText = await readFileText(file);
			error = null;
		} catch (err) {
			error = getErrorMessage(err, String(err));
		}
	}

	async function handleSubmit(event: SubmitEvent) {
		event.preventDefault();
		if (!yamlText.trim()) {
			error = m.settings_profile_yaml_required();
			return;
		}
		submitting = true;
		error = null;
		try {
			await onSubmit(yamlText);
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
	titleId="profile-import-modal-title"
	title={m.settings_profile_modal_import_title()}
	{submitting}
	{error}
	submitLabel={submitting
		? m.settings_profile_modal_importing()
		: m.settings_profile_modal_import_submit()}
	{onClose}
	onSubmit={handleSubmit}
>
	<p class="text-sm text-muted-foreground">
		{m.settings_profile_modal_import_desc()}
	</p>

	<div>
		<label for="profile-import-file" class="block text-sm font-medium mb-1">
			{m.settings_profile_modal_import_file_label()}
		</label>
		<input
			id="profile-import-file"
			type="file"
			accept=".yaml,.yml,application/x-yaml,text/yaml"
			onchange={handleFileChange}
			disabled={submitting}
			class="block w-full text-sm text-muted-foreground file:mr-4 file:py-2 file:px-3 file:rounded-md file:border file:border-input file:text-sm file:font-medium file:bg-background file:text-foreground hover:file:bg-accent"
		/>
	</div>

	<div>
		<label for="profile-import-yaml" class="block text-sm font-medium mb-1">
			{m.settings_profile_modal_import_yaml_label()}
		</label>
		<textarea
			id="profile-import-yaml"
			rows={10}
			bind:value={yamlText}
			disabled={submitting}
			class="{inputClass} font-mono text-xs"
		></textarea>
	</div>
</ProfileFormModal>
