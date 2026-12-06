import * as m from '$lib/paraglide/messages';
import { createMutation, useQueryClient } from '@tanstack/svelte-query';
import { untrack } from 'svelte';
import { apiClient } from '$lib/api/client';
import { createConfigQuery } from '$lib/query/queries';
import { toastStore } from '$lib/stores/toast';
import { applySavedLocale } from '$lib/i18n/locale';
import { ensureProxyProfilesInitialized as ensureProxyProfilesInitializedConfig } from '$lib/proxy/proxy-logic';
import type {
	Config,
	SettingsConfig,
	OpenAICompatibleTranslationConfig,
	AnthropicTranslationConfig,
	TranslationConfig,
} from '$lib/api/types';

export interface SaveConfigOptions {
	canSafelySave?: () => boolean;
	buildVerificationTokenPayload?: () => Record<string, string>;
	onSaved?: () => void;
}

export interface SettingsStore {
	config: Config | null;
	settingsConfig: SettingsConfig | null;
	configInitialized: boolean;
	readonly configVersion: number;
	loading: boolean;
	reloading: boolean;
	error: string | null;
	inputClass: string;
	selectClass: string;
	configQuery: ReturnType<typeof createConfigQuery>;
	reloadConfig: () => Promise<void>;
	handleSave: (options?: SaveConfigOptions) => void;
	saveConfigMutation: { isPending: boolean; mutate: (options?: SaveConfigOptions) => void };
	fetchTranslationModels: () => Promise<void>;
	fetchingTranslationModels: boolean;
	translationModelOptions: string[];
	ensureProxyProfilesInitialized: () => void;
	ensureTranslationConfig: () => void;
}

