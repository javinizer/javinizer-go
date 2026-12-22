<script lang="ts">
	import * as m from '$lib/paraglide/messages';
	import type { Snippet } from 'svelte';
	import SettingsSection from '$lib/components/settings/SettingsSection.svelte';
	import SettingsSubsection from '$lib/components/settings/SettingsSubsection.svelte';
	import FormCommaListInput from '$lib/components/settings/FormCommaListInput.svelte';
	import FormSelect from '$lib/components/settings/FormSelect.svelte';
	import FormToggle from '$lib/components/settings/FormToggle.svelte';
	import type { SettingsConfig } from '$lib/api/types';

	interface Props {
		config: SettingsConfig;
		selectClass: string;
		badgeText?: string;
		headerActions?: Snippet;
	}

	let { config, selectClass, badgeText, headerActions }: Props = $props();

	function ensureMetadata() {
		if (!config.metadata) config.metadata = {};
		return config.metadata;
	}

	function ensureActressDb() {
		const meta = ensureMetadata();
		if (!meta.actress_database) meta.actress_database = {};
		return meta.actress_database;
	}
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
			onchange={(val) => { ensureActressDb().enabled = val; }}
		/>
		<FormToggle
			id="profile-actress-db-auto-add"
			label={m.settings_database_actress_auto_add_label()}
			description={m.settings_database_actress_auto_add_desc()}
			checked={config.metadata?.actress_database?.auto_add ?? false}
			onchange={(val) => { ensureActressDb().auto_add = val; }}
		/>
		<FormToggle
			id="profile-actress-db-convert-alias"
			label={m.settings_database_actress_convert_alias_label()}
			description={m.settings_database_actress_convert_alias_desc()}
			checked={config.metadata?.actress_database?.convert_alias ?? false}
			onchange={(val) => { ensureActressDb().convert_alias = val; }}
		/>
		<FormSelect
			id="profile-collision-policy"
			label={m.settings_profile_collision_policy_label()}
			value={config.metadata?.actress_database?.collision_policy || 'block'}
			{selectClass}
			wrapperClass="py-4 border-b border-border last:border-0"
			options={[
				{ value: 'block', label: m.settings_profile_collision_policy_block() },
				{ value: 'auto_keep', label: m.settings_profile_collision_policy_auto_keep() },
				{ value: 'auto_alias', label: m.settings_profile_collision_policy_auto_alias() },
			]}
			onchange={(v) => { ensureActressDb().collision_policy = v; }}
		/>
	</SettingsSubsection>

	<SettingsSubsection title={m.settings_database_tag_subsection()}>
		<FormToggle
			id="profile-tag-db-enabled"
			label={m.settings_database_tag_enable_label()}
			description={m.settings_database_tag_enable_desc()}
			checked={config.metadata?.tag_database?.enabled ?? false}
			onchange={(val) => {
				const meta = ensureMetadata();
				if (!meta.tag_database) meta.tag_database = {};
				meta.tag_database.enabled = val;
			}}
		/>
	</SettingsSubsection>

	<SettingsSubsection title={m.settings_database_advanced_subsection()}>
		<FormCommaListInput
			id="profile-ignore-genres"
			resetKey={config}
			label={m.settings_database_ignore_genres_label()}
			description={m.settings_database_ignore_genres_desc()}
			value={config.metadata?.ignore_genres}
			placeholder={m.settings_database_ignore_genres_placeholder()}
			onchange={(val) => { ensureMetadata().ignore_genres = val; }}
		/>
		<FormCommaListInput
			id="profile-required-fields"
			resetKey={config}
			label={m.settings_database_required_fields_label()}
			description={m.settings_database_required_fields_desc()}
			value={config.metadata?.required_fields}
			placeholder={m.settings_database_required_fields_placeholder()}
			onchange={(val) => { ensureMetadata().required_fields = val; }}
		/>
	</SettingsSubsection>
</SettingsSection>
