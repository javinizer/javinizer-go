<script lang="ts">
	import * as m from '$lib/paraglide/messages';
	import Card from '$lib/components/ui/Card.svelte';
	import PathInput from '$lib/components/PathInput.svelte';
	import type { ProfileSectionName } from '$lib/api/types';

	interface Props {
		name: string;
		slug: string;
		description: string;
		sourceDir: string;
		destinationDir: string;
		overriddenSections: ProfileSectionName[];
		inputClass: string;
		onNameChange: (value: string) => void;
		onSlugChange: (value: string) => void;
		onDescriptionChange: (value: string) => void;
		onSourceDirChange: (value: string) => void;
		onDestinationDirChange: (value: string) => void;
	}

	let {
		name,
		slug,
		description,
		sourceDir,
		destinationDir,
		overriddenSections,
		inputClass,
		onNameChange,
		onSlugChange,
		onDescriptionChange,
		onSourceDirChange,
		onDestinationDirChange
	}: Props = $props();

	function sectionLabel(section: ProfileSectionName): string {
		switch (section) {
			case 'file_matching':
				return m.profile_section_file_matching();
			case 'metadata':
				return m.profile_section_metadata();
			case 'output':
				return m.profile_section_output();
			case 'scrapers':
				return m.profile_section_scrapers();
		}
	}
</script>

<Card class="p-6 space-y-4">
	<div>
		<h2 class="text-lg font-semibold text-foreground">{m.settings_profile_basics_title()}</h2>
		<p class="text-sm text-muted-foreground mt-1">{m.settings_profile_basics_desc()}</p>
	</div>

	<div class="grid grid-cols-1 md:grid-cols-2 gap-4">
		<div>
			<label for="profile-name" class="block text-sm font-medium mb-1">
				{m.settings_profile_name_label()}
			</label>
			<input
				id="profile-name"
				type="text"
				value={name}
				oninput={(e) => onNameChange(e.currentTarget.value)}
				placeholder={m.settings_profile_name_placeholder()}
				class={inputClass}
			/>
		</div>

		<div>
			<label for="profile-slug" class="block text-sm font-medium mb-1">
				{m.settings_profile_slug_label()}
			</label>
			<input
				id="profile-slug"
				type="text"
				value={slug}
				oninput={(e) => onSlugChange(e.currentTarget.value)}
				placeholder={m.settings_profile_slug_placeholder()}
				class="{inputClass} font-mono"
			/>
		</div>
	</div>

	<div>
		<label for="profile-description" class="block text-sm font-medium mb-1">
			{m.settings_profile_description_label()}
		</label>
		<input
			id="profile-description"
			type="text"
			value={description}
			oninput={(e) => onDescriptionChange(e.currentTarget.value)}
			placeholder={m.settings_profile_description_placeholder()}
			class={inputClass}
		/>
	</div>

	<div class="grid grid-cols-1 md:grid-cols-2 gap-4">
		<div>
			<label for="profile-source-dir" class="block text-sm font-medium mb-1">
				{m.settings_profile_source_dir_label()}
			</label>
			<PathInput
				id="profile-source-dir"
				value={sourceDir}
				onchange={onSourceDirChange}
				scope="configure"
				placeholder={m.settings_profile_source_dir_placeholder()}
			/>
		</div>

		<div>
			<label for="profile-destination-dir" class="block text-sm font-medium mb-1">
				{m.settings_profile_destination_dir_label()}
			</label>
			<PathInput
				id="profile-destination-dir"
				value={destinationDir}
				onchange={onDestinationDirChange}
				scope="configure"
				placeholder={m.settings_profile_destination_dir_placeholder()}
			/>
		</div>
	</div>

	<div class="pt-2 border-t border-border">
		<p class="text-sm font-medium mb-2">{m.settings_profile_overridden_sections_label()}</p>
		{#if overriddenSections.length > 0}
			<div class="flex flex-wrap gap-2">
				{#each overriddenSections as section (section)}
					<span class="inline-flex items-center rounded-full border border-primary/30 bg-primary/10 px-2.5 py-0.5 text-xs font-medium text-primary">
						{sectionLabel(section)}
					</span>
				{/each}
			</div>
		{:else}
			<p class="text-xs text-muted-foreground">{m.settings_profile_no_overrides_yet()}</p>
		{/if}
	</div>
</Card>
