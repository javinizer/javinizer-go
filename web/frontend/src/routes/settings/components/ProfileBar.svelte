<script lang="ts">
	import * as m from '$lib/paraglide/messages';
	import { Plus, Copy, Upload, Download, Trash2 } from 'lucide-svelte';
	import Button from '$lib/components/ui/Button.svelte';
	import Card from '$lib/components/ui/Card.svelte';
	import type { ProfileResponse } from '$lib/api/types';

	interface Props {
		profiles: ProfileResponse[];
		selectedProfileId: string;
		isCustomProfile: boolean;
		selectClass: string;
		loading?: boolean;
		saving?: boolean;
		onSelect: (id: string) => void;
		onCreate: () => void;
		onDuplicate: () => void;
		onImport: () => void;
		onExport: () => void;
		onDelete: () => void;
	}

	let {
		profiles,
		selectedProfileId,
		isCustomProfile,
		selectClass,
		loading = false,
		saving = false,
		onSelect,
		onCreate,
		onDuplicate,
		onImport,
		onExport,
		onDelete
	}: Props = $props();
</script>

<Card class="p-4">
	<div class="flex flex-col gap-3 lg:flex-row lg:items-center lg:justify-between">
		<div class="flex flex-col sm:flex-row sm:items-center gap-2 sm:gap-3 flex-1 min-w-0">
			<label for="settings-profile-select" class="text-sm font-medium whitespace-nowrap">
				{m.settings_profile_label()}
			</label>
			<select
				id="settings-profile-select"
				value={selectedProfileId}
				onchange={(e) => onSelect(e.currentTarget.value)}
				disabled={loading || saving}
				class="{selectClass} sm:max-w-xs"
			>
				<option value="default">{m.profile_default_option()}</option>
				{#each profiles as profile (profile.id)}
					<option value={profile.id}>{profile.name}</option>
				{/each}
			</select>
		</div>

		<div class="flex flex-wrap items-center gap-2">
			<Button variant="outline" size="sm" onclick={onCreate} disabled={loading || saving}>
				{#snippet children()}
					<Plus class="h-4 w-4 mr-1" />
					{m.settings_profile_new()}
				{/snippet}
			</Button>
			<Button
				variant="outline"
				size="sm"
				onclick={onDuplicate}
				disabled={loading || saving || profiles.length === 0}
			>
				{#snippet children()}
					<Copy class="h-4 w-4 mr-1" />
					{m.settings_profile_duplicate()}
				{/snippet}
			</Button>
			<Button variant="outline" size="sm" onclick={onImport} disabled={loading || saving}>
				{#snippet children()}
					<Upload class="h-4 w-4 mr-1" />
					{m.settings_profile_import_yaml()}
				{/snippet}
			</Button>

			{#if isCustomProfile}
				<Button variant="outline" size="sm" onclick={onExport} disabled={loading || saving}>
					{#snippet children()}
						<Download class="h-4 w-4 mr-1" />
						{m.settings_profile_export_yaml()}
					{/snippet}
				</Button>
				<Button variant="destructive" size="sm" onclick={onDelete} disabled={loading || saving}>
					{#snippet children()}
						<Trash2 class="h-4 w-4 mr-1" />
						{m.settings_profile_delete()}
					{/snippet}
				</Button>
			{/if}
		</div>
	</div>
</Card>
