<script lang="ts">
	import * as m from '$lib/paraglide/messages';
	import { untrack } from 'svelte';
	import SettingsSection from '$lib/components/settings/SettingsSection.svelte';
	import SettingsSubsection from '$lib/components/settings/SettingsSubsection.svelte';
	import FormSelect from '$lib/components/settings/FormSelect.svelte';
	import type { SettingsConfig } from '$lib/api/types';

	interface Props {
		config: SettingsConfig;
		inputClass: string;
		selectClass: string;
	}

	let { config, inputClass, selectClass }: Props = $props();
	let logging = $derived(config.logging);

	function coerceToInt(value: string | number): number {
		const num = typeof value === 'number' ? value : parseInt(value, 10);
		return isNaN(num) || num < 0 ? 0 : num;
	}

	$effect(() => {
		if (!config) return;
		untrack(() => {
			if (!config.logging) config.logging = {};
			config.logging.level ??= 'info';
			config.logging.format ??= 'text';
			config.logging.output ??= 'stdout';
			config.logging.max_size_mb ??= 0;
			config.logging.max_backups ??= 0;
			config.logging.max_age_days ??= 0;
			config.logging.compress ??= false;
		});
	});

	const rotationFields = [
		{ id: 'log-max-size', key: 'max_size_mb' as const, label: m.settings_logging_max_size_label, desc: m.settings_logging_max_size_desc, placeholder: '10' },
		{ id: 'log-max-backups', key: 'max_backups' as const, label: m.settings_logging_max_backups_label, desc: m.settings_logging_max_backups_desc, placeholder: '5' },
		{ id: 'log-max-age', key: 'max_age_days' as const, label: m.settings_logging_max_age_label, desc: m.settings_logging_max_age_desc, placeholder: '0' },
	];
</script>

<SettingsSection title={m.settings_logging_title()} description={m.settings_logging_desc()} defaultExpanded={false}>
	<div class="space-y-4">
		<FormSelect
			id="log-level"
			label={m.settings_logging_level_label()}
			value={logging.level ?? 'info'}
			{selectClass}
			wrapperClass=""
			options={[
				{ value: 'debug', label: m.settings_logging_level_debug() },
				{ value: 'info', label: m.settings_logging_level_info() },
				{ value: 'warn', label: m.settings_logging_level_warn() },
				{ value: 'error', label: m.settings_logging_level_error() },
			]}
			onchange={(v) => { logging.level = v; }}
		/>
		<FormSelect
			id="log-format"
			label={m.settings_logging_format_label()}
			value={logging.format ?? 'text'}
			{selectClass}
			wrapperClass=""
			options={[
				{ value: 'text', label: m.settings_logging_format_text() },
				{ value: 'json', label: m.settings_logging_format_json() },
			]}
			onchange={(v) => { logging.format = v; }}
		/>
		<div>
			<label class="block text-sm font-medium mb-2" for="log-output">{m.settings_logging_output_label()}</label>
			<input id="log-output" type="text" bind:value={logging.output} class={inputClass} placeholder={m.settings_logging_output_placeholder()} />
			<p class="text-xs text-muted-foreground mt-1">{m.settings_logging_output_desc()}</p>
		</div>

		<SettingsSubsection title={m.settings_logging_rotation_subsection()} description={m.settings_logging_rotation_desc()}>
			<div class="space-y-4">
				{#each rotationFields as f (f.id)}
					<div>
						<label class="block text-sm font-medium mb-2" for={f.id}>{f.label()}</label>
						<input
							id={f.id}
							type="number"
							value={logging[f.key]}
							oninput={(e) => { logging[f.key] = coerceToInt((e.target as HTMLInputElement).value); }}
							class={inputClass}
							min="0"
							placeholder={f.placeholder}
						/>
						<p class="text-xs text-muted-foreground mt-1">{f.desc()}</p>
					</div>
				{/each}
				<div class="flex items-center gap-2">
					<input id="log-compress" type="checkbox" bind:checked={logging.compress} class="w-4 h-4" />
					<label class="text-sm font-medium" for="log-compress">{m.settings_logging_compress_label()}</label>
				</div>
			</div>
		</SettingsSubsection>
	</div>
</SettingsSection>
