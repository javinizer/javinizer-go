import type {
	Config,
	ProxyTestRequest,
	ProxyTestResponse,
	TranslationModelsRequest,
	TranslationModelsResponse,
	DeepLUsageRequest,
	DeepLUsageResponse,
	SecurityUpdateRequest,
	SecurityUpdateResponse,
} from '../types';
import { BaseClient } from './common';

export class ConfigClient extends BaseClient {
	getConfig(): Promise<Config> {
		return this.request('/api/v1/config');
	}
	updateConfig(
		payload: Partial<Config> & { proxy_verification_tokens?: Record<string, string> },
	): Promise<unknown> {
		return this.put('/api/v1/config', payload);
	}
	testProxy(request: ProxyTestRequest): Promise<ProxyTestResponse> {
		return this.post('/api/v1/proxy/test', request);
	}
	getTranslationModels(request: TranslationModelsRequest): Promise<TranslationModelsResponse> {
		return this.post('/api/v1/translation/models', request);
	}
	getDeepLUsage(request: DeepLUsageRequest): Promise<DeepLUsageResponse> {
		return this.post('/api/v1/translation/deepl/usage', request);
	}
	updateSecurityConfig(request: SecurityUpdateRequest): Promise<SecurityUpdateResponse> {
		return this.put('/api/v1/config/security', request);
	}
}
