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
			aria-labelledby="profile-import-modal-title"
		>
			<Card class="w-full">
				<div class="flex items-center justify-between p-6 border-b border-border">
					<h2 id="profile-import-modal-title" class="text-lg font-semibold">
						{m.settings_profile_modal_import_title()}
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
						<p class="text-sm text-muted-foreground">
							{m.settings_profile_modal_import_desc()}
						</p>

						{#if error}
							<div class="bg-destructive/10 border border-destructive text-destructive px-3 py-2 rounded-md text-sm flex items-start gap-2">
								<CircleAlert class="h-4 w-4 mt-0.5 shrink-0" />
								<span>{error}</span>
							</div>
						{/if}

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
									? m.settings_profile_modal_importing()
									: m.settings_profile_modal_import_submit()}
							{/snippet}
						</Button>
					</div>
				</form>
			</Card>
		</div>
	</div>
{/if}
