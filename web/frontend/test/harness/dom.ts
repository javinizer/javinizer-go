import { fireEvent, render, within } from '@testing-library/svelte';
import type { QueryClient } from '@tanstack/svelte-query';
import { afterAll, beforeAll } from 'vitest';
import QueryClientWrapper from '$lib/components/QueryClientWrapper.svelte';
import { createMemoryStorage, createTestQueryClient } from '$lib/test-setup';

export function createTrackedQueryClient(clients?: QueryClient[]): QueryClient {
	const client = createTestQueryClient({
		defaultOptions: {
			queries: { retry: false, gcTime: 0 },
			mutations: { retry: false, gcTime: 0 },
		},
	});
	clients?.push(client);
	return client;
}

export function createQueryClientTracker() {
	const clients: QueryClient[] = [];
	return {
		clients,
		create: () => createTrackedQueryClient(clients),
		clear: () => {
			clients.splice(0).forEach((client) => client.clear());
		},
	};
}

export function renderWithQuery(
	component: unknown,
	props: Record<string, unknown> = {},
	client: QueryClient = createTrackedQueryClient(),
) {
	return {
		...render(component as Parameters<typeof render>[0], props as never, {
			wrapper: QueryClientWrapper,
			wrapperProps: { client },
		}),
		client,
	};
}

export function useMemoryStorage() {
	const savedSession = (globalThis as { sessionStorage?: Storage }).sessionStorage;
	const savedLocal = (globalThis as { localStorage?: Storage }).localStorage;
	beforeAll(() => {
		(globalThis as { sessionStorage?: Storage }).sessionStorage = createMemoryStorage();
		(globalThis as { localStorage?: Storage }).localStorage = createMemoryStorage();
	});
	afterAll(() => {
		(globalThis as { sessionStorage?: Storage }).sessionStorage = savedSession;
		(globalThis as { localStorage?: Storage }).localStorage = savedLocal;
	});
}

type QueryTarget =
	| HTMLElement
	| {
			getByRole: (role: string, options?: { name?: string | RegExp }) => HTMLElement;
			getAllByRole: (role: string, options?: { name?: string | RegExp }) => HTMLElement[];
			getByLabelText: (label: string | RegExp) => HTMLElement;
	  };

const resolveQueries = (target: QueryTarget) =>
	target instanceof HTMLElement ? within(target) : target;

export function btn(target: QueryTarget, name: string | RegExp, index?: number): HTMLButtonElement {
	const q = resolveQueries(target);
	if (index === undefined) return q.getByRole('button', { name }) as HTMLButtonElement;
	const list = q.getAllByRole('button', { name }) as HTMLButtonElement[];
	return (index < 0 ? list.at(index)! : list[index]) as HTMLButtonElement;
}

export function radio(target: QueryTarget, name: string | RegExp): HTMLInputElement {
	return resolveQueries(target).getByRole('radio', { name }) as HTMLInputElement;
}

export function fieldVal(target: QueryTarget, label: string | RegExp): string {
	return (resolveQueries(target).getByLabelText(label) as HTMLInputElement).value;
}

export function setField(target: QueryTarget, label: string | RegExp, value: string) {
	return fireEvent.input(resolveQueries(target).getByLabelText(label), { target: { value } });
}

export function stubResizeObserver() {
	if (typeof globalThis.ResizeObserver === 'undefined') {
		globalThis.ResizeObserver = class {
			observe() {}
			unobserve() {}
			disconnect() {}
		} as unknown as typeof ResizeObserver;
	}
}

export function stubElementAnimations() {
	Object.defineProperty(Element.prototype, 'animate', {
		configurable: true,
		value: () => ({ cancel: () => {}, finished: Promise.resolve(), onfinish: null }),
	});
	Object.defineProperty(Element.prototype, 'getAnimations', {
		configurable: true,
		value: () => [],
	});
}
