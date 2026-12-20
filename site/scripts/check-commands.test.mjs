// node --test: fixture goldens and built pages in a temp dir, one case per rule in the checker.
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';

const script = join(dirname(fileURLToPath(import.meta.url)), 'check-commands.mjs');

function fixture(t, { goldens, commands, page }) {
	const dir = mkdtempSync(join(tmpdir(), 'check-commands-'));
	t.after(() => rmSync(dir, { recursive: true, force: true }));
	mkdirSync(join(dir, 'goldens'), { recursive: true });
	for (const file of goldens) writeFileSync(join(dir, 'goldens', file), 'a help screen\n');
	if (!page) {
		const list = commands.map(([slug, title]) => `<li><a href="#${slug}">${title}</a></li>`).join('');
		const sections = commands.map(([slug, title]) => `<section><h2 id="${slug}">${title}</h2></section>`).join('');
		page = `<!doctype html><html><body><a href="#_top">Skip</a><ul>${list}</ul>${sections}</body></html>`;
	}
	mkdirSync(join(dir, 'dist', 'reference', 'commands'), { recursive: true });
	writeFileSync(join(dir, 'dist', 'reference', 'commands', 'index.html'), page);
	return dir;
}

function check(dir) {
	const run = spawnSync(process.execPath, [script, join(dir, 'dist'), join(dir, 'goldens')], { encoding: 'utf8' });
	return { code: run.status, output: run.stdout + run.stderr };
}

const commands = [
	['box', 'box'],
	['box-apply', 'box apply'],
	['box-migrate-apply', 'box migrate apply'],
];
const goldens = ['box.txt', 'apply.txt', 'migrate-apply.txt'];

test('a screen and jump link for every golden passes and is counted', (t) => {
	const { code, output } = check(fixture(t, { goldens, commands }));
	assert.equal(code, 0, output);
	assert.match(output, /^commands: 3 screens match the help goldens$/m);
});

test('a golden with no screen fails', (t) => {
	const { code, output } = check(fixture(t, { goldens, commands: commands.slice(0, 2) }));
	assert.equal(code, 1);
	assert.match(output, /^help golden migrate-apply\.txt: no screen #box-migrate-apply \(box migrate apply\) in reference\/commands$/m);
});

test('a golden with no jump link fails', (t) => {
	const page = `<!doctype html><html><body>
		<section><h2 id="box">box</h2></section></body></html>`;
	const { code, output } = check(fixture(t, { goldens: ['box.txt'], commands: [], page }));
	assert.equal(code, 1);
	assert.match(output, /^help golden box\.txt: no jump link #box in reference\/commands$/m);
});

test('a heading that names a command with no golden fails', (t) => {
	const commands = [
		['box', 'box'],
		['box-doctor', 'box doctor'],
	];
	const { code, output } = check(fixture(t, { goldens: ['box.txt'], commands }));
	assert.equal(code, 1);
	assert.match(output, /^reference\/commands names box doctor \(#box-doctor\) with no help golden$/m);
});

test('a jump link that names a command with no golden fails', (t) => {
	const page = `<!doctype html><html><body><ul><li><a href="#box">box</a></li><li><a href="#box-doctor">box doctor</a></li></ul>
		<section><h2 id="box">box</h2></section></body></html>`;
	const { code, output } = check(fixture(t, { goldens: ['box.txt'], page }));
	assert.equal(code, 1);
	assert.match(output, /^reference\/commands jump link names box doctor \(#box-doctor\) with no help golden$/m);
});

test('a screen whose title disagrees with its golden fails', (t) => {
	const commands = [['box-apply', 'box remove']];
	const { code, output } = check(fixture(t, { goldens: ['apply.txt'], commands }));
	assert.equal(code, 1);
	assert.match(output, /^reference\/commands #box-apply heading is "box remove", want "box apply"$/m);
});

test('a missing reference page fails', (t) => {
	const dir = fixture(t, { goldens, commands });
	rmSync(join(dir, 'dist'), { recursive: true, force: true });
	const { code, output } = check(dir);
	assert.equal(code, 1);
	assert.match(output, /^commands: no reference page at /m);
});
