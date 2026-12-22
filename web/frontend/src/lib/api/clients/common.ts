import type {
	HealthResponse,
	ErrorResponse,
	AuthCredentialsRequest,
	AuthStatusResponse,
	VersionStatusResponse,
	DesktopUpgradeRequest,
	DesktopUpgradeResponse,
} from '../types';
import { browser } from '$app/environment';
import { isDesktopApp } from '$lib/utils/desktop';

const sessionStorageKey = 'javinizer_session';

function readStoredSession(): string | null {
	if (!browser) return null;
	try {
		return localStorage.getItem(sessionStorageKey);
	} catch {
		return null;
	}
}

function writeStoredSession(id: string): void {
	if (!browser) return;
	try {
		localStorage.setItem(sessionStorageKey, id);
	} catch {}
}

function clearStoredSession(): void {
	if (!browser) return;
	try {
		localStorage.removeItem(sessionStorageKey);
	} catch {}
}

export class ApiError extends Error {
	code?: string;
	params?: Record<string, unknown> | null;
	status?: number;

	constructor(
		message: string,
		code?: string,
		params?: Record<string, unknown> | null,
		status?: number,
	) {
		super(message);
		this.name = 'ApiError';
		this.code = code;
		this.params = params;
		this.status = status;
	}
}

export const REQUEST_TIMEOUT_CODE = 'REQUEST_TIMEOUT';

export interface RequestOptions extends RequestInit {
	timeoutMs?: number;
}

type QueryParams = Record<string, string | number | boolean | undefined | null>;

function createRequestAbortControl(options?: RequestOptions) {
	const timeoutMs = options?.timeoutMs;
	const callerSignal = options?.signal;
	if (!timeoutMs || !Number.isFinite(timeoutMs) || timeoutMs <= 0) {
		return { signal: callerSignal ?? undefined, timedOut: () => false, cleanup: () => undefined };
	}

	const controller = new AbortController();
	let timedOut = false;
	const abortFromCaller = () => controller.abort(callerSignal?.reason);
	if (callerSignal?.aborted) abortFromCaller();
	else callerSignal?.addEventListener('abort', abortFromCaller, { once: true });

	const timer = setTimeout(() => {
		timedOut = true;
		controller.abort();
	}, timeoutMs);

	return {
		signal: controller.signal,
		timedOut: () => timedOut,
		cleanup: () => {
			clearTimeout(timer);
			callerSignal?.removeEventListener('abort', abortFromCaller);
		},
	};
}

function isRequestAbortError(error: unknown): boolean {
	return (
		(error instanceof Error && error.name === 'AbortError') ||
		(typeof DOMException !== 'undefined' &&
			error instanceof DOMException &&
			error.name === 'AbortError')
	);
}

export class BaseClient {
	protected baseURL: string;
	private static sessionID: string | null = null;

	static setSessionID(id: string | null) {
		if (id) {
			BaseClient.sessionID = id;
			writeStoredSession(id);
		} else {
			BaseClient.sessionID = null;
			clearStoredSession();
		}
	}

	static getSessionID(): string | null {
		if (BaseClient.sessionID) return BaseClient.sessionID;
		const stored = readStoredSession();
		if (stored) BaseClient.sessionID = stored;
		return stored;
	}

	static appendSessionParam(url: string, sessionId = BaseClient.getSessionID()): string {
		if (!sessionId) return url;
		return `${url}${url.includes('?') ? '&' : '?'}session=${encodeURIComponent(sessionId)}`;
	}

	constructor(baseURL: string) {
		this.baseURL = baseURL;
	}

	protected withQuery(endpoint: string, params?: QueryParams): string {
		if (!params) return endpoint;
		const qp = new URLSearchParams();
		for (const [k, v] of Object.entries(params)) {
			if (v !== undefined && v !== null && v !== '' && v !== false && v !== 0) {
				qp.set(k, String(v));
			}
		}
		const qs = qp.toString();
		return qs ? `${endpoint}?${qs}` : endpoint;
	}

