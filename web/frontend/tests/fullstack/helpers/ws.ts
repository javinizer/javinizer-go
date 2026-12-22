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

export async function openProgressWebSocket(page: Page, jobId: string): Promise<ProgressWebSocket> {
	await page.goto('/');
	await page.waitForLoadState('domcontentloaded');

	const frames: ProgressFrame[] = [];

	const tag = Math.random().toString(36).slice(2);
	const pushFn = `e2ePushFrame_${tag}`;
	const openFn = `e2eWsOpened_${tag}`;
	const openFailFn = `e2eWsOpenFailed_${tag}`;
	const termFailFn = `e2eWsTermFailed_${tag}`;

	let resolveOpen!: () => void;
	let rejectOpen!: (e: Error) => void;
	let resolveTerminal!: () => void;
	let rejectTerminal!: (e: Error) => void;
	const opened = new Promise<void>((resolve, reject) => {
		resolveOpen = resolve;
		rejectOpen = reject;
	});
	const terminal = new Promise<void>((resolve, reject) => {
		resolveTerminal = resolve;
		rejectTerminal = reject;
	});

	await page.exposeFunction(pushFn, (frame: ProgressFrame) => {
		if (frame.job_id !== jobId) return;
		frames.push(frame);
		if ((ORGANIZE_TERMINAL_STATUSES as readonly string[]).includes(frame.status)) {
			resolveTerminal();
		}
	});
	await page.exposeFunction(openFn, () => resolveOpen());
	await page.exposeFunction(openFailFn, (msg: string) => rejectOpen(new Error(msg)));
	await page.exposeFunction(termFailFn, (msg: string) => rejectTerminal(new Error(msg)));

	await page.evaluate(
		(p: { push: string; open: string; openFail: string; termFail: string }) => {
			const url = location.origin.replace(/^http/, 'ws') + '/ws/progress';
			const ws = new WebSocket(url);
			(window as unknown as { __e2eWs?: WebSocket }).__e2eWs = ws;
			let didOpen = false;
			const w = window as unknown as Record<string, ((...a: unknown[]) => void) | undefined>;
			ws.onopen = () => {
				didOpen = true;
				w[p.open]?.();
			};
			ws.onerror = () => {
				if (!didOpen) w[p.openFail]?.('websocket onerror before open');
			};
			ws.onclose = (ev) => {
				if (!didOpen) {
					w[p.openFail]?.(
						`websocket closed before open (code=${ev.code} reason=${JSON.stringify(ev.reason)} clean=${ev.wasClean})`,
					);
				} else {
					w[p.termFail]?.(
						`websocket closed mid-test (code=${ev.code} reason=${JSON.stringify(ev.reason)} clean=${ev.wasClean})`,
					);
				}
			};
			ws.onmessage = (ev) => {
				try {
					const frame = JSON.parse(ev.data as string) as ProgressFrame;
					w[p.push]?.(frame);
				} catch {}
			};
			setTimeout(() => {
				if (!didOpen) w[p.openFail]?.('ws open timeout (5s)');
			}, 5_000);
		},
		{ push: pushFn, open: openFn, openFail: openFailFn, termFail: termFailFn },
	);

	try {
		await opened;
	} catch (err) {
		await closeProgressWebSocket(page);
		throw err;
	}

	return {
		frames,
		terminal,
		close: () => closeProgressWebSocket(page),
	};
}

async function closeProgressWebSocket(page: Page): Promise<void> {
	await page
		.evaluate(() => {
			const ws = (window as unknown as { __e2eWs?: WebSocket }).__e2eWs;
			if (ws) ws.close();
		})
		.catch(() => {});
}
