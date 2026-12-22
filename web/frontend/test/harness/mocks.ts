import { vi } from 'vitest';

const noop = () => ({ duration: 0 });
export const noopTransitions = { fade: noop, fly: noop, slide: noop, scale: noop };

export function createToastMock() {
	return {
		success: vi.fn(),
		error: vi.fn(),
		info: vi.fn(),
		warning: vi.fn(),
		dismiss: vi.fn(),
		clear: vi.fn(),
	};
}

export function createMutationMock() {
	return (
		getOptions: () => {
			mutationFn: (variables: unknown) => Promise<unknown>;
			onSuccess?: (data: unknown, variables: unknown, context: unknown) => Promise<void> | void;
			onError?: (error: unknown, variables: unknown, context: unknown) => Promise<void> | void;
		},
	) => {
		const options = getOptions();
		return {
			mutate: vi.fn(),
			mutateAsync: async (variables: unknown) => {
				try {
					const data = await options.mutationFn(variables);
					await options.onSuccess?.(data, variables, undefined);
					return data;
				} catch (error) {
					await options.onError?.(error, variables, undefined);
					throw error;
				}
			},
			reset: vi.fn(),
			isPending: false,
		};
	};
}

export function createWebsocketMock<T = unknown>() {
	let messages: T[] = [];
	const subscribers = new Set<(state: { messages: T[] }) => void>();
	const notify = () => {
		for (const fn of subscribers) fn({ messages });
	};
	return {
		get messages() {
			return messages;
		},
		set messages(next: T[]) {
			messages = next;
		},
		subscribers,
		emit(next: T[]) {
			messages = next;
			notify();
		},
		clear() {
			messages = [];
			subscribers.clear();
		},
		store: {
			subscribe: (fn: (state: { messages: T[] }) => void) => {
				subscribers.add(fn);
				fn({ messages });
				return () => subscribers.delete(fn);
			},
			clearMessages: () => {
				messages = [];
				notify();
			},
		},
	};
}

export function createStorageMock(initial: Record<string, string> = {}) {
	const values = new Map<string, string>(Object.entries(initial));
	return {
		values,
		getItem: vi.fn((k: string) => values.get(k) ?? null),
		setItem: vi.fn((k: string, v: string) => void values.set(k, v)),
		removeItem: vi.fn((k: string) => void values.delete(k)),
	};
}

const wsRegistry = new Map<string, ReturnType<typeof createWebsocketMock<any>>>();

export function getWebsocketMock<T = unknown>(key: string) {
	let mock = wsRegistry.get(key);
	if (!mock) {
		mock = createWebsocketMock<T>();
		wsRegistry.set(key, mock);
	}
	return mock as ReturnType<typeof createWebsocketMock<T>>;
}
