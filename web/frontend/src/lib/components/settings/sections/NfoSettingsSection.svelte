<script lang="ts">
	import * as m from '$lib/paraglide/messages';
	import SettingsSection from '$lib/components/settings/SettingsSection.svelte';
	import SettingsSubsection from '$lib/components/settings/SettingsSubsection.svelte';
	import FormCommaListInput from '$lib/components/settings/FormCommaListInput.svelte';
	import FormTemplateInput from '$lib/components/settings/FormTemplateInput.svelte';
	import FormTextInput from '$lib/components/settings/FormTextInput.svelte';
	import FormToggle from '$lib/components/settings/FormToggle.svelte';
	import type { Snippet } from 'svelte';
	import type { NFOConfig, SettingsConfig } from '$lib/api/types';

	interface Props {
		config: SettingsConfig;
		badgeText?: string;
		headerActions?: Snippet;
	}

	let { config, badgeText, headerActions }: Props = $props();
	const nfoEnabled = $derived(config?.metadata?.nfo?.enabled ?? true);

	function ensureNfo() {
		if (!config.metadata.nfo) config.metadata.nfo = {};
		return config.metadata.nfo;
	}

	const NFO_TITLE_TEMPLATE_TAGS = [
		'<ID>', '<TITLE>', '<ORIGINALTITLE>', '<STUDIO>', '<MAKER>', '<LABEL>',
		'<SERIES>', '<SET>', '<DIRECTOR>', '<YEAR>', '<RELEASEDATE>', '<RUNTIME>',
		'<RATING>', '<ACTORS>', '<ACTRESS>', '<GENRES>',
	];

	type NfoBoolKey = { [K in keyof NFOConfig]-?: NFOConfig[K] extends boolean | undefined ? K : never }[keyof NFOConfig];
</script>

