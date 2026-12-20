// node --test: fixture trees in a temp dir, one case per rule in the checker.
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';

const script = join(dirname(fileURLToPath(import.meta.url)), 'check-links.mjs');

function site(files) {
	const dir = mkdtempSync(join(tmpdir(), 'check-links-'));
	for (const [name, html] of Object.entries(files)) {
		mkdirSync(dirname(join(dir, name)), { recursive: true });
		writeFileSync(join(dir, name), html);
	}
	return dir;
}

function check(dir, env = {}) {
	const clean = { ...process.env };
	delete clean.DOCS_BASE;
	const run = spawnSync(process.execPath, [script, dir], { encoding: 'utf8', env: { ...clean, ...env } });
	return { code: run.status, output: run.stdout + run.stderr };
}

function cleanup(t, dir) {
	t.after(() => rmSync(dir, { recursive: true, force: true }));
	return dir;
}

const page = (body) => `<!doctype html><html><body>${body}</body></html>`;

test('a good link passes and is counted', (t) => {
	const dir = cleanup(t, site({ 'index.html': page('<a href="/app/">App</a>'), 'app/index.html': page('hi') }));
	const { code, output } = check(dir);
	assert.equal(code, 0);
	assert.match(output, /^links: 1 checked on 2 pages$/m);
});

test('a link to a page that is not there fails', (t) => {
	const { code, output } = check(cleanup(t, site({ 'index.html': page('<a href="/nope/">Nope</a>') })));
	assert.equal(code, 1);
	assert.match(output, /^\/: \/nope\/: no such page$/m);
});