export function createSettingsStore(): SettingsStore {
	let config = $state<Config | null>(null);
	let settingsConfig = $derived(config as SettingsConfig | null);
	let configInitialized = $state(false);
	let configVersion = $state(0);
	const queryClient = useQueryClient();
	const configQuery = createConfigQuery();
	let loading = $derived(configQuery.isPending && !configQuery.data);
	let reloading = $state(false);
	let error = $state<string | null>(null);
	let fetchingTranslationModels = $state(false);
	let translationModelOptions = $state<string[]>([]);

	const inputClass =
		'w-full px-3 py-2 border rounded-md focus:ring-2 focus:ring-primary focus:border-primary transition-all bg-background text-sm';

	const selectClass =
		inputClass +
		' appearance-none bg-no-repeat bg-[right_0.5rem_center] bg-[length:1.25rem] pr-9 cursor-pointer' +
		" bg-[url(\"data:image/svg+xml;charset=utf-8,%3Csvg xmlns='http://www.w3.org/2000/svg' fill='none' viewBox='0 0 24 24' stroke='currentColor' stroke-width='2'%3E%3Cpath stroke-linecap='round' stroke-linejoin='round' d='M19 9l-7 7-7-7'/%3E%3C/svg%3E\")\"]";

	function ensureProxyProfilesInitialized(): void {
		ensureProxyProfilesInitializedConfig(config);
	}

	function ensureTranslationConfig(): void {
		if (!config) return;
		const cfg = config;
		if (!cfg.metadata) cfg.metadata = {};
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

		if (!translation.openai_compatible || typeof translation.openai_compatible !== 'object')
			translation.openai_compatible = {} as OpenAICompatibleTranslationConfig;
		if (!translation.openai_compatible.base_url)
			translation.openai_compatible.base_url = 'http://localhost:11434/v1';
		if (!translation.openai_compatible.model) translation.openai_compatible.model = '';
		if (!translation.openai_compatible.api_key) translation.openai_compatible.api_key = '';

		if (!translation.anthropic || typeof translation.anthropic !== 'object')
			translation.anthropic = {} as AnthropicTranslationConfig;
		if (!translation.anthropic.base_url)
			translation.anthropic.base_url = 'https://api.anthropic.com';
		if (!translation.anthropic.model) translation.anthropic.model = '';
		if (!translation.anthropic.api_key) translation.anthropic.api_key = '';
	}

	function applyConfigData(data: Config): void {
		config = JSON.parse(JSON.stringify(data));
		ensureProxyProfilesInitialized();
		ensureTranslationConfig();
		configVersion += 1;
	}

	$effect(() => {
		const data = configQuery.data;
		if (data && !configInitialized) {
			untrack(() => {
				configInitialized = true;
				applyConfigData(data);
			});
		}
	});

	async function reloadConfig() {
		reloading = true;
		try {
			await queryClient.refetchQueries({ queryKey: ['config'] }, { throwOnError: true });
			const data = configQuery.data;
			if (data) {
				applyConfigData(data);
			}
			error = null;
			toastStore.success(m.settings_config_reloaded_toast(), 4000);
		} catch (e) {
			const msg = e instanceof Error ? e.message : m.settings_config_reload_failed();
			error = null;
			toastStore.error(msg, 5000);
		} finally {
			reloading = false;
		}
	}

	const saveConfigMutation = createMutation(() => ({
		mutationFn: async (options?: SaveConfigOptions) => {
			if (options?.canSafelySave && !options.canSafelySave()) {
				throw new Error(m.settings_test_proxy_before_saving());
			}
			const payload = {
				...config,
				proxy_verification_tokens: options?.buildVerificationTokenPayload?.() ?? {},
			};
			await apiClient.request('/api/v1/config', {
				method: 'PUT',
				body: JSON.stringify(payload),
			});
			return options;
		},
		onSuccess: (options?: SaveConfigOptions) => {
			error = null;
			options?.onSaved?.();
			toastStore.success(m.settings_config_saved_toast(), 4000);
			void applySavedLocale(config?.ui?.language);
			void queryClient.invalidateQueries({ queryKey: ['config'] }).then(() => {
				const updated = queryClient.getQueryData<Config>(['config']);
				if (updated && config) {
					config.warnings = updated.warnings;
				} else if (updated) {
					applyConfigData(updated);
				}
			});
		},
		onError: (err: Error) => {
			error = err.message;
			toastStore.error(err.message, 5000);
		},
	}));

	function handleSave(options?: SaveConfigOptions) {
		if (!config) return;
		saveConfigMutation.mutate(options);
	}

	async function fetchTranslationModels() {
		const provider = config?.metadata?.translation?.provider;
		const configKey = provider === 'openai-compatible' ? 'openai_compatible' : provider;
		const translationSection = configKey
			? config?.metadata?.translation?.[configKey as keyof TranslationConfig]
			: undefined;
		const baseUrl = (translationSection as Record<string, string> | undefined)?.base_url;
		const apiKey = (translationSection as Record<string, string> | undefined)?.api_key;

		fetchingTranslationModels = true;
		try {
			const data = await apiClient.request<{ models: string[] }>('/api/v1/translation/models', {
				method: 'POST',
				body: JSON.stringify({ provider, base_url: baseUrl, api_key: apiKey }),
			});
			translationModelOptions = data.models || [];
		} catch (e) {
			const msg = e instanceof Error ? e.message : m.settings_models_fetch_failed();
			toastStore.error(msg, 5000);
			translationModelOptions = [];
		} finally {
			fetchingTranslationModels = false;
		}
	}

	return {
		get config() {
			return config;
		},
		set config(v) {
			config = v;
		},
		get settingsConfig() {
			return settingsConfig;
		},
		get configInitialized() {
			return configInitialized;
		},
		set configInitialized(v) {
			configInitialized = v;
		},
		get configVersion() {
			return configVersion;
		},
		get loading() {
			return loading;
		},
		get reloading() {
			return reloading;
		},
		get error() {
			return error ?? configQuery.error?.message ?? null;
		},
		set error(v) {
			error = v;
		},
		inputClass,
		selectClass,
		get configQuery() {
			return configQuery;
		},
		reloadConfig,
		handleSave,
		get saveConfigMutation() {
			return saveConfigMutation;
		},
		fetchTranslationModels,
		get fetchingTranslationModels() {
			return fetchingTranslationModels;
		},
		get translationModelOptions() {
			return translationModelOptions;
		},
		ensureProxyProfilesInitialized,
		ensureTranslationConfig,
	};
}
