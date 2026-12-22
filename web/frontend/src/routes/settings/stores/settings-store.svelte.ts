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

const INPUT_CLASS =
	'w-full px-3 py-2 border rounded-md focus:ring-2 focus:ring-primary focus:border-primary transition-all bg-background text-sm';

const SELECT_CLASS =
	INPUT_CLASS +
	' appearance-none bg-no-repeat bg-[right_0.5rem_center] bg-[length:1.25rem] pr-9 cursor-pointer' +
	" bg-[url(\"data:image/svg+xml;charset=utf-8,%3Csvg xmlns='http://www.w3.org/2000/svg' fill='none' viewBox='0 0 24 24' stroke='currentColor' stroke-width='2'%3E%3Cpath stroke-linecap='round' stroke-linejoin='round' d='M19 9l-7 7-7-7'/%3E%3C/svg%3E\")\"]";

class SettingsStoreImpl implements SettingsStore {
	config = $state<Config | null>(null);
	settingsConfig = $derived(this.config as SettingsConfig | null);
	configInitialized = $state(false);
	configVersion = $state(0);
	reloading = $state(false);
	#error = $state<string | null>(null);
	fetchingTranslationModels = $state(false);
	translationModelOptions = $state<string[]>([]);
	inputClass = INPUT_CLASS;
	selectClass = SELECT_CLASS;
	private queryClient = useQueryClient();
	configQuery = createConfigQuery();
	loading = $derived(this.configQuery.isPending && !this.configQuery.data);

	get error(): string | null {
		return this.#error ?? this.configQuery.error?.message ?? null;
	}
	set error(v: string | null) {
		this.#error = v;
	}

	saveConfigMutation = createMutation(() => ({
		mutationFn: async (options?: SaveConfigOptions) => {
			if (options?.canSafelySave && !options.canSafelySave()) {
				throw new Error(m.settings_test_proxy_before_saving());
			}
			await apiClient.updateConfig({
				...this.config,
				proxy_verification_tokens: options?.buildVerificationTokenPayload?.() ?? {},
			});
			return options;
		},
		onSuccess: (options?: SaveConfigOptions) => {
			this.#error = null;
			options?.onSaved?.();
			toastStore.success(m.settings_config_saved_toast(), 4000);
			void applySavedLocale(this.config?.ui?.language);
			void this.queryClient.invalidateQueries({ queryKey: ['config'] }).then(() => {
				const updated = this.queryClient.getQueryData<Config>(['config']);
				if (updated && this.config) this.config.warnings = updated.warnings;
				else if (updated) this.applyConfigData(updated);
			});
		},
		onError: (err: Error) => {
			this.#error = err.message;
			toastStore.error(err.message, 5000);
		},
	}));

	constructor() {
		$effect(() => {
			const data = this.configQuery.data;
			if (data && !this.configInitialized) {
				untrack(() => {
					this.configInitialized = true;
					this.applyConfigData(data);
				});
			}
		});
	}

	ensureProxyProfilesInitialized = (): void => {
		ensureProxyProfilesInitializedConfig(this.config);
	};

	ensureTranslationConfig = (): void => {
		ensureTranslationConfigDefaults(this.config);
	};

	private applyConfigData(data: Config): void {
		this.config = JSON.parse(JSON.stringify(data));
		this.ensureProxyProfilesInitialized();
		this.ensureTranslationConfig();
		this.configVersion += 1;
	}

	reloadConfig = async () => {
		this.reloading = true;
		try {
			await this.queryClient.refetchQueries({ queryKey: ['config'] }, { throwOnError: true });
			if (this.configQuery.data) this.applyConfigData(this.configQuery.data);
			this.#error = null;
			toastStore.success(m.settings_config_reloaded_toast(), 4000);
		} catch (e) {
			this.#error = null;
			toastStore.error(getErrorMessage(e, m.settings_config_reload_failed()), 5000);
		} finally {
			this.reloading = false;
		}
	};

	invalidateConfig = (): void => {
		void this.queryClient.invalidateQueries({ queryKey: ['config'] });
	};

	handleSave = (options?: SaveConfigOptions) => {
		if (!this.config) return;
		this.saveConfigMutation.mutate(options);
	};

	fetchTranslationModels = async () => {
		const provider = this.config?.metadata?.translation?.provider;
		const configKey = provider === 'openai-compatible' ? 'openai_compatible' : provider;
		const translationSection = configKey
			? this.config?.metadata?.translation?.[configKey as keyof TranslationConfig]
			: undefined;
		const rec = translationSection as Record<string, string> | undefined;

		this.fetchingTranslationModels = true;
		try {
			const data = await apiClient.getTranslationModels({
				provider: provider as TranslationModelsRequest['provider'],
				base_url: rec?.base_url ?? '',
				api_key: rec?.api_key ?? '',
			});
			this.translationModelOptions = data.models || [];
		} catch (e) {
			toastStore.error(getErrorMessage(e, m.settings_models_fetch_failed()), 5000);
			this.translationModelOptions = [];
		} finally {
			this.fetchingTranslationModels = false;
		}
	};
}

export function createSettingsStore(): SettingsStore {
	return new SettingsStoreImpl();
}
