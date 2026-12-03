<script lang="ts">
	import * as m from '$lib/paraglide/messages';
	import { Save, RefreshCw, CircleAlert, ArrowLeft, Tags, Type, RotateCcw } from 'lucide-svelte';
	import Button from '$lib/components/ui/Button.svelte';
	import Card from '$lib/components/ui/Card.svelte';
	import { toastStore } from '$lib/stores/toast';
	import MetadataPriority from '$lib/components/priority/MetadataPriority.svelte';
	import SettingsSection from '$lib/components/settings/SettingsSection.svelte';
	import ServerSettingsSection from '$lib/components/settings/sections/ServerSettingsSection.svelte';
	import SecuritySettingsSection from '$lib/components/settings/sections/SecuritySettingsSection.svelte';
	import ScraperSettingsSection from '$lib/components/settings/sections/ScraperSettingsSection.svelte';
	import FileOperationsSettingsSection from '$lib/components/settings/sections/FileOperationsSettingsSection.svelte';
	import OutputSettingsSection from '$lib/components/settings/sections/OutputSettingsSection.svelte';
	import DatabaseSettingsSection from '$lib/components/settings/sections/DatabaseSettingsSection.svelte';
	import R18DevDumpSection from '$lib/components/settings/sections/R18DevDumpSection.svelte';
	import TranslationSettingsSection from '$lib/components/settings/sections/TranslationSettingsSection.svelte';
	import NfoSettingsSection from '$lib/components/settings/sections/NfoSettingsSection.svelte';
	import ProxySettingsSection from '$lib/components/settings/sections/ProxySettingsSection.svelte';
	import PerformanceSettingsSection from '$lib/components/settings/sections/PerformanceSettingsSection.svelte';
	import FileMatchingSettingsSection from '$lib/components/settings/sections/FileMatchingSettingsSection.svelte';
	import LoggingSettingsSection from '$lib/components/settings/sections/LoggingSettingsSection.svelte';
	import MediaInfoSettingsSection from '$lib/components/settings/sections/MediaInfoSettingsSection.svelte';
	import BrowserSettingsSection from '$lib/components/settings/sections/BrowserSettingsSection.svelte';
	import ApiTokensSection from '$lib/components/settings/sections/ApiTokensSection.svelte';
	import CompletenessSettingsSection from '$lib/components/settings/sections/CompletenessSettingsSection.svelte';
	import WebUISettingsSection from '$lib/components/settings/sections/WebUISettingsSection.svelte';
	import TokenDisplayModal from '$lib/components/settings/TokenDisplayModal.svelte';
	import type { CreateTokenResponse } from '$lib/types/token';
	import type { SettingsConfig } from '$lib/api/types';
	import type { ResettableProfileSection } from '$lib/profiles/profile-diff';
	import FormToggle from '$lib/components/settings/FormToggle.svelte';
	import ProfileBar from './components/ProfileBar.svelte';
	import ProfileCreateModal from './components/ProfileCreateModal.svelte';
	import ProfileImportModal from './components/ProfileImportModal.svelte';
	import ProfileBasicsCard from './components/ProfileBasicsCard.svelte';
	import ProfileMetadataRulesSection from './components/ProfileMetadataRulesSection.svelte';
	import { createSettingsStore } from './stores/settings-store.svelte';
	import { createProxyStore } from './stores/proxy-store.svelte';
	import { createScraperStore, type ScraperItem } from './stores/scraper-store.svelte';
	import { createProfileEditorStore } from './stores/profile-editor-store.svelte';

	const settings = createSettingsStore({
		getProfileTestResults: () => proxy.profileTestResults,
		getGlobalProxyTestResult: () => proxy.globalProxyTestResult,
		getGlobalFlareSolverrTestResult: () => proxy.globalFlareSolverrTestResult,
		getVerificationTokens: () => proxy.verificationTokens,
		clearTestResults: () => proxy.clearTestResults(),
		invalidateGlobalProxyTest: () => proxy.invalidateGlobalProxyTest(),
		invalidateGlobalFlareSolverrTest: () => proxy.invalidateGlobalFlareSolverrTest(),
		onConfigInitialized: () => {
			scraper.stripLegacyDownloadProxyFields();
			scraper.buildScraperList();
		}
	});

	const proxy = createProxyStore({
		getConfig: () => settings.config,
		setConfig: (c) => { settings.config = c; },
		getError: () => settings.error,
		setError: (e) => { settings.error = e; },
		getScrapers: () => scraper.scrapers,
		setScrapers: (s: ScraperItem[]) => { scraper.scrapers = s; },
		getScraperConfigNames: () => scraper.getScraperConfigNames(),
		ensureProxyProfilesInitialized: () => settings.ensureProxyProfilesInitialized()
	});

	const scraper = createScraperStore({
		getConfig: () => settings.config,
		setConfig: (c) => { settings.config = c; },
		getProxyProfileNames: () => proxy.getProxyProfileNames(),
		refreshLocalProxyProfileChoices: (s: ScraperItem[]) => proxy.refreshLocalProxyProfileChoices(s)
	});

	const profileEditor = createProfileEditorStore({
		getBaseConfig: () => settings.configQuery.data ?? settings.config,
		getGlobalScrapers: () => scraper.scrapers,
		getProxyProfileNames: () => proxy.getProxyProfileNames(),
		refreshLocalProxyProfileChoices: (s: ScraperItem[]) => proxy.refreshLocalProxyProfileChoices(s)
	});

	let tokenDisplayResponse = $state<CreateTokenResponse | null>(null);
	let createModalOpen = $state(false);
	let createModalMode = $state<'create' | 'duplicate'>('create');
	let createModalCloneFrom = $state<string | undefined>(undefined);
	let importModalOpen = $state(false);

	const activeError = $derived(profileEditor.error ?? settings.error);

	function handleTokenDisplay(response: CreateTokenResponse) {
		tokenDisplayResponse = response;
	}

	function handleCloseTokenModal() {
		tokenDisplayResponse = null;
	}

	function sectionBadge(subsection: ResettableProfileSection): string | undefined {
		return profileEditor.isSectionOverridden(subsection) ? m.profile_overridden_badge() : undefined;
	}
