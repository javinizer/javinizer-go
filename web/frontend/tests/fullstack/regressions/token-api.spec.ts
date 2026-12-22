import { expect, test, type APIRequestContext } from '@playwright/test';
import { BACKEND_BASE, loginAgainstRealBackend } from '../helpers';

const TEST_PREFIX = 'e2e-token-';
interface Token {
	id: string;
	name: string;
	token_prefix: string;
}
interface CreatedToken extends Token {
	token: string;
}

const listTokens = async (api: APIRequestContext) => {
	const r = await api.get(`${BACKEND_BASE}/api/v1/tokens`);
	expect(r.ok()).toBeTruthy();
	return (await r.json()) as { tokens: Token[]; count: number };
};
const createToken = async (api: APIRequestContext, name?: string) => {
	const r = await api.post(`${BACKEND_BASE}/api/v1/tokens`, {
		data: name !== undefined ? { name } : {},
	});
	expect(r.ok(), await r.text()).toBeTruthy();
	return (await r.json()) as CreatedToken;
};
const revokeToken = async (api: APIRequestContext, id: string) =>
	expect((await api.delete(`${BACKEND_BASE}/api/v1/tokens/${id}`)).ok()).toBeTruthy();

test.describe('Token API: real CRUD against the e2emock backend', () => {
	test.afterEach(async ({ request }) => {
		const { tokens } = await listTokens(request);
		await Promise.all(
			tokens
				.filter((t) => t.name.startsWith(TEST_PREFIX))
				.map((t) => revokeToken(request, t.id).catch(() => {})),
		);
	});

	test('create with a name → list shows it → revoke removes it', async ({ request }) => {
		await loginAgainstRealBackend(request);
		const name = `${TEST_PREFIX}crud-${Date.now()}`;
		const created = await createToken(request, name);
		expect(created.token.length).toBeGreaterThan(20);
		expect(created).toMatchObject({ name });
		expect(created.id && created.token_prefix).toBeTruthy();
		const listed = await listTokens(request);
		expect(listed.count).toBe(listed.tokens.length);
		expect(listed.tokens.find((t) => t.id === created.id)).toMatchObject({
			name,
			token_prefix: created.token_prefix,
		});
		expect(JSON.stringify(listed)).not.toContain(created.token);
		await revokeToken(request, created.id);
		expect((await listTokens(request)).tokens.find((t) => t.id === created.id)).toBeUndefined();
	});

	test('create without a name → list shows it with an empty/default name', async ({ request }) => {
		await loginAgainstRealBackend(request);
		const created = await createToken(request, '');
		expect(created.id && created.token).toBeTruthy();
		expect((await listTokens(request)).tokens.find((t) => t.id === created.id)?.name).toBe('');
	});

	test('regenerate → new token string + prefix, same id + name', async ({ request }) => {
		await loginAgainstRealBackend(request);
		const name = `${TEST_PREFIX}regen-${Date.now()}`;
		const created = await createToken(request, name);
		const r = await request.post(`${BACKEND_BASE}/api/v1/tokens/${created.id}/regenerate`);
		expect(r.ok()).toBeTruthy();
		const regen = (await r.json()) as CreatedToken;
		expect(regen).toMatchObject({ id: created.id, name });
		expect(regen.token).not.toBe(created.token);
		expect(regen.token_prefix).toBeTruthy();
		const listed = await listTokens(request);
		expect(listed.tokens.find((t) => t.id === created.id)?.token_prefix).toBe(regen.token_prefix);
		expect(JSON.stringify(listed)).not.toContain(created.token);
	});

	test('revoke a non-existent token → 404', async ({ request }) => {
		await loginAgainstRealBackend(request);
		expect(
			(await request.delete(`${BACKEND_BASE}/api/v1/tokens/nonexistent-token-id-12345`)).status(),
		).toBe(404);
	});
});
