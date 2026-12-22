<script lang="ts">
	import * as m from '$lib/paraglide/messages';
	import { slide } from 'svelte/transition';
	import SettingsSection from '$lib/components/settings/SettingsSection.svelte';
	import SettingsSubsection from '$lib/components/settings/SettingsSubsection.svelte';
	import FormToggle from '$lib/components/settings/FormToggle.svelte';
	import FormNumberInput from '$lib/components/settings/FormNumberInput.svelte';
	import FormTextInput from '$lib/components/settings/FormTextInput.svelte';
	import type { BrowserConfig, SettingsConfig } from '$lib/api/types';

	interface Props {
		config: SettingsConfig;
		inputClass: string;
		selectClass: string;
		onChange: (path: string, value: unknown) => void;
	}

	let { config, inputClass, selectClass, onChange }: Props = $props();

	const BROWSER_DEFAULTS: BrowserConfig = {
		enabled: false,
		binary_path: '',
		timeout: 30,
		max_retries: 3,
		headless: true,
		stealth_mode: true,
		window_width: 1920,
		window_height: 1080,
		slow_mo: 0,
		block_images: true,
		block_css: false,
		user_agent: '',
		debug_visible: false,
	};

	const val = <K extends keyof BrowserConfig>(key: K): NonNullable<BrowserConfig[K]> =>
		(config.scrapers?.browser?.[key] ?? BROWSER_DEFAULTS[key]) as NonNullable<BrowserConfig[K]>;
	const set = (key: keyof BrowserConfig) => (v: unknown) => onChange(`scrapers.browser.${key}`, v);
	const browserEnabled = $derived(config.scrapers?.browser?.enabled ?? false);

	const perfToggles: { key: 'headless' | 'stealth_mode' | 'block_images' | 'block_css'; id: string; label: () => string; desc: () => string }[] = [
		{ key: 'headless', id: 'browser-headless', label: m.settings_browser_headless_label, desc: m.settings_browser_headless_desc },
		{ key: 'stealth_mode', id: 'browser-stealth-mode', label: m.settings_browser_stealth_label, desc: m.settings_browser_stealth_desc },
		{ key: 'block_images', id: 'browser-block-images', label: m.settings_browser_block_images_label, desc: m.settings_browser_block_images_desc },
		{ key: 'block_css', id: 'browser-block-css', label: m.settings_browser_block_css_label, desc: m.settings_browser_block_css_desc },
	];
</script>

<SettingsSection title={m.settings_browser_title()} description={m.settings_browser_desc()} defaultExpanded={false}>
	<SettingsSubsection title={m.settings_browser_general()}>
		<FormToggle
			id="browser-enabled"
			label={m.settings_browser_enable_label()}
			description={m.settings_browser_enable_desc()}
			checked={val('enabled')}
			onchange={set('enabled')}
		/>
	</SettingsSubsection>

	{#if browserEnabled}
		<div transition:slide={{ duration: 200 }}>
			<SettingsSubsection title={m.settings_browser_config()}>
				<fieldset class="space-y-0">
					<FormTextInput
						id="browser-binary-path"
						label={m.settings_browser_binary_path_label()}
						description={m.settings_browser_binary_path_desc()}
						value={val('binary_path')}
						placeholder="/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
						onchange={set('binary_path')}
					/>
					<div class="grid grid-cols-1 md:grid-cols-2 gap-4 py-4 border-b border-border">
						<FormNumberInput id="browser-timeout" label={m.settings_browser_timeout_label()} description={m.settings_browser_timeout_desc()} value={val('timeout')} min={1} max={300} unit={m.common_unit_seconds()} onchange={set('timeout')} />
						<FormNumberInput id="browser-max-retries" label={m.settings_browser_max_retries_label()} description={m.settings_browser_max_retries_desc()} value={val('max_retries')} min={0} max={10} onchange={set('max_retries')} />
					</div>
					<div class="grid grid-cols-1 md:grid-cols-2 gap-4 py-4 border-b border-border">
						<FormNumberInput id="browser-window-width" label={m.settings_browser_window_width_label()} description={m.settings_browser_window_width_desc()} value={val('window_width')} min={640} max={3840} unit={m.common_unit_px()} onchange={set('window_width')} />
						<FormNumberInput id="browser-window-height" label={m.settings_browser_window_height_label()} description={m.settings_browser_window_height_desc()} value={val('window_height')} min={480} max={2160} unit={m.common_unit_px()} onchange={set('window_height')} />
					</div>
					<FormTextInput id="browser-user-agent" label={m.settings_browser_user_agent_label()} description={m.settings_browser_user_agent_desc()} value={val('user_agent')} placeholder="Mozilla/5.0..." onchange={set('user_agent')} />
				</fieldset>
			</SettingsSubsection>

			<SettingsSubsection title={m.settings_browser_perf()}>
				<fieldset class="space-y-0">
					{#each perfToggles as t (t.key)}
						<FormToggle id={t.id} label={t.label()} description={t.desc()} checked={val(t.key)} onchange={set(t.key)} />
					{/each}
				</fieldset>
			</SettingsSubsection>

			<SettingsSubsection title={m.settings_browser_debug()}>
				<fieldset class="space-y-0">
					<FormNumberInput id="browser-slow-mo" label={m.settings_browser_slow_mo_label()} description={m.settings_browser_slow_mo_desc()} value={val('slow_mo')} min={0} max={5000} unit={m.common_unit_ms()} onchange={set('slow_mo')} />
					<FormToggle id="browser-debug-visible" label={m.settings_browser_debug_visible_label()} description={m.settings_browser_debug_visible_desc()} checked={val('debug_visible')} onchange={set('debug_visible')} />
				</fieldset>
			</SettingsSubsection>
		</div>
	{/if}
</SettingsSection>
