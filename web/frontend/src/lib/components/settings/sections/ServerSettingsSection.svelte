<script lang="ts">
	import * as m from '$lib/paraglide/messages';
	import { onMount } from 'svelte';
	import { RefreshCw, ArrowUpCircle } from 'lucide-svelte';
	import SettingsSection from '$lib/components/settings/SettingsSection.svelte';
	import FormToggle from '$lib/components/settings/FormToggle.svelte';
	import FormNumberInput from '$lib/components/settings/FormNumberInput.svelte';
	import UpgradeAction from '$lib/components/UpgradeAction.svelte';
	import { apiClient } from '$lib/api/client';
	import { getErrorMessage } from '$lib/utils';
	import { toastStore } from '$lib/stores/toast';
	import type { VersionStatusResponse, SettingsConfig } from '$lib/api/types';

	interface Props {
		config: SettingsConfig;
		inputClass: string;
	selectClass: string;
	}

	let { config, inputClass, selectClass }: Props = $props();

	let versionStatus = $state<VersionStatusResponse | null>(null);
	let isCheckingVersion = $state(false);

	async function loadVersionStatus() {
		try {
			versionStatus = await apiClient.getVersionStatus();
		} catch {
			versionStatus = null;
		}
	}

	async function checkVersion() {
		isCheckingVersion = true;
		try {
			versionStatus = await apiClient.checkVersion();
			if (versionStatus.error) {
				toastStore.error(m.settings_server_version_check_failed({ error: versionStatus.error }));
			} else if (versionStatus.update_available) {
				toastStore.info(m.settings_server_update_available_toast({ version: versionStatus.latest }));
			} else {
				toastStore.success(m.settings_server_latest_version_toast());
			}
		} catch (e) {
			toastStore.error(m.settings_server_version_check_failed({ error: getErrorMessage(e, m.common_unknown_error()) }));
		} finally {
			isCheckingVersion = false;
		}
	}

	function sanitizeTempDir(value: string, trimTrailing = false): string {
		let sanitized = value.replace(/\.\.[\\/]/g, '').replace(/(^|[\\/])\.\.$/g, '$1');
		if (trimTrailing) {
			sanitized = sanitized.trim();
			if (sanitized.length > 1 && !/^[A-Za-z]:[\\/]$/.test(sanitized)) {
				sanitized = sanitized.replace(/[\\/]+$/, '');
			}
		}
		return sanitized;
	}

	function handleTempDirInput(e: Event) {
		const target = e.target as HTMLInputElement;
		config.system.temp_dir = sanitizeTempDir(target.value, false);
	}

	function handleTempDirBlur(e: Event) {
		const target = e.target as HTMLInputElement;
		config.system.temp_dir = sanitizeTempDir(target.value, true);
	}

	onMount(() => {
		loadVersionStatus();
	});
</script>

<SettingsSection title={m.settings_server_title()} description={m.settings_server_desc()} defaultExpanded={false}>
	<div class="space-y-4">
		<div class="p-3 bg-muted/30 rounded-lg border border-border">
			<div class="flex items-center justify-between gap-3 flex-wrap">
				<div class="flex items-center gap-2">
					<span class="text-sm font-medium">{m.settings_server_version()}</span>
					{#if versionStatus}
						<span class="text-sm text-muted-foreground">{versionStatus.current}</span>
						{#if versionStatus.update_available}
							<span class="inline-flex items-center gap-1 px-2 py-0.5 rounded-full text-xs font-medium bg-green-500/10 text-green-600">
								<ArrowUpCircle class="h-3 w-3" />
								{m.settings_server_update_available_badge({ version: versionStatus.latest })}
							</span>
						{/if}
					{:else}
						<span class="text-sm text-muted-foreground">—</span>
					{/if}
				</div>
				<!-- Group the upgrade CTA with the secondary "Check for Updates" action
				so the primary action occupies the terminal (rightmost) position and
				isn't orphaned on its own row when an update is available. -->
				<div class="flex items-center gap-2">
					{#if versionStatus?.update_available}
						<UpgradeAction status={versionStatus} size="md" />
					{/if}
					<button
						type="button"
						onclick={checkVersion}
						disabled={isCheckingVersion}
						class="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-md border border-input bg-background text-sm hover:bg-accent hover:text-accent-foreground disabled:opacity-50 transition-colors"
					>
						<RefreshCw class="h-3.5 w-3.5 {isCheckingVersion ? 'animate-spin' : ''}" />
						{isCheckingVersion ? m.settings_server_checking() : m.settings_server_check_button()}
					</button>
				</div>
			</div>
			<div class="space-y-3 mt-3">
				<div class="flex items-center gap-2">
					<input
						id="version-check-enabled"
						type="checkbox"
						bind:checked={config.system.version_check_enabled}
						class="w-4 h-4"
					/>
					<label class="text-sm font-medium" for="version-check-enabled">{m.settings_server_version_check_enable()}</label>
				</div>
				{#if config.system.version_check_enabled}
					<div>
						<label class="block text-sm font-medium mb-2" for="version-check-interval">{m.settings_server_check_interval_label()}</label>
						<input
							id="version-check-interval"
							type="number"
							bind:value={config.system.version_check_interval_hours}
							class={inputClass}
							min="1"
							placeholder="24"
						/>
					</div>
				{/if}
			</div>
		</div>

		<div class="grid grid-cols-2 gap-4">
			<div>
				<label class="block text-sm font-medium mb-2" for="server-host">{m.settings_server_host_label()}</label>
				<input id="server-host" type="text" bind:value={config.server.host} class={inputClass} placeholder="localhost" />
			</div>
			<div>
				<label class="block text-sm font-medium mb-2" for="server-port">{m.settings_server_port_label()}</label>
				<input id="server-port" type="number" bind:value={config.server.port} class={inputClass} placeholder="8765" />
			</div>
		</div>
		<div>
			<label class="block text-sm font-medium mb-2" for="system-temp-dir">{m.settings_server_temp_dir_label()}</label>
			<input
				id="system-temp-dir"
				type="text"
				value={config.system.temp_dir}
				oninput={handleTempDirInput}
				onblur={handleTempDirBlur}
				class={inputClass}
				placeholder="data/temp"
			/>
			<p class="text-xs text-muted-foreground mt-1">{m.settings_server_temp_dir_desc()}</p>
		</div>
	</div>
	<div class="space-y-4">
		<FormToggle
			id="system-image-cache-enabled"
			label={m.settings_server_image_cache_enable_label()}
			description={m.settings_server_image_cache_enable_desc()}
			checked={config.system.image_cache_enabled}
			onchange={(val) => { config.system.image_cache_enabled = val; }}
		/>
		<FormNumberInput
			id="system-image-cache-ttl"
			label={m.settings_server_image_cache_ttl_label()}
			description={m.settings_server_image_cache_ttl_desc()}
			value={config.system.image_cache_ttl_hours}
			min={1}
			max={87600}
			disabled={!config.system.image_cache_enabled}
			onchange={(val) => { config.system.image_cache_ttl_hours = val; }}
		/>
		<FormNumberInput
			id="system-image-cache-max-size"
			label={m.settings_server_image_cache_max_size_label()}
			description={m.settings_server_image_cache_max_size_desc()}
			value={config.system.image_cache_max_size_mb}
			min={0}
			max={1048576}
			disabled={!config.system.image_cache_enabled}
			onchange={(val) => { config.system.image_cache_max_size_mb = val; }}
		/>
	</div>
</SettingsSection>
