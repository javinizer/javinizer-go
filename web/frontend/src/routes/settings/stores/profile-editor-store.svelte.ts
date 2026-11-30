import * as m from '$lib/paraglide/messages';
import { page } from '$app/stores';
import { goto } from '$app/navigation';
import { get } from 'svelte/store';
import { untrack } from 'svelte';
import { useQueryClient } from '@tanstack/svelte-query';
import { apiClient } from '$lib/api/client';
import { createProfilesQuery } from '$lib/query/queries';
import { toastStore } from '$lib/stores/toast';
import { confirmDialog } from '$lib/stores/dialog.svelte';
import { saveYamlFile } from '$lib/utils/download';
import {
	computeProfileOverrides,
	getOverriddenSectionNames,
	isSubsectionOverridden,
	resetSectionToBase,
	type ProfileSubsectionName,
	type ResettableProfileSection,
} from '$lib/profiles/profile-diff';
import { createScraperStore, type ScraperItem } from './scraper-store.svelte';
import type {
	AnthropicTranslationConfig,
	Config,
	CreateProfileRequest,
	OpenAICompatibleTranslationConfig,
	OutputConfig,
	ProfileOverrides,
	ProfileResponse,
	ProfileSectionName,
	ScraperSettings,
	SettingsConfig,
	UpdateProfileRequest,
} from '$lib/api/types';

export interface ProfileEditorStoreDeps {
	getBaseConfig: () => Config | null;
	getGlobalScrapers?: () => ScraperItem[];
	getProxyProfileNames: () => string[];
	refreshLocalProxyProfileChoices: (scrapers: ScraperItem[]) => ScraperItem[];
	reloadBaseConfig?: () => Promise<void>;
}

export interface ProfileEditorStore {
	readonly profiles: ProfileResponse[];
	readonly profilesLoading: boolean;
	readonly selectedProfileId: string;
	readonly isCustomProfile: boolean;
	readonly activeProfile: ProfileResponse | null;
	readonly loading: boolean;
	readonly reloading: boolean;
	readonly saving: boolean;
	error: string | null;
	name: string;
	slug: string;
	description: string;
	sourceDir: string;
	destinationDir: string;
	editedConfig: Config | null;
	readonly editedSettingsConfig: SettingsConfig | null;
	readonly baseConfig: Config | null;
	readonly overrides: ProfileOverrides;
	readonly overriddenSections: ProfileSectionName[];
	readonly profileScraperStore: ReturnType<typeof createScraperStore>;
	isSectionOverridden: (subsection: ProfileSubsectionName) => boolean;
	resetSection: (subsection: ResettableProfileSection) => void;
	selectProfile: (idOrDefault: string, urlSlugOrId?: string) => void;
	reloadActiveProfile: () => Promise<void>;
	handleSaveProfile: () => Promise<void>;
	createProfile: (input: CreateProfileRequest) => Promise<ProfileResponse>;
	importYamlProfile: (yaml: string) => Promise<ProfileResponse>;
	exportActiveProfile: () => Promise<void>;
	deleteActiveProfile: () => Promise<void>;
}

function clonePlain<T>(value: T): T {
	return JSON.parse(JSON.stringify(value)) as T;
}