test('a broken anchor on the same page fails', (t) => {
	const { code, output } = check(cleanup(t, site({ 'index.html': page('<a href="#gone">Gone</a>') })));
	assert.equal(code, 1);
	assert.match(output, /^\/: #gone: no such anchor$/m);
});

test('a broken anchor on another page fails', (t) => {
	const files = { 'index.html': page('<a href="/app/#gone">Gone</a>'), 'app/index.html': page('<h2 id="here">hi</h2>') };
	assert.match(check(cleanup(t, site(files))).output, /^\/: \/app\/#gone: no such anchor$/m);
});

test('a good anchor on another page passes, and an empty or #top one needs no id', (t) => {
	const files = {
		'index.html': page('<a href="/app/#here">Here</a> <a href="/app/#">Top</a> <a href="/app/#top">Top</a>'),
		'app/index.html': page('<h2 id="here">hi</h2>'),
	};
	const { code, output } = check(cleanup(t, site(files)));
	assert.equal(code, 0, output);
});

test('an absolute same-origin link is internal and checked', (t) => {
	const { code, output } = check(cleanup(t, site({ 'index.html': page('<a href="https://s5n.swizzin.ltd/nope/">Nope</a>') })));
	assert.equal(code, 1);
	assert.match(output, /no such page/);
});

test('an external link is ignored, not fetched', (t) => {
	const body = '<a href="https://example.com/x">x</a> <a href="mailto:a@example.com">m</a> <a href="/here/">ok</a>';
	const { code, output } = check(cleanup(t, site({ 'index.html': page(body), 'here/index.html': page('hi') })));
	assert.equal(code, 0, output);
	assert.match(output, /^links: 1 checked on 2 pages$/m);
});

test('an entity-encoded href is decoded before it is followed', (t) => {
	const { code, output } = check(cleanup(t, site({ 'index.html': page('<a href="&#47;app&#47;">App</a>'), 'app/index.html': page('hi') })));
	assert.equal(code, 0, output);
});

test('a percent-encoded fragment is decoded before it is compared', (t) => {
	const files = { 'index.html': page('<a href="/other/#caf%C3%A9">Café</a>'), 'other/index.html': page('<h2 id="café">Café</h2>') };
	assert.equal(check(cleanup(t, site(files))).code, 0);
});

test('text inside script, style and comments is not a link', (t) => {
	const body = '<script>var s = \'<a href="/script/\">x</a>\';</script><style>/* <a href="/style/">x</a> */</style>'
		+ '<!-- <a href="/comment/">x</a> --><a href="/here/">ok</a>';
	const { code, output } = check(cleanup(t, site({ 'index.html': page(body), 'here/index.html': page('hi') })));
	assert.equal(code, 0, output);
});

test('links in <head> are checked too', (t) => {
	const html = '<html><head><link rel="canonical" href="https://s5n.swizzin.ltd/nope/"></head><body></body></html>';
	assert.equal(check(cleanup(t, site({ 'index.html': html }))).code, 1);
});

test('a missing dist fails', (t) => {
	const { code, output } = check(join(cleanup(t, site({})), 'dist'));
	assert.equal(code, 1);
	assert.match(output, /no HTML pages/);
});

test('an empty dist fails', (t) => {
	const { code, output } = check(cleanup(t, site({ 'a.txt': 'x' })));
	assert.equal(code, 1);
	assert.match(output, /no HTML pages/);
});

test('a dist with no links fails', (t) => {
	const { code, output } = check(cleanup(t, site({ 'index.html': page('nothing') })));
	assert.equal(code, 1);
	assert.match(output, /no links found/);
});

test('unquoted and single-quoted attributes are read', (t) => {
	const body = "<a href='/one/'>one</a> <img src=/two.svg> <a href=/three/>three</a>";
	const dir = cleanup(t, site({ 'index.html': page(body), 'one/index.html': page(''), 'two.svg': '', 'three/index.html': page('') }));
	const { code, output } = check(dir);
	assert.equal(code, 0, output);
	assert.match(output, /^links: 3 checked on 3 pages$/m);
});

test('srcset candidates are checked, and a broken one fails', (t) => {
	const dir = cleanup(t, site({ 'index.html': page('<img srcset="/a.png 1x, /nope.png 2x">'), 'a.png': '' }));
	const { code, output } = check(dir);
	assert.equal(code, 1);
	assert.match(output, /\/nope\.png: no such page/);
});

test('a fragment on a non-HTML file is ignored', (t) => {
	const dir = cleanup(t, site({ 'index.html': page('<a href="/doc.pdf#page=2">pdf</a>'), 'doc.pdf': '' }));
	assert.equal(check(dir).code, 0);
});

test('a path may not escape dist', (t) => {
	const { code, output } = check(cleanup(t, site({ 'index.html': page('<a href="/%2e%2e/secret.html">x</a>') })));
	assert.equal(code, 1);
	assert.match(output, /no such page/);
});

test('attributes in text or inside another value are not links or anchors', (t) => {
	const body = 'write <code>&lt;a href="/nope/"&gt; id="x"</code> <img alt=\'a > b src="/no.png" id="y"\'> ';
	const ok = check(cleanup(t, site({ 'index.html': page(body + '<a href="/">Home</a>') })));
	assert.equal(ok.code, 0, ok.output);
	const bad = check(cleanup(t, site({ 'index.html': page(body + '<a href="#x">x</a><a href="#y">y</a>') })));
	assert.match(bad.output, /#x: no such anchor/);
	assert.match(bad.output, /#y: no such anchor/);
});

test("a script's own src is checked", (t) => {
	const { code, output } = check(cleanup(t, site({ 'index.html': page('<script type="module" src="/gone.js"></script>') })));
	assert.equal(code, 1);
	assert.match(output, /\/gone\.js: no such page/);
});

test('a link that is not a URL fails', (t) => {
	const { code, output } = check(cleanup(t, site({ 'index.html': page('<a href="http://[x">x</a>') })));
	assert.equal(code, 1);
	assert.match(output, /not a URL/);
});

test("a page's canonical is not a link, and a data: srcset is not a path", (t) => {
	const body = '<link rel="canonical" href="https://s5n.swizzin.ltd/404/"><img srcset="data:image/png;base64,AAAA 1x, /a.png 2x"><a href="/">x</a>';
	const { code, output } = check(cleanup(t, site({ 'index.html': page(body), 'a.png': '' })));
	assert.equal(code, 0, output);
});

test('a preview base link resolves under dist and the release root link is allowed', (t) => {
	const files = {
		'index.html': page('<a href="/">Release</a><a href="/next/app/">App</a>'),
		'app/index.html': page('<a href="/next/#top">Home</a>'),
	};
	const { code, output } = check(cleanup(t, site(files)), { DOCS_BASE: '/next' });
	assert.equal(code, 0, output);
	assert.match(output, /^links: 2 checked on 2 pages$/m);
});

test('a preview link outside the base fails', (t) => {
	const { code, output } = check(cleanup(t, site({ 'index.html': page('<a href="/app/">App</a>') })), {
		DOCS_BASE: '/next',
	});
	assert.equal(code, 1);
	assert.match(output, /^\/: \/app\/: outside \/next\/$/m);
});
