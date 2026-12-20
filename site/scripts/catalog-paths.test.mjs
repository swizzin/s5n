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
	const path = (app, p) => `/${app}${p}`;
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
