// node --test: the chart guide's login path table matches the chart's catalog. The table
// is written by hand; this fails when an app, a bypass path or a keep-behind path drifts.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';
import YAML from 'yaml';

const here = dirname(fileURLToPath(import.meta.url));
const catalogFile = join(here, '..', '..', 'charts', 's5n', 'catalog.yaml');
const guideFile = join(here, '..', 'src', 'content', 'docs', 'guides', 'helm.mdx');

function expectedFromCatalog() {
	const catalog = YAML.parse(readFileSync(catalogFile, 'utf8'));
	// Bazarr's own pages hold its API key, so its path ends with the slash.
	const path = (app, p) => `/${app}${p}${app === 'bazarr' ? '/' : ''}`;
	const apps = new Map();
	for (const [app, entry] of Object.entries(catalog.apps)) {
		const bypass = (entry.clientPaths ?? []).map((p) => path(app, p)).sort();
		const behind = (entry.portalPaths ?? []).map((p) => path(app, p)).sort();
		if (bypass.length || behind.length) apps.set(app, { bypass, behind });
	}
	return apps;
}

function pathsIn(cell) {
	return [...cell.matchAll(/`([^`]+)`/g)].map((m) => m[1]).sort();
}

function documentedFromGuide() {
	const lines = readFileSync(guideFile, 'utf8').split('\n');
	const start = lines.findIndex((line) => line.trim() === '## Paths that bypass the login');
	assert.notEqual(start, -1, 'helm.mdx has no "Paths that bypass the login" section');
	const rest = lines.slice(start + 1);
	const end = rest.findIndex((line) => line.startsWith('## '));
	const section = end === -1 ? rest : rest.slice(0, end);
	const apps = new Map();
	for (const line of section) {
		const row = /^\|\s*`([^`]+)`\s*\|([^|]*)\|([^|]*)\|\s*$/.exec(line);
		if (!row) continue;
		apps.set(row[1], { bypass: pathsIn(row[2]), behind: pathsIn(row[3]) });
	}
	return apps;
}

test('the chart guide lists every login bypass and keep-behind path the chart has', () => {
	const expected = expectedFromCatalog();
	const documented = documentedFromGuide();
	assert.ok(expected.size > 0, 'the catalog names no app with login paths');
	assert.ok(documented.size > 0, 'the chart guide table has no app rows');
	assert.deepEqual([...documented.keys()].sort(), [...expected.keys()].sort(),
		'the chart guide table and the catalog name different apps');
	for (const [app, want] of expected) {
		assert.deepEqual(documented.get(app), want, `${app}'s login paths in helm.mdx differ from the catalog`);
	}
});

function rulesFromGuide() {
	const block = /```yaml title="configuration.yml"\n([\s\S]*?)```/.exec(readFileSync(guideFile, 'utf8'));
	assert.ok(block, 'helm.mdx has no Authelia rules');
	return YAML.parse(block[1]).access_control.rules;
}

function policyFor(rules, address) {
	const decoded = decodeURIComponent(address);
	return rules.find((rule) => !rule.resources || rule.resources.some((r) => new RegExp(r).test(decoded))).policy;
}

test("the guide's Authelia rules open every bypass path and nothing beside it", () => {
	const rules = rulesFromGuide();
	const want = (address, policy) => assert.equal(policyFor(rules, address), policy, address);
	for (const [app, { bypass, behind }] of expectedFromCatalog()) {
		want(`/${app}/`, 'one_factor');
		want(`/${app}/settings`, 'one_factor');
		for (const p of bypass) {
			const path = p.replace(/\/$/, '');
			want(`${path}/x?y=1`, 'bypass');
			want(`${path}x`, 'one_factor');
			want(`${path}%3B`, 'one_factor');
			want(`${path}%23`, 'one_factor');
			// Authelia reads %3F as the ? these two need after the path itself.
			const query = app === 'sabnzbd' || app === 'nzbhydra2' ? 'bypass' : 'one_factor';
			want(`${path}%3F`, query);
			want(`${path}?y=1`, query);
		}
		for (const p of behind) {
			want(p, 'one_factor');
			want(`${p}/x`, 'one_factor');
		}
	}
	for (const address of ['/bazarr/api%3F', '/bazarr/api?', '/bazarr/api', '/syncthing/rest/%64ebug/support']) {
		want(address, 'one_factor');
	}
});
