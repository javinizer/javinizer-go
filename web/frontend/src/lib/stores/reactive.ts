type Accessor<V> = readonly [get: () => V, set: (v: V) => void];

export function forwardRead<
	T extends object,
	S extends object,
	const K extends readonly (keyof S)[],
>(target: T, source: S, keys: K): T & Readonly<Pick<S, K[number]>> {
	for (const key of keys) {
		Object.defineProperty(target, key, {
			enumerable: true,
			configurable: true,
			get: () => source[key],
		});
	}
	return target as T & Readonly<Pick<S, K[number]>>;
}

export function forwardState<
	T extends object,
	S extends object,
	const K extends readonly (keyof S)[],
>(target: T, source: S, keys: K): T & Pick<S, K[number]> {
	for (const key of keys) {
		Object.defineProperty(target, key, {
			enumerable: true,
			configurable: true,
			get: () => source[key],
			set: (v: S[K[number]]) => {
				source[key] = v;
			},
		});
	}
	return target as T & Pick<S, K[number]>;
}

export function defineGetters<T extends object, G extends Record<string, () => unknown>>(
	target: T,
	getters: G,
): T & { readonly [K in keyof G]: ReturnType<G[K]> } {
	for (const key of Object.keys(getters)) {
		Object.defineProperty(target, key, {
			enumerable: true,
			configurable: true,
			get: getters[key],
		});
	}
	return target as T & { readonly [K in keyof G]: ReturnType<G[K]> };
}

export function defineAccessors<
	T extends object,
	// eslint-disable-next-line @typescript-eslint/no-explicit-any
	A extends Record<string, Accessor<any>>,
>(target: T, accessors: A): T & { [K in keyof A]: ReturnType<A[K][0]> } {
	for (const key of Object.keys(accessors)) {
		const [get, set] = accessors[key];
		Object.defineProperty(target, key, { enumerable: true, configurable: true, get, set });
	}
	return target as T & { [K in keyof A]: ReturnType<A[K][0]> };
}