	protected async requestText(endpoint: string, options?: RequestOptions): Promise<string> {
		const url = `${this.baseURL}${endpoint}`;
		const fetchOptions = options ? { ...options } : {};
		delete fetchOptions.timeoutMs;
		const abortControl = createRequestAbortControl(options);

		try {
			const isFormData = typeof FormData !== 'undefined' && fetchOptions.body instanceof FormData;
			const sessionId = BaseClient.getSessionID();
			const response = await fetch(url, {
				credentials: 'same-origin',
				...fetchOptions,
				...(abortControl.signal ? { signal: abortControl.signal } : {}),
				headers: {
					...(isFormData ? {} : { 'Content-Type': 'application/json' }),
					...(sessionId ? { 'X-Session-ID': sessionId } : {}),
					...fetchOptions.headers,
				},
			});

			if (!response.ok) {
				let error: ErrorResponse;
				try {
					error = await response.json();
				} catch (cause) {
					if (abortControl.timedOut() || isRequestAbortError(cause)) throw cause;
					error = { error: `HTTP ${response.status}: ${response.statusText}` };
				}
				throw new ApiError(
					error.error || 'API request failed',
					error.code,
					error.params,
					response.status,
				);
			}

			return await response.text();
		} catch (error) {
			if (abortControl.timedOut()) throw new ApiError('Request timed out', REQUEST_TIMEOUT_CODE);
			throw error;
		} finally {
			abortControl.cleanup();
		}
	}

	public async request<T>(endpoint: string, options?: RequestOptions): Promise<T> {
		const text = await this.requestText(endpoint, options);
		return !text || !text.trim() ? (undefined as T) : (JSON.parse(text) as T);
	}

	protected send<T = void>(
		method: string,
		endpoint: string,
		body?: unknown,
		options?: RequestOptions,
	): Promise<T> {
		const init: RequestOptions = { ...options, method };
		if (body !== undefined) {
			init.body =
				typeof FormData !== 'undefined' && body instanceof FormData ? body : JSON.stringify(body);
		}
		return this.request<T>(endpoint, init);
	}

	protected post<T = void>(endpoint: string, body?: unknown, options?: RequestOptions): Promise<T> {
		return this.send<T>('POST', endpoint, body, options);
	}

	protected put<T = void>(endpoint: string, body?: unknown, options?: RequestOptions): Promise<T> {
		return this.send<T>('PUT', endpoint, body, options);
	}

	protected patch<T = void>(
		endpoint: string,
		body?: unknown,
		options?: RequestOptions,
	): Promise<T> {
		return this.send<T>('PATCH', endpoint, body, options);
	}

	protected del<T = void>(endpoint: string, options?: RequestOptions): Promise<T> {
		return this.send<T>('DELETE', endpoint, undefined, options);
	}
}

export function getAPIBaseURL(): string {
	if (isDesktopApp()) return '';
	if (import.meta.env.DEV && import.meta.env.VITE_API_URL) return import.meta.env.VITE_API_URL;
	return '';
}

export class AuthClient extends BaseClient {
	getAuthStatus = () => this.request<AuthStatusResponse>('/api/v1/auth/status');
	setupAuth = (credentials: AuthCredentialsRequest) =>
		this.post<AuthStatusResponse>('/api/v1/auth/setup', credentials);
	loginAuth = (credentials: AuthCredentialsRequest) =>
		this.post<AuthStatusResponse>('/api/v1/auth/login', credentials);
	logoutAuth = () => this.post<{ message: string }>('/api/v1/auth/logout');
}

export class SystemClient extends BaseClient {
	health = () => this.request<HealthResponse>('/health');
	getVersionStatus = () => this.request<VersionStatusResponse>('/api/v1/version');
	checkVersion = () => this.post<VersionStatusResponse>('/api/v1/version/check');
	getCurrentWorkingDirectory = () => this.request<{ path: string }>('/api/v1/cwd');
	upgradeDesktop = (request: DesktopUpgradeRequest) =>
		this.post<DesktopUpgradeResponse>('/api/v1/desktop/upgrade', request);

	getPreviewImageURL(imageURL: string): string {
		return this.withSessionParam(
			`${this.baseURL}/api/v1/temp/image?url=${encodeURIComponent(imageURL)}`,
		);
	}

	withSessionParam(url: string): string {
		if (!isDesktopApp() || !url.includes('/api/v1/')) return url;
		return BaseClient.appendSessionParam(url);
	}
}
