import * as m from '$lib/paraglide/messages';
import { createMutation, useQueryClient } from '@tanstack/svelte-query';
import { untrack } from 'svelte';
import { apiClient } from '$lib/api/client';
import { getErrorMessage } from '$lib/utils';
import { createConfigQuery } from '$lib/query/queries';
import { toastStore } from '$lib/stores/toast';
import { applySavedLocale } from '$lib/i18n/locale';
import { ensureProxyProfilesInitialized as ensureProxyProfilesInitializedConfig } from '$lib/proxy/proxy-logic';
import { ensureTranslationConfig as ensureTranslationConfigDefaults } from './translation-config';
import type {
	Config,
	SettingsConfig,
	TranslationConfig,
	TranslationModelsRequest,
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
	invalidateConfig: () => void;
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
		ensureTranslationConfigDefaults(config);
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
			const msg = getErrorMessage(e, m.settings_config_reload_failed());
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
			await apiClient.updateConfig(payload);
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

	function invalidateConfig(): void {
		void queryClient.invalidateQueries({ queryKey: ['config'] });
	}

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
			const data = await apiClient.getTranslationModels({
				provider: provider as TranslationModelsRequest['provider'],
				base_url: baseUrl ?? '',
				api_key: apiKey ?? '',
			});
			translationModelOptions = data.models || [];
		} catch (e) {
			const msg = getErrorMessage(e, m.settings_models_fetch_failed());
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
		invalidateConfig,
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
