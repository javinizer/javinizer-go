import type { Page } from '@playwright/test';

export interface ProgressFrame {
	job_id: string;
	file_index: number;
	file_path: string;
	status: string;
	progress: number;
	message: string;
	error?: string;
}
export const ORGANIZE_TERMINAL_STATUSES = ['organization_completed', 'update_completed'] as const;
export interface ProgressWebSocket {
	frames: ProgressFrame[];
	terminal: Promise<void>;
	close(): Promise<void>;
}

const closeWs = (page: Page) =>
	page
		.evaluate(() => (window as unknown as { __e2eWs?: WebSocket }).__e2eWs?.close())
		.catch(() => {});

export async function openProgressWebSocket(page: Page, jobId: string): Promise<ProgressWebSocket> {
	await page.goto('/');
	await page.waitForLoadState('domcontentloaded');
	const frames: ProgressFrame[] = [];
	const tag = Math.random().toString(36).slice(2);
	const names = {
		push: `e2ePushFrame_${tag}`,
		open: `e2eWsOpened_${tag}`,
		openFail: `e2eWsOpenFailed_${tag}`,
		termFail: `e2eWsTermFailed_${tag}`,
	};
	let resolveOpen!: () => void, rejectOpen!: (e: Error) => void;
	let resolveTerminal!: () => void, rejectTerminal!: (e: Error) => void;
	const opened = new Promise<void>((res, rej) => ((resolveOpen = res), (rejectOpen = rej)));
	const terminal = new Promise<void>(
		(res, rej) => ((resolveTerminal = res), (rejectTerminal = rej)),
	);
	await page.exposeFunction(names.push, (frame: ProgressFrame) => {
		if (frame.job_id !== jobId) return;
		frames.push(frame);
		if ((ORGANIZE_TERMINAL_STATUSES as readonly string[]).includes(frame.status)) resolveTerminal();
	});
	await page.exposeFunction(names.open, () => resolveOpen());
	await page.exposeFunction(names.openFail, (msg: string) => rejectOpen(new Error(msg)));
	await page.exposeFunction(names.termFail, (msg: string) => rejectTerminal(new Error(msg)));
	await page.evaluate((p) => {
		const w = window as unknown as Record<string, ((...a: unknown[]) => void) | undefined> & {
			__e2eWs?: WebSocket;
		};
		const ws = new WebSocket(`${location.origin.replace(/^http/, 'ws')}/ws/progress`);
		w.__e2eWs = ws;
		let didOpen = false;
		ws.onopen = () => ((didOpen = true), w[p.open]?.());
		ws.onerror = () => !didOpen && w[p.openFail]?.('websocket onerror before open');
		ws.onclose = (ev) =>
			w[didOpen ? p.termFail : p.openFail]?.(
				`websocket closed (code=${ev.code} reason=${JSON.stringify(ev.reason)} clean=${ev.wasClean})`,
			);
		ws.onmessage = (ev) => {
			try {
				w[p.push]?.(JSON.parse(ev.data as string));
			} catch {}
		};
		setTimeout(() => !didOpen && w[p.openFail]?.('ws open timeout (5s)'), 5_000);
	}, names);
	try {
		await opened;
	} catch (err) {
		await closeWs(page);
		throw err;
	}
	return { frames, terminal, close: () => closeWs(page) };
}
