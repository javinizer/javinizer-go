import { QueryClient, type QueryClientConfig } from '@tanstack/svelte-query';

if (typeof window !== 'undefined' && !window.matchMedia) {
	window.matchMedia = (query: string): MediaQueryList => ({
		matches: false,
		media: query,
		onchange: null,
		addEventListener: () => {},
		removeEventListener: () => {},
		addListener: () => {},
		removeListener: () => {},
		dispatchEvent: () => false,
	});
}

if (typeof Element !== 'undefined' && !Element.prototype.animate) {
	Element.prototype.animate = function () {
		const animation = {
			onfinish: null as (() => void) | null,
			oncancel: null as (() => void) | null,
			effect: null,
			playState: 'finished',
			currentTime: 0,
			finished: Promise.resolve(),
			cancel() {},
			play() {},
			pause() {},
			finish() {
				animation.onfinish?.();
			},
			addEventListener() {},
			removeEventListener() {},
		};
		queueMicrotask(() => animation.onfinish?.());
		return animation as unknown as Animation;
	};
}

if (typeof Element !== 'undefined' && !Element.prototype.getAnimations) {
	Element.prototype.getAnimations = function () {
		return [];
	};
}

export function createMemoryStorage(): Storage {
	const store = new Map<string, string>();
	return {
		get length() {
			return store.size;
		},
		clear: () => {
			store.clear();
		},
		getItem: (key: string) => (store.has(key) ? (store.get(key) as string) : null),
		key: (index: number) => Array.from(store.keys())[index] ?? null,
		removeItem: (key: string) => {
			store.delete(key);
		},
		setItem: (key: string, value: string) => {
			store.set(key, String(value));
		},
	};
}

export function createTestQueryClient(config?: QueryClientConfig): QueryClient {
	return new QueryClient({
		...config,
		defaultOptions: {
			...config?.defaultOptions,
			queries: {
				retry: false,
				...config?.defaultOptions?.queries,
			},
		},
	});
}
