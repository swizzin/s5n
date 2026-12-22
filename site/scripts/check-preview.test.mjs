// node --test: fixture trees in a temp dir, one case per rule in the preview checker.
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';

const script = join(dirname(fileURLToPath(import.meta.url)), 'check-preview.mjs');
const ROBOTS = 'User-agent: *\nAllow: /\nDisallow: /next/\n';
const NOINDEX = '<meta name="robots" content="noindex, nofollow">';

const banner = (source) =>
	`<div class="preview-banner" data-preview-banner data-preview-source="${source}">` +
	`Unreleased documentation for ${source} — not a release. See the <a href="/">release documentation</a>.</div>`;
const page = (body, head = '') => `<!doctype html><html><head>${head}</head><body>${body}</body></html>`;

function site(t, files) {
	const dir = mkdtempSync(join(tmpdir(), 'check-preview-'));
	t.after(() => rmSync(dir, { recursive: true, force: true }));
	for (const [name, html] of Object.entries(files)) {
		mkdirSync(dirname(join(dir, name)), { recursive: true });
		writeFileSync(join(dir, name), html);
	}
	if (!('robots.txt' in files)) writeFileSync(join(dir, 'robots.txt'), ROBOTS);
	return dir;
}

function check(dir, source) {
	const env = { ...process.env };
	delete env.DOCS_PREVIEW_SOURCE;
	if (source) env.DOCS_PREVIEW_SOURCE = source;
	const run = spawnSync(process.execPath, [script, dir], { encoding: 'utf8', env });
	return { code: run.status, output: run.stdout + run.stderr };
}

test('preview pages with the banner and noindex pass and are counted', (t) => {
	const dir = site(t, {
		'index.html': page(banner('0.9.0-rc.1'), NOINDEX),
		'apps/index.html': page(banner('0.9.0-rc.1'), NOINDEX),
		'testing-this-release-candidate/index.html': page(banner('0.9.0-rc.1'), NOINDEX),
	});
	const { code, output } = check(dir, '0.9.0-rc.1');
	assert.equal(code, 0, output);
	assert.match(output, /^preview: 3 pages carry the banner and noindex for 0\.9\.0-rc\.1$/m);
});

test('a candidate preview that downloads stable box fails', (t) => {
	const html = page(banner('0.9.0-rc.1') + 'curl https://github.com/swizzin/s5n/releases/latest/download/sha256sums.txt', NOINDEX);
	const { code, output } = check(site(t, { 'index.html': html }), '0.9.0-rc.1');
	assert.equal(code, 1);
	assert.match(output, /^index\.html: downloads the latest stable box, not 0\.9\.0-rc\.1$/m);
});

test('a preview page with no banner fails', (t) => {
	const { code, output } = check(site(t, { 'index.html': page('hi', NOINDEX) }), 'develop @ abc');
	assert.equal(code, 1);
	assert.match(output, /^index\.html: no preview banner$/m);
});

test('a preview page with no noindex meta fails', (t) => {
	const { code, output } = check(site(t, { 'index.html': page(banner('develop @ abc')) }), 'develop @ abc');
	assert.equal(code, 1);
	assert.match(output, /^index\.html: no robots meta$/m);
});

test('a preview page with the wrong source or no release link fails', (t) => {
	const html = '<div data-preview-banner data-preview-source="0.9.0-rc.1">Unreleased documentation for 0.9.0-rc.1 — not a release.</div>';
	const { code, output } = check(site(t, { 'index.html': page(html, NOINDEX) }), 'develop @ abc');
	assert.equal(code, 1);
	assert.match(output, /^index\.html: banner source is "0\.9\.0-rc\.1", want "develop @ abc"$/m);
	assert.match(output, /^index\.html: banner text is "Unreleased documentation for 0\.9\.0-rc\.1 — not a release\.", want /m);
	assert.match(output, /^index\.html: banner has no link to the release documentation at \/$/m);
});

test('release pages without the banner or noindex pass and are counted', (t) => {
	const dir = site(t, {
		'index.html': page('hi'),
		'apps/index.html': page('app'),
	});
	const { code, output } = check(dir);
	assert.equal(code, 0, output);
	assert.match(output, /^release: 2 pages carry no preview banner or noindex$/m);
});

test('a release page with the banner or noindex fails', (t) => {
	const dir = site(t, { 'index.html': page(banner('develop @ abc'), NOINDEX) });
	const { code, output } = check(dir);
	assert.equal(code, 1);
	assert.match(output, /^index\.html: release page has the preview banner$/m);
	assert.match(output, /^index\.html: release page has robots meta "noindex, nofollow"$/m);
});

test('robots.txt must disallow /next/', (t) => {
	const dir = site(t, { 'index.html': page('hi') });
	writeFileSync(join(dir, 'robots.txt'), 'User-agent: *\nAllow: /\n');
	const { code, output } = check(dir);
	assert.equal(code, 1);
	assert.match(output, /^robots\.txt: does not disallow \/next\/$/m);
});

test('a missing tree fails', (t) => {
	const dir = site(t, { 'index.html': page('hi') });
	rmSync(dir, { recursive: true, force: true });
	const { code, output } = check(dir);
	assert.equal(code, 1);
	assert.match(output, /^release: no HTML pages in /m);
});