function ensureEditorConfig(cfg: Config): Config {
	if (!cfg.scrapers || typeof cfg.scrapers !== 'object') cfg.scrapers = {};
	if (!Array.isArray(cfg.scrapers.priority)) cfg.scrapers.priority = [];

	if (!cfg.file_matching || typeof cfg.file_matching !== 'object') {
		cfg.file_matching = {
			extensions: [],
			min_size_mb: 0,
			exclude_patterns: [],
			regex_enabled: false,
			regex_pattern: '',
		};
	} else {
		if (!Array.isArray(cfg.file_matching.extensions)) cfg.file_matching.extensions = [];
		if (!Array.isArray(cfg.file_matching.exclude_patterns)) cfg.file_matching.exclude_patterns = [];
	}

	if (!cfg.output || typeof cfg.output !== 'object') {
		cfg.output = {} as OutputConfig;
	}
	if (!Array.isArray(cfg.output.subfolder_format)) cfg.output.subfolder_format = [];
	if (!Array.isArray(cfg.output.subtitle_extensions)) cfg.output.subtitle_extensions = [];

	if (!cfg.metadata || typeof cfg.metadata !== 'object') cfg.metadata = {};
	if (!cfg.metadata.priority || typeof cfg.metadata.priority !== 'object')
		cfg.metadata.priority = {};
	if (!cfg.metadata.nfo || typeof cfg.metadata.nfo !== 'object') cfg.metadata.nfo = {};
	if (!Array.isArray(cfg.metadata.ignore_genres)) cfg.metadata.ignore_genres = [];
	if (!Array.isArray(cfg.metadata.required_fields)) cfg.metadata.required_fields = [];
	if (!cfg.metadata.actress_database || typeof cfg.metadata.actress_database !== 'object') {
		cfg.metadata.actress_database = {};
	}
	if (!cfg.metadata.genre_replacement || typeof cfg.metadata.genre_replacement !== 'object') {
		cfg.metadata.genre_replacement = {};
	}
	if (!cfg.metadata.word_replacement || typeof cfg.metadata.word_replacement !== 'object') {
		cfg.metadata.word_replacement = {};
	}
	if (!cfg.metadata.tag_database || typeof cfg.metadata.tag_database !== 'object') {
		cfg.metadata.tag_database = {};
	}

	if (!cfg.metadata.translation || typeof cfg.metadata.translation !== 'object') {
		cfg.metadata.translation = {};
	}
	const translation = cfg.metadata.translation;
	if (translation.enabled === undefined) translation.enabled = false;
	if (!translation.provider) translation.provider = 'openai';
	if (!translation.source_language) translation.source_language = 'en';
	if (!translation.target_language) translation.target_language = 'ja';
	if (!translation.timeout_seconds) translation.timeout_seconds = 60;
	if (translation.apply_to_primary === undefined) translation.apply_to_primary = true;
	if (translation.overwrite_existing_target === undefined)
		translation.overwrite_existing_target = true;

	if (!translation.fields || typeof translation.fields !== 'object') translation.fields = {};
	if (translation.fields.title === undefined) translation.fields.title = true;
	if (translation.fields.original_title === undefined) translation.fields.original_title = true;
	if (translation.fields.description === undefined) translation.fields.description = true;
	if (translation.fields.director === undefined) translation.fields.director = true;
	if (translation.fields.maker === undefined) translation.fields.maker = true;
	if (translation.fields.label === undefined) translation.fields.label = true;
	if (translation.fields.series === undefined) translation.fields.series = true;
	if (translation.fields.genres === undefined) translation.fields.genres = true;
	if (translation.fields.actresses === undefined) translation.fields.actresses = true;

	if (!translation.openai || typeof translation.openai !== 'object') translation.openai = {};
	if (!translation.openai.base_url) translation.openai.base_url = 'https://api.openai.com/v1';
	if (!translation.openai.model) translation.openai.model = 'gpt-4o-mini';
	if (!translation.openai.api_key) translation.openai.api_key = '';

	if (!translation.deepl || typeof translation.deepl !== 'object') translation.deepl = {};
	if (!translation.deepl.mode) translation.deepl.mode = 'free';
	if (!translation.deepl.base_url) translation.deepl.base_url = '';
	if (!translation.deepl.api_key) translation.deepl.api_key = '';

	if (!translation.google || typeof translation.google !== 'object') translation.google = {};
	if (!translation.google.mode) translation.google.mode = 'free';
	if (!translation.google.base_url) translation.google.base_url = '';
	if (!translation.google.api_key) translation.google.api_key = '';

	if (!translation.openai_compatible || typeof translation.openai_compatible !== 'object') {
		translation.openai_compatible = {} as OpenAICompatibleTranslationConfig;
	}
	if (!translation.openai_compatible.base_url) {
		translation.openai_compatible.base_url = 'http://localhost:11434/v1';
	}
	if (!translation.openai_compatible.model) translation.openai_compatible.model = '';
	if (!translation.openai_compatible.api_key) translation.openai_compatible.api_key = '';

	if (!translation.anthropic || typeof translation.anthropic !== 'object') {
		translation.anthropic = {} as AnthropicTranslationConfig;
	}
	if (!translation.anthropic.base_url) translation.anthropic.base_url = 'https://api.anthropic.com';
	if (!translation.anthropic.model) translation.anthropic.model = '';
	if (!translation.anthropic.api_key) translation.anthropic.api_key = '';

	return cfg;
}

