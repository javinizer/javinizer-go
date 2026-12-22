<script lang="ts">
	import SettingsSection from '$lib/components/settings/SettingsSection.svelte';
	import FormSelect from '$lib/components/settings/FormSelect.svelte';
	import type { SettingsConfig } from '$lib/api/types';
	import * as m from '$lib/paraglide/messages';
	import { SUPPORTED_LOCALES } from '$lib/i18n/locale';

	interface Props {
		config: SettingsConfig;
		inputClass: string;
		selectClass: string;
	}

	let { config, inputClass, selectClass }: Props = $props();
</script>

<SettingsSection title={m.settings_webui_title()} description={m.settings_webui_desc()} defaultExpanded={false}>
	<div class="space-y-4">
		<FormSelect
			id="webui-default-review-view"
			label={m.settings_default_review_view()}
			description={m.settings_default_review_view_desc()}
			value={config.webui?.default_review_view || 'grid-poster'}
			{selectClass}
			wrapperClass=""
			options={[
				{ value: 'grid-poster', label: m.settings_review_view_grid_poster() },
				{ value: 'grid-cover', label: m.settings_review_view_grid_cover() },
				{ value: 'detail', label: m.settings_review_view_detail() },
			]}
			onchange={(v) => { (config.webui ??= {}).default_review_view = v; }}
		/>
		<FormSelect
			id="webui-language"
			label={m.settings_language()}
			description={m.settings_language_desc()}
			value={config.ui?.language || 'auto'}
			{selectClass}
			wrapperClass=""
			options={SUPPORTED_LOCALES.map((l) => ({ value: l.tag, label: l.selfName }))}
			onchange={(v) => { (config.ui ??= { language: 'auto' }).language = v; }}
		/>
	</div>
</SettingsSection>
