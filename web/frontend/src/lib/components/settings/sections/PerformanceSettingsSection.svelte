<script lang="ts">
	import * as m from '$lib/paraglide/messages';
	import SettingsSection from '$lib/components/settings/SettingsSection.svelte';
	import type { SettingsConfig } from '$lib/api/types';

	interface Props {
		config: SettingsConfig;
		inputClass: string;
		selectClass: string;
	}

	let { config, inputClass, selectClass }: Props = $props();

	const fields = [
		{ id: 'max-workers', key: 'max_workers' as const, label: m.settings_performance_max_workers_label, desc: m.settings_performance_max_workers_desc, min: 1, max: 20 },
		{ id: 'worker-timeout', key: 'worker_timeout' as const, label: m.settings_performance_worker_timeout_label, desc: undefined, min: 5, max: 600 },
		{ id: 'buffer-size', key: 'buffer_size' as const, label: m.settings_performance_buffer_size_label, desc: m.settings_performance_buffer_size_desc, min: 10, max: 1000 },
		{ id: 'update-interval', key: 'update_interval' as const, label: m.settings_performance_update_interval_label, desc: m.settings_performance_update_interval_desc, min: 50, max: 1000 },
	];
</script>

<SettingsSection title={m.settings_performance_title()} description={m.settings_performance_desc()} defaultExpanded={false}>
	<div class="space-y-4">
		{#each fields as f (f.id)}
			<div>
				<label class="block text-sm font-medium mb-2" for={f.id}>{f.label()}</label>
				<input id={f.id} type="number" bind:value={config.performance[f.key]} class={inputClass} min={f.min} max={f.max} />
				{#if f.desc}
					<p class="text-xs text-muted-foreground mt-1">{f.desc()}</p>
				{/if}
			</div>
		{/each}
	</div>
</SettingsSection>