export function createProfileEditorStore(deps: ProfileEditorStoreDeps): ProfileEditorStore {
	const queryClient = useQueryClient();
	const profilesQuery = createProfilesQuery();

	let profiles = $derived(profilesQuery.data?.profiles ?? []);
	let profilesLoading = $derived(profilesQuery.isPending && !profilesQuery.data);
	let selectedProfileId = $state('default');
	let isCustomProfile = $derived(selectedProfileId !== 'default');
	let activeProfile = $state<ProfileResponse | null>(null);
	let loading = $state(false);
	let reloading = $state(false);
	let saving = $state(false);
	let error = $state<string | null>(null);

	let name = $state('');
	let slug = $state('');
	let description = $state('');
	let sourceDir = $state('');
	let destinationDir = $state('');

	let baseConfig = $state<Config | null>(null);
	let editedConfig = $state<Config | null>(null);
	let editedSettingsConfig = $derived(editedConfig as SettingsConfig | null);

	let pageUrl = $state<{
		pathname?: string;
		searchParams?: URLSearchParams;
		toString?: () => string;
	} | null>(get(page)?.url ?? null);

	$effect(() => {
		return page.subscribe((value) => {
			pageUrl = value?.url ?? null;
		});
	});

	let prevObservedUrlParam: string | null | undefined = undefined;
	let loadToken = 0;

	const profileScraperStore = createScraperStore({
		getConfig: () => editedConfig,
		setConfig: (c) => {
			editedConfig = c;
		},
		getProxyProfileNames: deps.getProxyProfileNames,
		refreshLocalProxyProfileChoices: deps.refreshLocalProxyProfileChoices,
		getProfileId: () => (selectedProfileId !== 'default' ? selectedProfileId : undefined),
	});

	const overrides = $derived.by<ProfileOverrides>(() => {
		if (!baseConfig || !editedConfig) return {};
		return computeProfileOverrides(baseConfig, editedConfig);
	});

	const overriddenSections = $derived<ProfileSectionName[]>(getOverriddenSectionNames(overrides));

	function readUrlProfileParam(): string | null {
		try {
			return pageUrl?.searchParams?.get('profile')?.trim() || null;
		} catch {
			return null;
		}
	}

	function updateUrlProfileParam(paramValue: string | null): void {
		const currentUrl = get(page)?.url;
		if (!currentUrl?.searchParams || typeof window === 'undefined') return;
		try {
			const rawHref =
				typeof currentUrl.toString === 'function' && currentUrl.toString().startsWith('http')
					? currentUrl.toString()
					: window.location.href;
			const url = new URL(rawHref);
			if (paramValue) {
				url.searchParams.set('profile', paramValue);
			} else {
				url.searchParams.delete('profile');
			}
			void goto(url, { replaceState: true, noScroll: true, keepFocus: true });
		} catch {}
	}

	function applyDefaultSelection(): void {
		loadToken += 1;
		selectedProfileId = 'default';
		activeProfile = null;
		loading = false;
		name = '';
		slug = '';
		description = '';
		sourceDir = '';
		destinationDir = '';
		baseConfig = null;
		editedConfig = null;
		profileScraperStore.scrapers = [];
	}

	function syncMissingBaseScrapers(loaded: ProfileResponse): void {
		if (!baseConfig || !editedConfig) return;
		if (!baseConfig.scrapers) baseConfig.scrapers = {};
		const globalScrapers = deps.getGlobalScrapers?.() ?? [];
		const globalMap = new Map(globalScrapers.map((s) => [s.name, s]));
		const existingOverrides = loaded.overrides?.scrapers?.overrides;

		for (const item of profileScraperStore.scrapers) {
			const baseEntry = baseConfig.scrapers[item.name] as ScraperSettings | undefined;
			if (!baseEntry || typeof baseEntry !== 'object' || baseEntry.enabled === undefined) {
				const globalMatch = globalMap.get(item.name);
				const hasEnabledOverride = existingOverrides?.[item.name]?.enabled !== undefined;
				const baseEnabled = globalMatch
					? globalMatch.enabled
					: hasEnabledOverride
						? undefined
						: item.enabled;
				if (baseEnabled !== undefined) {
					baseConfig.scrapers[item.name] = {
						...(baseEntry && typeof baseEntry === 'object' ? baseEntry : {}),
						enabled: baseEnabled,
					} as ScraperSettings;
				}
			}
		}
	}

	function syncScraperItemsFromEditedConfig(): void {
		if (!editedConfig?.scrapers) return;
		const sc = editedConfig.scrapers;
		const existingMap = new Map(profileScraperStore.scrapers.map((s) => [s.name, s]));
		const order: string[] = [];
		const seen = new Set<string>();

		for (const scraperName of sc.priority ?? []) {
			if (existingMap.has(scraperName) && !seen.has(scraperName)) {
				order.push(scraperName);
				seen.add(scraperName);
			}
		}
		for (const s of profileScraperStore.scrapers) {
			if (!seen.has(s.name)) {
				order.push(s.name);
				seen.add(s.name);
			}
		}

		profileScraperStore.scrapers = order.map((scraperName) => {
			const existing = existingMap.get(scraperName)!;
			const cfgEntry = sc[scraperName] as ScraperSettings | undefined;
			return {
				...existing,
				enabled: cfgEntry?.enabled ?? existing.enabled,
			};
		});
	}

	function applyLoadedProfile(loaded: ProfileResponse): void {
		activeProfile = loaded;
		name = loaded.name ?? '';
		slug = loaded.slug ?? '';
		description = loaded.description ?? '';
		sourceDir = loaded.source_dir ?? '';
		destinationDir = loaded.destination_dir ?? '';

		const rawBase = deps.getBaseConfig();
		baseConfig = rawBase ? ensureEditorConfig(clonePlain(rawBase)) : null;
		const rawEffective = loaded.effective_config ?? rawBase;
		editedConfig = rawEffective ? ensureEditorConfig(clonePlain(rawEffective)) : null;
	}

	async function loadProfile(id: string): Promise<void> {
		const token = ++loadToken;
		loading = true;
		error = null;
		try {
			const loaded = await apiClient.getProfile(id, true);
			if (token !== loadToken || selectedProfileId !== id) return;
			applyLoadedProfile(loaded);
			if (editedConfig) {
				await profileScraperStore.buildScraperList();
				if (token !== loadToken || selectedProfileId !== id) return;
				syncMissingBaseScrapers(loaded);
			}
		} catch (err) {
			if (token !== loadToken || selectedProfileId !== id) return;
			const msg = err instanceof Error ? err.message : String(err);
			error = msg;
			toastStore.error(msg, 5000);
		} finally {
			if (token === loadToken) {
				loading = false;
			}
		}
	}

	$effect(() => {
		const rawBase = deps.getBaseConfig();
		if (rawBase && activeProfile && !baseConfig) {
			untrack(() => {
				baseConfig = ensureEditorConfig(clonePlain(rawBase));
				if (!editedConfig) {
					editedConfig = ensureEditorConfig(clonePlain(activeProfile!.effective_config ?? rawBase));
					void profileScraperStore.buildScraperList().then(() => {
						if (activeProfile) syncMissingBaseScrapers(activeProfile);
					});
				} else {
					syncMissingBaseScrapers(activeProfile!);
				}
			});
		}
	});

	$effect(() => {
		const urlParam = readUrlProfileParam();
		const loadedList = profilesQuery.data?.profiles;
		untrack(() => {
			if (!urlParam) {
				if (prevObservedUrlParam !== undefined && prevObservedUrlParam !== null) {
					prevObservedUrlParam = null;
					if (selectedProfileId !== 'default') {
						applyDefaultSelection();
					}
				} else {
					prevObservedUrlParam = null;
				}
				return;
			}
			if (!loadedList) return;
			if (urlParam === prevObservedUrlParam) return;
			prevObservedUrlParam = urlParam;
			const match = loadedList.find((p) => p.id === urlParam || p.slug === urlParam);
			if (match) {
				error = null;
				if (selectedProfileId !== match.id) {
					selectedProfileId = match.id;
					void loadProfile(match.id);
				}
			} else {
				error = m.settings_profile_not_found();
				toastStore.error(m.settings_profile_not_found(), 5000);
				applyDefaultSelection();
				updateUrlProfileParam(null);
			}
		});
	});

	function selectProfile(idOrDefault: string, urlSlugOrId?: string): void {
		error = null;
		if (!idOrDefault || idOrDefault === 'default') {
			applyDefaultSelection();
			updateUrlProfileParam(null);
			return;
		}
		const match = profiles.find((p) => p.id === idOrDefault || p.slug === idOrDefault);
		const targetId = match?.id ?? idOrDefault;
		const targetParam = urlSlugOrId ?? match?.slug ?? targetId;
		selectedProfileId = targetId;
		updateUrlProfileParam(targetParam);
		void loadProfile(targetId);
	}

	async function reloadActiveProfile(): Promise<void> {
		if (!isCustomProfile) return;
		reloading = true;
		error = null;
		try {
			if (deps.reloadBaseConfig) {
				await deps.reloadBaseConfig();
			} else {
				await queryClient.refetchQueries({ queryKey: ['config'] }, { throwOnError: true });
			}
			await queryClient.refetchQueries({ queryKey: ['profiles'] });
			const loaded = await apiClient.getProfile(selectedProfileId, true);
			if (selectedProfileId !== loaded.id && selectedProfileId !== loaded.slug) {
				return;
			}
			applyLoadedProfile(loaded);
			if (editedConfig) {
				await profileScraperStore.buildScraperList();
				syncMissingBaseScrapers(loaded);
			}
			toastStore.success(m.settings_profile_reloaded_toast(), 4000);
		} catch (err) {
			const msg = err instanceof Error ? err.message : String(err);
			error = msg;
			toastStore.error(msg, 5000);
		} finally {
			reloading = false;
		}
	}

	function isSectionOverridden(subsection: ProfileSubsectionName): boolean {
		return isSubsectionOverridden(overrides, subsection);
	}

	function resetSection(subsection: ResettableProfileSection): void {
		if (!baseConfig || !editedConfig) return;
		editedConfig = ensureEditorConfig(resetSectionToBase(baseConfig, editedConfig, subsection));
		if (subsection === 'scrapers' || subsection === 'priority') {
			syncScraperItemsFromEditedConfig();
		}
	}

	async function handleSaveProfile(): Promise<void> {
		if (!activeProfile || !baseConfig || !editedConfig) return;
		const trimmedName = name.trim();
		if (!trimmedName) {
			error = m.settings_profile_name_required();
			toastStore.error(m.settings_profile_name_required(), 5000);
			return;
		}

		saving = true;
		error = null;
		try {
			const nextOverrides = computeProfileOverrides(baseConfig, editedConfig);
			const payload: UpdateProfileRequest = {
				name: trimmedName,
				slug: slug.trim(),
				description,
				source_dir: sourceDir.trim(),
				destination_dir: destinationDir.trim(),
				default_apply_plan: activeProfile.default_apply_plan ?? null,
				selected_scrapers: [...(activeProfile.selected_scrapers ?? [])],
				overrides: nextOverrides,
			};
			const updated = await apiClient.updateProfile(activeProfile.id, payload);
			activeProfile = {
				...updated,
				effective_config: clonePlain(editedConfig),
			};
			name = updated.name ?? trimmedName;
			slug = updated.slug ?? slug.trim();
			description = updated.description ?? description;
			sourceDir = updated.source_dir ?? sourceDir.trim();
			destinationDir = updated.destination_dir ?? destinationDir.trim();
			updateUrlProfileParam(updated.slug || updated.id);
			void queryClient.invalidateQueries({ queryKey: ['profiles'] });
			void queryClient.invalidateQueries({ queryKey: ['scrapers'] });
			void queryClient.invalidateQueries({ queryKey: ['profile-effective', updated.id] });
			toastStore.success(m.settings_profile_saved_toast(), 4000);
		} catch (err) {
			const msg = err instanceof Error ? err.message : String(err);
			error = msg;
			toastStore.error(msg, 5000);
		} finally {
			saving = false;
		}
	}

	async function createProfile(input: CreateProfileRequest): Promise<ProfileResponse> {
		const trimmedName = input.name?.trim() ?? '';
		if (!trimmedName) {
			throw new Error(m.settings_profile_name_required());
		}
		const created = await apiClient.createProfile({
			...input,
			name: trimmedName,
		});
		await queryClient.invalidateQueries({ queryKey: ['profiles'] });
		selectProfile(created.id, created.slug || created.id);
		toastStore.success(m.settings_profile_created_toast(), 4000);
		return created;
	}

	async function importYamlProfile(yaml: string): Promise<ProfileResponse> {
		if (!yaml.trim()) {
			throw new Error(m.settings_profile_yaml_required());
		}
		const imported = await apiClient.importProfile(yaml);
		await queryClient.invalidateQueries({ queryKey: ['profiles'] });
		selectProfile(imported.id, imported.slug || imported.id);
		toastStore.success(m.settings_profile_imported_toast(), 4000);
		return imported;
	}

	async function exportActiveProfile(): Promise<void> {
		if (!activeProfile) return;
		try {
			const yaml = await apiClient.exportProfile(activeProfile.id);
			const filename = `${activeProfile.slug || activeProfile.name || 'profile'}.yaml`;
			await saveYamlFile(filename, yaml);
			toastStore.success(m.settings_profile_exported_toast(), 4000);
		} catch (err) {
			const msg = err instanceof Error ? err.message : String(err);
			toastStore.error(msg, 5000);
		}
	}

	async function deleteActiveProfile(): Promise<void> {
		if (!activeProfile) return;
		const target = activeProfile;
		const confirmed = await confirmDialog(
			m.settings_profile_delete_confirm_title(),
			m.settings_profile_delete_confirm_desc({ name: target.name }),
			{ variant: 'danger', confirmLabel: m.settings_profile_delete() },
		);
		if (!confirmed) return;

		try {
			await apiClient.deleteProfile(target.id);
			selectProfile('default');
			await queryClient.invalidateQueries({ queryKey: ['profiles'] });
			void queryClient.invalidateQueries({ queryKey: ['scrapers'] });
			void queryClient.invalidateQueries({ queryKey: ['profile-effective', target.id] });
			toastStore.success(m.settings_profile_deleted_toast(), 4000);
		} catch (err) {
			const msg = err instanceof Error ? err.message : String(err);
			error = msg;
			toastStore.error(msg, 5000);
		}
	}

	return {
		get profiles() {
			return profiles;
		},
		get profilesLoading() {
			return profilesLoading;
		},
		get selectedProfileId() {
			return selectedProfileId;
		},
		get isCustomProfile() {
			return isCustomProfile;
		},
		get activeProfile() {
			return activeProfile;
		},
		get loading() {
			return loading;
		},
		get reloading() {
			return reloading;
		},
		get saving() {
			return saving;
		},
		get error() {
			return error;
		},
		set error(v) {
			error = v;
		},
		get name() {
			return name;
		},
		set name(v) {
			name = v;
		},
		get slug() {
			return slug;
		},
		set slug(v) {
			slug = v;
		},
		get description() {
			return description;
		},
		set description(v) {
			description = v;
		},
		get sourceDir() {
			return sourceDir;
		},
		set sourceDir(v) {
			sourceDir = v;
		},
		get destinationDir() {
			return destinationDir;
		},
		set destinationDir(v) {
			destinationDir = v;
		},
		get editedConfig() {
			return editedConfig;
		},
		set editedConfig(v) {
			editedConfig = v;
		},
		get editedSettingsConfig() {
			return editedSettingsConfig;
		},
		get baseConfig() {
			return baseConfig;
		},
		get overrides() {
			return overrides;
		},
		get overriddenSections() {
			return overriddenSections;
		},
		get profileScraperStore() {
			return profileScraperStore;
		},
		isSectionOverridden,
		resetSection,
		selectProfile,
		reloadActiveProfile,
		handleSaveProfile,
		createProfile,
		importYamlProfile,
		exportActiveProfile,
		deleteActiveProfile,
	};
}
