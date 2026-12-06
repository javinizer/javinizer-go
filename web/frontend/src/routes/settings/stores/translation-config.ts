import type {
	AnthropicTranslationConfig,
	Config,
	OpenAICompatibleTranslationConfig,
} from '$lib/api/types';

export function ensureTranslationConfig(cfg: Config | null): void {
	if (!cfg) return;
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
}
