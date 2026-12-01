<script lang="ts">
	import * as m from '$lib/paraglide/messages';
	import type { Snippet } from 'svelte';
	import SettingsSection from '$lib/components/settings/SettingsSection.svelte';
	import SettingsSubsection from '$lib/components/settings/SettingsSubsection.svelte';
	import FormTextInput from '$lib/components/settings/FormTextInput.svelte';
	import FormToggle from '$lib/components/settings/FormToggle.svelte';
	import type { SettingsConfig } from '$lib/api/types';

	interface Props {
		config: SettingsConfig;
		selectClass: string;
		badgeText?: string;
		headerActions?: Snippet;
	}

	let { config, selectClass, badgeText, headerActions }: Props = $props();
</script>

<SettingsSection
	title={m.settings_profile_metadata_rules_title()}
	description={m.settings_profile_metadata_rules_desc()}
	defaultExpanded={false}
	{badgeText}
	{headerActions}
>
	<SettingsSubsection title={m.settings_database_actress_subsection()}>
		<FormToggle
			id="profile-actress-db-enabled"
			label={m.settings_profile_actress_db_enable_label()}
			description={m.settings_profile_actress_db_enable_desc()}
			checked={config.metadata?.actress_database?.enabled ?? true}
			onchange={(val) => {
				if (!config.metadata) config.metadata = {};
				if (!config.metadata.actress_database) config.metadata.actress_database = {};
				config.metadata.actress_database.enabled = val;
			}}
		/>

		<FormToggle
			id="profile-actress-db-auto-add"
			label={m.settings_database_actress_auto_add_label()}
			description={m.settings_database_actress_auto_add_desc()}
			checked={config.metadata?.actress_database?.auto_add ?? false}
			onchange={(val) => {
				if (!config.metadata) config.metadata = {};
				if (!config.metadata.actress_database) config.metadata.actress_database = {};
				config.metadata.actress_database.auto_add = val;
			}}
		/>

		<FormToggle
			id="profile-actress-db-convert-alias"
			label={m.settings_database_actress_convert_alias_label()}
			description={m.settings_database_actress_convert_alias_desc()}
			checked={config.metadata?.actress_database?.convert_alias ?? false}
			onchange={(val) => {
				if (!config.metadata) config.metadata = {};
				if (!config.metadata.actress_database) config.metadata.actress_database = {};
				config.metadata.actress_database.convert_alias = val;
			}}
		/>

		<div class="py-4 border-b border-border last:border-0">
			<label class="block text-sm font-medium mb-2" for="profile-collision-policy">
				{m.settings_profile_collision_policy_label()}
			</label>
			<select
				id="profile-collision-policy"
				value={config.metadata?.actress_database?.collision_policy || 'block'}
				onchange={(e) => {
					if (!config.metadata) config.metadata = {};
					if (!config.metadata.actress_database) config.metadata.actress_database = {};
					config.metadata.actress_database.collision_policy = e.currentTarget.value;
				}}
				class={selectClass}
			>
				<option value="block">{m.settings_profile_collision_policy_block()}</option>
				<option value="auto_keep">{m.settings_profile_collision_policy_auto_keep()}</option>
				<option value="auto_alias">{m.settings_profile_collision_policy_auto_alias()}</option>
			</select>
		</div>
	</SettingsSubsection>

	<SettingsSubsection title={m.settings_database_tag_subsection()}>
		<FormToggle
			id="profile-tag-db-enabled"
			label={m.settings_database_tag_enable_label()}
			description={m.settings_database_tag_enable_desc()}
			checked={config.metadata?.tag_database?.enabled ?? false}
			onchange={(val) => {
				if (!config.metadata) config.metadata = {};
				if (!config.metadata.tag_database) config.metadata.tag_database = {};
				config.metadata.tag_database.enabled = val;
			}}
		/>
	</SettingsSubsection>

	<SettingsSubsection title={m.settings_database_advanced_subsection()}>
		<FormTextInput
			id="profile-ignore-genres"
			label={m.settings_database_ignore_genres_label()}
			description={m.settings_database_ignore_genres_desc()}
			value={config.metadata?.ignore_genres?.join(', ') ?? ''}
			placeholder={m.settings_database_ignore_genres_placeholder()}
			onchange={(val) => {
				if (!config.metadata) config.metadata = {};
				config.metadata.ignore_genres = val
					.split(',')
					.map((s) => s.trim())
					.filter((s) => s.length > 0);
			}}
		/>

		<FormTextInput
			id="profile-required-fields"
			label={m.settings_database_required_fields_label()}
			description={m.settings_database_required_fields_desc()}
			value={config.metadata?.required_fields?.join(', ') ?? ''}
			placeholder={m.settings_database_required_fields_placeholder()}
			onchange={(val) => {
				if (!config.metadata) config.metadata = {};
				config.metadata.required_fields = val
					.split(',')
					.map((s) => s.trim())
					.filter((s) => s.length > 0);
			}}
		/>
	</SettingsSubsection>
</SettingsSection>
