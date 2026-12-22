import { mkdirSync, rmSync } from 'node:fs';
import { writeFile } from 'node:fs/promises';
import { join } from 'node:path';

export const DEFAULT_INPUT_DIR = process.env.JAVINIZER_E2E_INPUT_DIR ?? '/tmp/javinizer-e2e-input';
export const DEFAULT_OUTPUT_DIR =
	process.env.JAVINIZER_E2E_OUTPUT_DIR ?? '/tmp/javinizer-e2e-output';

export const CANONICAL_FIXTURES: readonly string[] = [
	'GOOD-001.mp4',
	'FAIL-002.mp4',
	'FAIL-003.mp4',
	'MULTI-001-pt1.mp4',
	'MULTI-001-pt2.mp4',
] as const;

export async function ensureFixtureDirs(): Promise<void> {
	mkdirSync(DEFAULT_INPUT_DIR, { recursive: true });
	mkdirSync(DEFAULT_OUTPUT_DIR, { recursive: true });
	for (const name of CANONICAL_FIXTURES) {
		rmSync(join(DEFAULT_INPUT_DIR, name), { force: true });
	}
	await Promise.all(
		CANONICAL_FIXTURES.map((name) => writeFile(join(DEFAULT_INPUT_DIR, name), 'e2e')),
	);
}

export async function seedInputFiles(names: readonly string[]): Promise<void> {
	for (const name of names) {
		rmSync(join(DEFAULT_INPUT_DIR, name), { force: true });
	}
	await Promise.all(names.map((name) => writeFile(join(DEFAULT_INPUT_DIR, name), 'e2e')));
}
