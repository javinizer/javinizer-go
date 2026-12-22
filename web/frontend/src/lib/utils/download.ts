import { isDesktopApp } from '$lib/utils/desktop';

export interface SaveFileResult {
	saved: boolean;
	path?: string;
}

interface SaveFileErrorBody {
	error?: string;
}

export async function saveTextFile(
	filename: string,
	content: string,
	mimeType: string,
): Promise<SaveFileResult> {
	if (isDesktopApp()) {
		const resp = await fetch(`/desktop/save-file?filename=${encodeURIComponent(filename)}`, {
			method: 'POST',
			headers: { 'Content-Type': 'application/octet-stream' },
			body: content,
		});
		if (!resp.ok) {
			let detail = `HTTP ${resp.status}`;
			try {
				const body = (await resp.json()) as SaveFileErrorBody;
				if (body.error) detail = body.error;
			} catch {}
			throw new Error(detail);
		}
		return (await resp.json()) as SaveFileResult;
	}

	const blob = new Blob([content], { type: mimeType });
	const url = URL.createObjectURL(blob);
	const a = document.createElement('a');
	a.href = url;
	a.download = filename;
	document.body.appendChild(a);
	a.click();
	document.body.removeChild(a);
	URL.revokeObjectURL(url);
	return { saved: true };
}

export async function saveJsonFile(filename: string, data: unknown): Promise<SaveFileResult> {
	return saveTextFile(filename, JSON.stringify(data, null, 2), 'application/json');
}

export async function saveYamlFile(filename: string, yaml: string): Promise<SaveFileResult> {
	return saveTextFile(filename, yaml, 'application/x-yaml');
}
