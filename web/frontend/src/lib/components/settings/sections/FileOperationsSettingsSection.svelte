<script lang="ts">
	import * as m from '$lib/paraglide/messages';
	import SettingsSection from '$lib/components/settings/SettingsSection.svelte';
	import SettingsSubsection from '$lib/components/settings/SettingsSubsection.svelte';
	import FormCommaListInput from '$lib/components/settings/FormCommaListInput.svelte';
	import FormToggle from '$lib/components/settings/FormToggle.svelte';
	import { FolderOutput, FolderOpen, FileText, FileEdit } from 'lucide-svelte';
	import type { Snippet } from 'svelte';
	import type { OperationMode, SettingsConfig } from '$lib/api/types';

	interface Props {
		config: SettingsConfig;
		badgeText?: string;
		headerActions?: Snippet;
	}

	let { config, badgeText, headerActions }: Props = $props();

	const DEFAULT_SUBTITLE_EXTENSIONS = ['.srt', '.ass', '.ssa', '.sub', '.vtt'];
	const modes: { id: OperationMode; icon: typeof FolderOutput; label: () => string; desc: () => string }[] = [
		{ id: 'organize', icon: FolderOutput, label: m.settings_file_ops_mode_organize, desc: m.settings_file_ops_mode_organize_desc },
		{ id: 'in-place', icon: FolderOpen, label: m.settings_file_ops_mode_in_place, desc: m.settings_file_ops_mode_in_place_desc },
		{ id: 'in-place-norenamefolder', icon: FileEdit, label: m.settings_file_ops_mode_rename, desc: m.settings_file_ops_mode_rename_desc },
		{ id: 'metadata-artwork', icon: FileText, label: m.settings_file_ops_mode_metadata, desc: m.settings_file_ops_mode_metadata_desc },
	];

	let effectiveMode = $derived((config?.output?.operation_mode || 'organize') as OperationMode);
	let noFolderFormat = $derived(!config?.output?.folder_format);
</script>

<SettingsSection title={m.settings_file_ops_title()} description={m.settings_file_ops_desc()} defaultExpanded={false} {badgeText} {headerActions}>
	<div class="space-y-3">
		<h4 class="text-sm font-medium">{m.settings_file_ops_mode_heading()}</h4>
		<p class="text-xs text-muted-foreground">{m.settings_file_ops_mode_desc()}</p>
		<div class="grid grid-cols-2 lg:grid-cols-4 gap-2">
			{#each modes as mode (mode.id)}
				{@const Icon = mode.icon}
				<button
					onclick={() => (config.output.operation_mode = mode.id)}
					class="flex flex-col items-start gap-1 p-3 rounded-lg border-2 text-sm transition-all {effectiveMode === mode.id ? 'border-primary bg-primary/5 font-medium' : 'border-border hover:border-primary/50'}"
				>
					<div class="font-medium"><Icon size={16} class="inline mr-1" />{mode.label()}</div>
					<div class="text-xs text-muted-foreground">{mode.desc()}</div>
				</button>
			{/each}
		</div>
		{#if effectiveMode === 'organize' && noFolderFormat}
			<p class="text-xs text-muted-foreground">{m.settings_file_ops_no_folder_format()}</p>
		{/if}
	</div>

	<FormToggle
		label={m.settings_file_ops_rename_file_label()}
		description={m.settings_file_ops_rename_file_desc()}
		checked={config.output.rename_file ?? true}
		onchange={(val) => { config.output.rename_file = val; }}
	/>

	<SettingsSubsection title={m.settings_file_ops_revert_subsection()}>
		<FormToggle
			label={m.settings_file_ops_allow_revert_label()}
			description={m.settings_file_ops_allow_revert_desc()}
			checked={config.output.allow_revert ?? false}
			onchange={(val) => { config.output.allow_revert = val; }}
		/>
	</SettingsSubsection>

	<SettingsSubsection title={m.settings_file_ops_subtitle_subsection()}>
		<FormToggle
			label={m.settings_file_ops_move_subtitles_label()}
			description={m.settings_file_ops_move_subtitles_desc()}
			checked={config.output.move_subtitles ?? false}
			onchange={(val) => { config.output.move_subtitles = val; }}
		/>
		<FormCommaListInput
			resetKey={config}
			label={m.settings_file_ops_subtitle_ext_label()}
			description={m.settings_file_ops_subtitle_ext_desc()}
			value={config.output?.subtitle_extensions}
			defaultValue={DEFAULT_SUBTITLE_EXTENSIONS}
			placeholder=".srt, .ass, .ssa, .sub, .vtt"
			onchange={(val) => { config.output.subtitle_extensions = val; }}
		/>
	</SettingsSubsection>
</SettingsSection>
