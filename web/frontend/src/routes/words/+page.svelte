<script lang="ts">
	import * as m from '$lib/paraglide/messages';
	import { apiClient } from '$lib/api/client';
	import { Type } from 'lucide-svelte';
	import ReplacementRulesManager, {
		sharedReplacementLabels,
		type ReplacementLabels,
		type ReplacementRuleInput,
	} from '$lib/components/ReplacementRulesManager.svelte';
	import { createWordReplacementsQuery } from '$lib/query/queries';

	const labels: ReplacementLabels = {
		...sharedReplacementLabels(),
		title: m.words_title(),
		subtitle: m.words_subtitle(),
		loadFailed: (error) => m.words_load_failed({ error }),
		addHeading: m.words_add_rule_heading(),
		originalPlaceholder: m.words_original_ph(),
		replacementPlaceholder: m.words_replacement_ph(),
		modeLabel: m.words_mode_label(),
		modeLiteral: m.words_mode_literal(),
		modeWildcard: m.words_mode_wildcard(),
		modeBadgeWildcard: m.words_mode_badge_wildcard(),
		added: (original, replacement) => m.words_added({ original, replacement }),
		addFailed: m.words_add_failed(),
		updated: (original, replacement) => m.words_updated({ original, replacement }),
		updateFailed: m.words_update_failed(),
		removed: m.words_removed(),
		deleteFailed: m.words_delete_failed(),
		exported: (count) => m.words_exported({ count }),
		exportFailed: m.words_export_failed(),
		importFailed: m.words_import_failed(),
		importConfirm: (count) => m.words_import_confirm({ count }),
		importDefaultsConfirm: m.words_import_defaults_confirm(),
		loadingReplacements: m.words_loading_replacements(),
		noneConfigured: m.words_none_configured(),
	};

	function onCreate(input: ReplacementRuleInput) {
		return apiClient.createWordReplacement({
			original: input.original,
			replacement: input.replacement,
			match_mode: input.match_mode ?? 'literal',
		});
	}

	function onUpdate(input: ReplacementRuleInput) {
		return apiClient.updateWordReplacement({
			original: input.original,
			replacement: input.replacement,
			match_mode: input.match_mode ?? 'literal',
		});
	}

	function onDelete(id: number) {
		return apiClient.deleteWordReplacement(id);
	}

	function onExport() {
		return apiClient.exportWordReplacements();
	}

	function onImport(replacements: ReplacementRuleInput[], includeDefaults: boolean) {
		return apiClient.importWordReplacements({
			replacements,
			includeDefaults,
		});
	}
</script>

<ReplacementRulesManager
	idPrefix="word"
	pageSize={200}
	queryKey="word-replacements"
	exportFilename="word-replacements.json"
	showMatchMode={true}
	{labels}
	createListQuery={createWordReplacementsQuery}
	{onCreate}
	{onUpdate}
	{onDelete}
	{onExport}
	{onImport}
>
	{#snippet icon()}
		<Type class="h-6 w-6 text-primary" />
	{/snippet}
</ReplacementRulesManager>