</script>

{#snippet sectionResetButton(subsection: ResettableProfileSection)}
	<Button
		variant="ghost"
		size="sm"
		onclick={() => profileEditor.resetSection(subsection)}
		class="h-7 px-2 text-xs"
	>
		{#snippet children()}
			<RotateCcw class="h-3.5 w-3.5 mr-1" />
			{m.profile_reset_to_default()}
		{/snippet}
	</Button>
{/snippet}

{#snippet scrapersReset()}{@render sectionResetButton('scrapers')}{/snippet}
{#snippet priorityReset()}{@render sectionResetButton('priority')}{/snippet}
{#snippet fileOperationsReset()}{@render sectionResetButton('file_operations')}{/snippet}
{#snippet outputSettingsReset()}{@render sectionResetButton('output_settings')}{/snippet}
{#snippet nfoReset()}{@render sectionResetButton('nfo')}{/snippet}
{#snippet fileMatchingReset()}{@render sectionResetButton('file_matching')}{/snippet}
{#snippet translationReset()}{@render sectionResetButton('translation')}{/snippet}
{#snippet genreReplacementReset()}{@render sectionResetButton('genre_replacement')}{/snippet}
{#snippet wordReplacementReset()}{@render sectionResetButton('word_replacement')}{/snippet}
{#snippet metadataRulesReset()}{@render sectionResetButton('metadata_rules')}{/snippet}

{#snippet genreReplacementContent(cfg: SettingsConfig)}
	<div class="space-y-4">
		<FormToggle
			label={m.settings_genre_replacement_enable_label()}
			description={m.settings_genre_replacement_enable_desc()}
			checked={cfg.metadata?.genre_replacement?.enabled ?? false}
			onchange={(val) => {
				if (!cfg.metadata) cfg.metadata = {};
				if (!cfg.metadata.genre_replacement) cfg.metadata.genre_replacement = {};
				cfg.metadata.genre_replacement.enabled = val;
			}}
		/>
		<FormToggle
			label={m.settings_genre_replacement_auto_add_label()}
			description={m.settings_genre_replacement_auto_add_desc()}
			checked={cfg.metadata?.genre_replacement?.auto_add ?? false}
			onchange={(val) => {
				if (!cfg.metadata) cfg.metadata = {};
				if (!cfg.metadata.genre_replacement) cfg.metadata.genre_replacement = {};
				cfg.metadata.genre_replacement.auto_add = val;
			}}
		/>
		<div class="flex items-center justify-between pt-2 border-t border-border">
			<p class="text-sm text-muted-foreground">
				{m.settings_genre_replacements_manage_note()}
			</p>
			<a href="/genres">
				<Button variant="outline" size="sm">
					{#snippet children()}
						<Tags class="h-4 w-4 mr-1" />
						{m.settings_manage_genres_button()}
					{/snippet}
				</Button>
			</a>
		</div>
	</div>
{/snippet}

{#snippet wordReplacementContent(cfg: SettingsConfig)}
	<div class="space-y-4">
		<FormToggle
			label={m.settings_word_replacement_enable_label()}
			description={m.settings_word_replacement_enable_desc()}
			checked={cfg.metadata?.word_replacement?.enabled ?? false}
			onchange={(val) => {
				if (!cfg.metadata) cfg.metadata = {};
				if (!cfg.metadata.word_replacement) cfg.metadata.word_replacement = {};
				cfg.metadata.word_replacement.enabled = val;
			}}
		/>
		<div class="flex items-center justify-between pt-2 border-t border-border">
			<p class="text-sm text-muted-foreground">
				{m.settings_word_replacements_manage_note()}
			</p>
			<a href="/words">
				<Button variant="outline" size="sm">
					{#snippet children()}
						<Type class="h-4 w-4 mr-1" />
						{m.settings_manage_words_button()}
					{/snippet}
				</Button>
			</a>
		</div>
	</div>
{/snippet}

<div class="w-full px-4 py-8 lg:px-6">
	<div class="space-y-6">
		<div class="space-y-4">
			<div class="flex items-center gap-3">
				<a href="/browse" aria-label={m.settings_back_to_browse_aria()}>
					<Button variant="ghost" size="icon">
						{#snippet children()}
							<ArrowLeft class="h-5 w-5" />
						{/snippet}
					</Button>
				</a>
				<div class="flex-1">
					<h1 class="text-3xl font-bold">{m.settings_page_title()}</h1>
					<p class="text-muted-foreground mt-1">
						{m.settings_page_desc()}
					</p>
				</div>
			</div>
			<div class="flex gap-2">
				<Button
					variant="outline"
					onclick={() => {
						if (profileEditor.isCustomProfile) {
							void profileEditor.reloadActiveProfile();
						} else {
							void settings.reloadConfig();
						}
					}}
					disabled={profileEditor.isCustomProfile
						? settings.loading || profileEditor.loading || profileEditor.reloading
						: settings.loading || settings.reloading}
				>
					{#snippet children()}
						<RefreshCw
							class="h-4 w-4 mr-2 {(profileEditor.isCustomProfile
								? profileEditor.reloading
								: settings.reloading)
								? 'animate-spin'
								: ''}"
						/>
						{m.settings_page_reload()}
					{/snippet}
				</Button>
				<Button
					onclick={() => {
						if (profileEditor.isCustomProfile) {
							void profileEditor.handleSaveProfile();
						} else {
							settings.handleSave();
						}
					}}
					disabled={profileEditor.isCustomProfile
						? profileEditor.saving || profileEditor.loading || !profileEditor.editedSettingsConfig
						: settings.saveConfigMutation.isPending || settings.loading}
				>
					{#snippet children()}
						<Save class="h-4 w-4 mr-2" />
						{(profileEditor.isCustomProfile
							? profileEditor.saving
							: settings.saveConfigMutation.isPending)
							? m.settings_page_saving()
							: m.common_save_changes()}
					{/snippet}
				</Button>
			</div>
		</div>

		<ProfileBar
			profiles={profileEditor.profiles}
			selectedProfileId={profileEditor.selectedProfileId}
			isCustomProfile={profileEditor.isCustomProfile}
			selectClass={settings.selectClass}
			loading={profileEditor.profilesLoading || profileEditor.loading}
			saving={profileEditor.saving}
			onSelect={(id) => profileEditor.selectProfile(id)}
			onCreate={() => {
				createModalMode = 'create';
				createModalCloneFrom = undefined;
				createModalOpen = true;
			}}
			onDuplicate={() => {
				createModalMode = 'duplicate';
				createModalCloneFrom = profileEditor.isCustomProfile
					? profileEditor.selectedProfileId
					: profileEditor.profiles[0]?.id;
				createModalOpen = true;
			}}
			onImport={() => {
				importModalOpen = true;
			}}
			onExport={() => void profileEditor.exportActiveProfile()}
			onDelete={() => void profileEditor.deleteActiveProfile()}
		/>

		{#if activeError}
			<div class="bg-destructive/10 border-2 border-destructive text-destructive px-4 py-3 rounded-lg flex items-start gap-2">
				<CircleAlert class="h-5 w-5 mt-0.5 shrink-0" />
				<p>{activeError}</p>
			</div>
		{/if}

		{#if !profileEditor.isCustomProfile && settings.settingsConfig?.warnings && settings.settingsConfig.warnings.length > 0}
			<div class="bg-amber-500/10 border-2 border-amber-500/50 text-amber-600 dark:text-amber-400 px-4 py-3 rounded-lg">
				<div class="flex items-start gap-2 mb-2">
					<CircleAlert class="h-5 w-5 mt-0.5 shrink-0" />
					<div>
						<p class="font-semibold">{m.settings_page_config_warning()}</p>
						<p class="text-sm">{m.settings_page_config_warning_desc()}</p>
					</div>
				</div>
				<ul class="text-sm ml-7 space-y-1">
					{#each settings.settingsConfig.warnings as warning}
						<li>• {warning.message}</li>
					{/each}
				</ul>
			</div>
		{/if}

		{#if settings.loading || (profileEditor.isCustomProfile && profileEditor.loading)}
			<Card class="p-8 text-center">
				<RefreshCw class="h-8 w-8 animate-spin mx-auto mb-2" />
				<p class="text-muted-foreground">{m.settings_page_loading_config()}</p>
			</Card>
		{:else if profileEditor.isCustomProfile && profileEditor.editedSettingsConfig}
			<ProfileBasicsCard
				name={profileEditor.name}
				slug={profileEditor.slug}
				description={profileEditor.description}
				sourceDir={profileEditor.sourceDir}
				destinationDir={profileEditor.destinationDir}
				overriddenSections={profileEditor.overriddenSections}
				inputClass={settings.inputClass}
				onNameChange={(val) => { profileEditor.name = val; }}
				onSlugChange={(val) => { profileEditor.slug = val; }}
				onDescriptionChange={(val) => { profileEditor.description = val; }}
				onSourceDirChange={(val) => { profileEditor.sourceDir = val; }}
				onDestinationDirChange={(val) => { profileEditor.destinationDir = val; }}
			/>

			<ScraperSettingsSection
				profileMode={true}
				badgeText={sectionBadge('scrapers')}
				headerActions={profileEditor.isSectionOverridden('scrapers') ? scrapersReset : undefined}
				config={profileEditor.editedSettingsConfig}
				scrapers={profileEditor.profileScraperStore.scrapers}
				inputClass={settings.inputClass}
				selectClass={settings.selectClass}
				scraperHasOptions={profileEditor.profileScraperStore.scraperHasOptions}
				onScraperRowClick={profileEditor.profileScraperStore.onScraperRowClick}
				onScraperRowKeydown={profileEditor.profileScraperStore.onScraperRowKeydown}
				toggleScraper={profileEditor.profileScraperStore.toggleScraper}
				toggleExpanded={profileEditor.profileScraperStore.toggleExpanded}
				selectAllScrapers={profileEditor.profileScraperStore.selectAllScrapers}
				clearAllScrapers={profileEditor.profileScraperStore.clearAllScrapers}
				getScraperUsage={profileEditor.profileScraperStore.getScraperUsage}
				scraperSupportsProxyOptions={profileEditor.profileScraperStore.scraperSupportsProxyOptions}
				getScraperProxyMode={profileEditor.profileScraperStore.getScraperProxyMode}
				setScraperProxyMode={profileEditor.profileScraperStore.setScraperProxyMode}
				getProxyProfileNames={proxy.getProxyProfileNames}
				setOptionValue={profileEditor.profileScraperStore.setOptionValue}
				getRenderableScraperOptions={profileEditor.profileScraperStore.getRenderableScraperOptions}
				isOptionDisabled={profileEditor.profileScraperStore.isOptionDisabled}
				getOptionValue={profileEditor.profileScraperStore.getOptionValue}
				parseOptionNumber={profileEditor.profileScraperStore.parseOptionNumber}
			/>

			<SettingsSection
				title={m.settings_metadata_priority_title()}
				description={m.settings_metadata_priority_desc()}
				defaultExpanded={false}
				badgeText={sectionBadge('priority')}
				headerActions={profileEditor.isSectionOverridden('priority') ? priorityReset : undefined}
			>
				<MetadataPriority
					config={profileEditor.editedSettingsConfig}
					onUpdate={(updatedConfig) => { profileEditor.editedConfig = updatedConfig; }}
				/>
			</SettingsSection>

			<FileOperationsSettingsSection
				config={profileEditor.editedSettingsConfig}
				badgeText={sectionBadge('file_operations')}
				headerActions={profileEditor.isSectionOverridden('file_operations') ? fileOperationsReset : undefined}
			/>

			<OutputSettingsSection
				config={profileEditor.editedSettingsConfig}
				inputClass={settings.inputClass}
				selectClass={settings.selectClass}
				badgeText={sectionBadge('output_settings')}
				headerActions={profileEditor.isSectionOverridden('output_settings') ? outputSettingsReset : undefined}
			/>

			<NfoSettingsSection
				config={profileEditor.editedSettingsConfig}
				badgeText={sectionBadge('nfo')}
				headerActions={profileEditor.isSectionOverridden('nfo') ? nfoReset : undefined}
			/>

			<FileMatchingSettingsSection
				config={profileEditor.editedSettingsConfig}
				inputClass={settings.inputClass}
				selectClass={settings.selectClass}
				badgeText={sectionBadge('file_matching')}
				headerActions={profileEditor.isSectionOverridden('file_matching') ? fileMatchingReset : undefined}
			/>

			<TranslationSettingsSection
				profileMode={true}
				badgeText={sectionBadge('translation')}
				headerActions={profileEditor.isSectionOverridden('translation') ? translationReset : undefined}
				config={profileEditor.editedSettingsConfig}
				inputClass={settings.inputClass}
				selectClass={settings.selectClass}
				fetchTranslationModels={settings.fetchTranslationModels}
				fetchingTranslationModels={settings.fetchingTranslationModels}
				translationModelOptions={settings.translationModelOptions}
			/>

			<SettingsSection
				title={m.settings_genre_replacements_title()}
				description={m.settings_genre_replacements_inline_desc()}
				defaultExpanded={false}
				badgeText={sectionBadge('genre_replacement')}
				headerActions={profileEditor.isSectionOverridden('genre_replacement') ? genreReplacementReset : undefined}
			>
				{@render genreReplacementContent(profileEditor.editedSettingsConfig)}
			</SettingsSection>

			<SettingsSection
				title={m.settings_word_replacements_title()}
				description={m.settings_word_replacements_desc()}
				defaultExpanded={false}
				badgeText={sectionBadge('word_replacement')}
				headerActions={profileEditor.isSectionOverridden('word_replacement') ? wordReplacementReset : undefined}
			>
				{@render wordReplacementContent(profileEditor.editedSettingsConfig)}
			</SettingsSection>

			<ProfileMetadataRulesSection
				config={profileEditor.editedSettingsConfig}
				selectClass={settings.selectClass}
				badgeText={sectionBadge('metadata_rules')}
				headerActions={profileEditor.isSectionOverridden('metadata_rules') ? metadataRulesReset : undefined}
			/>
		{:else if !profileEditor.isCustomProfile && settings.settingsConfig}
			<ServerSettingsSection config={settings.settingsConfig} inputClass={settings.inputClass} selectClass={settings.selectClass} />

			<SecuritySettingsSection config={settings.settingsConfig} inputClass={settings.inputClass} selectClass={settings.selectClass} />

			<SettingsSection title={m.settings_scraper_defaults_title()} description={m.settings_scraper_defaults_desc()} defaultExpanded={false}>
				<div class="grid grid-cols-1 md:grid-cols-2 gap-4">
					<div>
						<label class="block text-sm font-medium mb-2" for="scrapers-user-agent">{m.settings_scraper_defaults_user_agent_label()}</label>
						<input
							id="scrapers-user-agent"
							type="text"
							value={settings.config?.scrapers?.user_agent ?? ''}
							oninput={scraper.handleScraperUserAgentInput}
							class={settings.inputClass}
							placeholder="Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36"
						/>
						<p class="text-xs text-muted-foreground mt-1">{m.settings_scraper_defaults_user_agent_desc()}</p>
					</div>
					<div>
						<label class="block text-sm font-medium mb-2" for="scrapers-referer">{m.settings_scraper_defaults_referer_label()}</label>
						<input
							id="scrapers-referer"
							type="text"
							value={settings.config?.scrapers?.referer ?? ''}
							oninput={scraper.handleScraperRefererInput}
							class={settings.inputClass}
							placeholder="https://www.dmm.co.jp/"
						/>
						<p class="text-xs text-muted-foreground mt-1">{m.settings_scraper_defaults_referer_desc()}</p>
					</div>
				</div>

				<div class="pt-4 border-t mt-4">
					<FormToggle
						id="global-scrape-actress"
						label={m.settings_scrape_actress_global_label()}
						description={m.settings_scrape_actress_global_desc()}
						checked={settings.config?.scrapers?.scrape_actress ?? true}
						onchange={(val) => {
							if (!settings.config) return;
							if (!settings.config.scrapers) settings.config.scrapers = {};
							settings.config.scrapers.scrape_actress = val;
						}}
					/>
				</div>
			</SettingsSection>

			<BrowserSettingsSection
				config={settings.settingsConfig}
				inputClass={settings.inputClass}
				selectClass={settings.selectClass}
				onChange={(path, value) => {
					try {
						scraper.setNestedValue(settings.config as Record<string, unknown>, path, value);
						settings.config = JSON.parse(JSON.stringify(settings.config));
					} catch (err) {
						toastStore.error(m.settings_update_setting_failed_toast({ error: err instanceof Error ? err.message : String(err) }));
					}
				}}
			/>

			<ScraperSettingsSection
				config={settings.settingsConfig}
				scrapers={scraper.scrapers}
				inputClass={settings.inputClass}
				selectClass={settings.selectClass}
				scraperHasOptions={scraper.scraperHasOptions}
				onScraperRowClick={scraper.onScraperRowClick}
				onScraperRowKeydown={scraper.onScraperRowKeydown}
				toggleScraper={scraper.toggleScraper}
				toggleExpanded={scraper.toggleExpanded}
				selectAllScrapers={scraper.selectAllScrapers}
				clearAllScrapers={scraper.clearAllScrapers}
				getScraperUsage={scraper.getScraperUsage}
				scraperSupportsProxyOptions={scraper.scraperSupportsProxyOptions}
				getScraperProxyMode={scraper.getScraperProxyMode}
				setScraperProxyMode={scraper.setScraperProxyMode}
				getProxyProfileNames={proxy.getProxyProfileNames}
				setOptionValue={scraper.setOptionValue}
				getRenderableScraperOptions={scraper.getRenderableScraperOptions}
				isOptionDisabled={scraper.isOptionDisabled}
				getOptionValue={scraper.getOptionValue}
				parseOptionNumber={scraper.parseOptionNumber}
			/>

			<SettingsSection title={m.settings_metadata_priority_title()} description={m.settings_metadata_priority_desc()} defaultExpanded={false}>
				<MetadataPriority config={settings.settingsConfig} onUpdate={(updatedConfig) => { settings.config = updatedConfig; }} />
			</SettingsSection>

			<CompletenessSettingsSection config={settings.settingsConfig} inputClass={settings.inputClass} selectClass={settings.selectClass} />

			<FileOperationsSettingsSection config={settings.settingsConfig} />
			<OutputSettingsSection config={settings.settingsConfig} inputClass={settings.inputClass} selectClass={settings.selectClass} />
			<DatabaseSettingsSection config={settings.settingsConfig} inputClass={settings.inputClass} selectClass={settings.selectClass} />
			<R18DevDumpSection onConfigChange={(enabled) => { if (settings.settingsConfig) { const meta = settings.settingsConfig.metadata || (settings.settingsConfig as any).metadata || {}; meta.r18dev_dump = { enabled, path: meta.r18dev_dump?.path ?? '' }; (settings.settingsConfig as any).metadata = meta; } }} />
			<ApiTokensSection onTokenDisplay={handleTokenDisplay} />
			<SettingsSection title={m.settings_genre_replacements_title()} description={m.settings_genre_replacements_inline_desc()} defaultExpanded={false}>
				{@render genreReplacementContent(settings.settingsConfig)}
			</SettingsSection>

			<SettingsSection title={m.settings_word_replacements_title()} description={m.settings_word_replacements_desc()} defaultExpanded={false}>
				{@render wordReplacementContent(settings.settingsConfig)}
			</SettingsSection>

			<TranslationSettingsSection
				config={settings.settingsConfig}
				inputClass={settings.inputClass}
				selectClass={settings.selectClass}
				fetchTranslationModels={settings.fetchTranslationModels}
				fetchingTranslationModels={settings.fetchingTranslationModels}
				translationModelOptions={settings.translationModelOptions}
			/>
			<NfoSettingsSection config={settings.settingsConfig} />
			<ProxySettingsSection
				config={settings.settingsConfig}
				inputClass={settings.inputClass}
				selectClass={settings.selectClass}
				testingProxy={proxy.testingProxy}
				testingFlareSolverr={proxy.testingFlareSolverr}
				testingProfile={proxy.testingProfile}
				savingProfile={proxy.savingProfile}
				loading={settings.loading}
				saving={settings.saveConfigMutation.isPending}
				profileTestResults={proxy.profileTestResults}
				globalProxyTestResult={proxy.globalProxyTestResult}
				globalFlareSolverrTestResult={proxy.globalFlareSolverrTestResult}
				canSaveProfile={proxy.canSaveProfile}
				isTestExpired={proxy.isTestExpired}
				getProxyProfileNames={proxy.getProxyProfileNames}
				addProxyProfile={proxy.addProxyProfile}
				renameProxyProfile={proxy.renameProxyProfile}
				removeProxyProfile={proxy.removeProxyProfile}
				setProxyProfileField={proxy.setProxyProfileField}
				saveProxyProfile={proxy.saveProxyProfile}
				runNamedProxyProfileTest={proxy.runNamedProxyProfileTest}
				runProxyTest={proxy.runProxyTest}
				invalidateGlobalProxyTest={proxy.invalidateGlobalProxyTest}
				invalidateGlobalFlareSolverrTest={proxy.invalidateGlobalFlareSolverrTest}
			/>
			<PerformanceSettingsSection config={settings.settingsConfig} inputClass={settings.inputClass} selectClass={settings.selectClass} />
			<FileMatchingSettingsSection config={settings.settingsConfig} inputClass={settings.inputClass} selectClass={settings.selectClass} />
			<LoggingSettingsSection config={settings.settingsConfig} inputClass={settings.inputClass} selectClass={settings.selectClass} />
			<MediaInfoSettingsSection config={settings.settingsConfig} />
			<WebUISettingsSection config={settings.settingsConfig} inputClass={settings.inputClass} selectClass={settings.selectClass} />
		{/if}
	</div>
</div>

<TokenDisplayModal tokenResponse={tokenDisplayResponse} onClose={handleCloseTokenModal} />

<ProfileCreateModal
	open={createModalOpen}
	mode={createModalMode}
	profiles={profileEditor.profiles}
	initialCloneFrom={createModalCloneFrom}
	inputClass={settings.inputClass}
	selectClass={settings.selectClass}
	onClose={() => { createModalOpen = false; }}
	onSubmit={async (req) => { await profileEditor.createProfile(req); }}
/>

<ProfileImportModal
	open={importModalOpen}
	inputClass={settings.inputClass}
	onClose={() => { importModalOpen = false; }}
	onSubmit={async (yaml) => { await profileEditor.importYamlProfile(yaml); }}
/>

<style>
	:global(.sortable-ghost) {
		opacity: 0.4;
		background-color: hsl(var(--primary) / 0.1);
	}

	:global(.sortable-drag) {
		opacity: 0.8;
		background-color: hsl(var(--background));
	}
</style>
