import { vi } from 'vitest';

export function textResponse(body: string, status = 200, statusText?: string): Response {
	return {
		ok: status >= 200 && status < 300,
		status,
		statusText: statusText ?? (status >= 200 && status < 300 ? 'OK' : 'Error'),
		text: vi.fn().mockResolvedValue(body),
		json: vi.fn().mockImplementation(() => Promise.resolve(JSON.parse(body))),
	} as unknown as Response;
}

export function jsonResponse(data: unknown, status = 200, statusText?: string): Response {
	return textResponse(JSON.stringify(data), status, statusText);
}

export function abortError(): DOMException {
	return new DOMException('The operation was aborted.', 'AbortError');
}