{#snippet nfoToggle(key: NfoBoolKey, label: string, description: string, def = false)}
	<FormToggle
		{label}
		{description}
		checked={config.metadata.nfo?.[key] ?? def}
		onchange={(val) => {
			ensureNfo()[key] = val;
		}}
	/>
{/snippet}

<SettingsSection title={m.settings_nfo_title()} description={m.settings_nfo_desc()} defaultExpanded={false} {badgeText} {headerActions}>
	<SettingsSubsection title={m.settings_nfo_basic_subsection()}>
		{@render nfoToggle('enabled', m.settings_nfo_enable_label(), m.settings_nfo_enable_desc(), true)}

		<fieldset disabled={!nfoEnabled} class={`space-y-0 ${!nfoEnabled ? 'opacity-60' : ''}`}>
			{@render nfoToggle('per_file', m.settings_nfo_per_file_label(), m.settings_nfo_per_file_desc())}
			<FormTemplateInput
				label={m.settings_nfo_display_title_label()}
				description={m.settings_nfo_display_title_desc()}
				value={config.metadata.nfo?.display_title ?? '[<ID>] <TITLE>'}
				placeholder="[<ID>] <TITLE>"
				showTagList={true}
				tags={NFO_TITLE_TEMPLATE_TAGS}
				onchange={(val) => { ensureNfo().display_title = val; }}
			/>
			<FormTemplateInput
				label={m.settings_nfo_filename_template_label()}
				description={m.settings_nfo_filename_template_desc()}
				value={config.metadata.nfo?.filename_template ?? '<ID>'}
				placeholder="<ID>"
				onchange={(val) => { ensureNfo().filename_template = val; }}
			/>
		</fieldset>
	</SettingsSubsection>

	<SettingsSubsection title={m.settings_nfo_actress_subsection()}>
		<fieldset disabled={!nfoEnabled} class={`space-y-0 ${!nfoEnabled ? 'opacity-60' : ''}`}>
			{@render nfoToggle('first_name_order', m.settings_nfo_first_name_order_label(), m.settings_nfo_first_name_order_desc())}
			{@render nfoToggle('actress_language_ja', m.settings_nfo_japanese_actress_label(), m.settings_nfo_japanese_actress_desc())}

			<FormToggle
				label={m.settings_nfo_unknown_fallback_label()}
				description={m.settings_nfo_unknown_fallback_desc()}
				checked={config.metadata.nfo?.unknown_actress_mode === 'fallback'}
				onchange={(val) => { ensureNfo().unknown_actress_mode = val ? 'fallback' : 'skip'; }}
			/>

			{#if config.metadata.nfo?.unknown_actress_mode === 'fallback'}
				<FormTextInput
					label={m.settings_nfo_unknown_text_label()}
					description={m.settings_nfo_unknown_text_desc()}
					value={config.metadata.nfo?.unknown_actress_text ?? 'Unknown'}
					placeholder={m.settings_nfo_unknown_text_placeholder()}
					onchange={(val) => { ensureNfo().unknown_actress_text = val; }}
				/>
			{/if}

			{@render nfoToggle('actress_as_tag', m.settings_nfo_actress_as_tag_label(), m.settings_nfo_actress_as_tag_desc())}
			{@render nfoToggle('add_generic_role', m.settings_nfo_generic_role_label(), m.settings_nfo_generic_role_desc())}
			{@render nfoToggle('alt_name_role', m.settings_nfo_alt_name_role_label(), m.settings_nfo_alt_name_role_desc())}
			{@render nfoToggle('use_credited_name', m.settings_nfo_credited_name_label(), m.settings_nfo_credited_name_desc())}
		</fieldset>
	</SettingsSubsection>

	<SettingsSubsection title={m.settings_nfo_media_subsection()}>
		<fieldset disabled={!nfoEnabled} class={`space-y-0 ${!nfoEnabled ? 'opacity-60' : ''}`}>
			{@render nfoToggle('include_stream_details', m.settings_nfo_stream_details_label(), m.settings_nfo_stream_details_desc())}
			{@render nfoToggle('include_fanart', m.settings_nfo_fanart_label(), m.settings_nfo_fanart_desc(), true)}
			{@render nfoToggle('include_actress_images', m.settings_nfo_actress_images_label(), m.settings_nfo_actress_images_desc(), true)}
			{@render nfoToggle('include_trailer', m.settings_nfo_trailer_label(), m.settings_nfo_trailer_desc(), true)}
			<FormTextInput
				label={m.settings_nfo_rating_source_label()}
				description={m.settings_nfo_rating_source_desc()}
				value={config.metadata.nfo?.rating_source ?? 'r18dev'}
				placeholder="r18dev"
				onchange={(val) => { ensureNfo().rating_source = val; }}
			/>
		</fieldset>
	</SettingsSubsection>

	<SettingsSubsection title={m.settings_nfo_advanced_subsection()}>
		<fieldset disabled={!nfoEnabled} class={`space-y-0 ${!nfoEnabled ? 'opacity-60' : ''}`}>
			{@render nfoToggle('include_originalpath', m.settings_nfo_original_path_label(), m.settings_nfo_original_path_desc())}
			<FormCommaListInput
				resetKey={config}
				as="template"
				label={m.settings_nfo_tag_template_label()}
				description={m.settings_nfo_tag_template_desc()}
				value={config.metadata?.nfo?.tag}
				defaultValue={['<SET>']}
				placeholder="<SET>"
				showTagList={true}
				clickableTags={false}
				onchange={(val) => { ensureNfo().tag = val; }}
			/>
			<FormTemplateInput
				label={m.settings_nfo_tagline_template_label()}
				description={m.settings_nfo_tagline_template_desc()}
				value={config.metadata.nfo?.tagline ?? ''}
				placeholder=""
				onchange={(val) => { ensureNfo().tagline = val; }}
			/>
			<FormCommaListInput
				resetKey={config}
				label={m.settings_nfo_credits_label()}
				description={m.settings_nfo_credits_desc()}
				value={config.metadata?.nfo?.credits}
				placeholder={m.settings_nfo_credits_placeholder()}
				onchange={(val) => { ensureNfo().credits = val; }}
			/>
		</fieldset>
	</SettingsSubsection>
</SettingsSection>
