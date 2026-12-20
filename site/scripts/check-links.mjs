// Fails the site build on a broken internal link or anchor. It reads dist/ only and never
// opens a connection: the origin is the `site:` in astro.config.mjs, next to the pages.
import { readFileSync, readdirSync, statSync } from 'node:fs';
import { dirname, join, relative, resolve, sep } from 'node:path';
import { fileURLToPath } from 'node:url';

const here = dirname(fileURLToPath(import.meta.url));
const dist = resolve(process.argv[2] ?? join(here, '..', 'dist'));
const config = readFileSync(join(here, '..', 'astro.config.mjs'), 'utf8');
const origin = /^\s*site:\s*'([^']+)'/m.exec(config)?.[1].replace(/\/$/, '');
if (!origin) throw new Error('no site: in astro.config.mjs');
const ORIGIN = new URL(origin).origin;
// Preview builds set DOCS_BASE=/next and write pages at dist/ with /next/ URLs; map those
// URLs back to dist/ and leave only the release-docs link at / outside the preview base.
const rawBase = (process.env.DOCS_BASE ?? '/').replace(/^\/+|\/+$/g, '');
const BASE = rawBase ? '/' + rawBase : '/';

const ENTITIES = { amp: '&', lt: '<', gt: '>', quot: '"', apos: "'", nbsp: '\u00a0' };
const decode = (s) => s.replace(/&(?:#(\d+)|#[xX]([0-9a-fA-F]+)|([a-zA-Z][a-zA-Z0-9]*));/g,
	(m, d, h, n) => (d ? String.fromCodePoint(+d) : h ? String.fromCodePoint(parseInt(h, 16)) : ENTITIES[n] ?? m));
const pct = (s) => { try { return decodeURIComponent(s); } catch { return s; } };
// One HTML tag, quoted values whole, so a > or an attribute-like word inside one is not read.
const TAG = /<([a-zA-Z][^\s\/>]*)((?:"[^"]*"|'[^']*'|[^'">])*)>/g;
const ATTR = /([^\s=\/"']+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"']+)))?/g;
// Comments, and the text of a script or style, are not markup; the tag itself is.
const SKIP = /<!--[\s\S]*?-->|(<(script|style)\b(?:"[^"]*"|'[^']*'|[^'">])*>)[\s\S]*?<\/\2\s*>/gi;

function tags(html) {
	return [...html.replace(SKIP, (m, open) => open ?? '').matchAll(TAG)].map(([, name, rest]) => ({
		name: name.toLowerCase(),
		attrs: Object.fromEntries([...rest.matchAll(ATTR)]
			.map(([, k, a, b, c]) => [k.toLowerCase(), decode(a ?? b ?? c ?? '')])),
	}));
}

function links(html) {
	const found = [];
	for (const { name, attrs } of tags(html)) {
		// A canonical is the page's own address, which Starlight writes. The 404 page's is not a page.
		if (name === 'link' && attrs.rel === 'canonical') continue;
		for (const key of ['href', 'src']) if (key in attrs) found.push(attrs[key]);
		// A comma with no space after it is part of a data: URL.
		for (const c of (attrs.srcset ?? '').split(/,\s+/)) if (c.trim()) found.push(c.trim().split(/\s+/)[0]);
	}
	return found;
}

function anchors(html) {
	return new Set(tags(html).flatMap(({ name, attrs }) => [attrs.id, name === 'a' ? attrs.name : undefined])
		.filter(Boolean));
}

function htmlFiles(dir) {
	return readdirSync(dir, { withFileTypes: true }).flatMap((e) => {
		const path = join(dir, e.name);
		return e.isDirectory() ? htmlFiles(path) : e.name.endsWith('.html') ? [path] : [];
	});
}

const route = (file) => {
	const path = '/' + relative(dist, file).split(sep).join('/');
	return path.endsWith('/index.html') ? path.slice(0, -'index.html'.length) : path;
};

const problems = new Set();
let checked = 0;

function resolveFile(pathname) {
	if (pathname.split('/').includes('..')) return null;
	const full = join(dist, pathname);
	if (full !== dist && !full.startsWith(dist + sep)) return null;
	const candidates = pathname.endsWith('/')
		? [join(full, 'index.html')]
		: [full, full + '.html', join(full, 'index.html')];
	for (const candidate of candidates) {
		try { if (statSync(candidate).isFile()) return candidate; } catch { /* next */ }
	}
	return null;
}

function pageIds(files) {
	const ids = new Map();
	for (const file of files) ids.set(file, anchors(readFileSync(file, 'utf8')));
	return ids;
}

function main() {
	let files = [];
	try { files = htmlFiles(dist); } catch { files = []; }
	if (files.length === 0) return fail(`links: no HTML pages in ${dist}`);

	const ids = pageIds(files);
	for (const page of files) {
		const label = route(page);
		const pageUrl = ORIGIN + (BASE === '/' ? '/' : BASE + '/') + relative(dist, page).split(sep).join('/');
		for (const link of links(readFileSync(page, 'utf8'))) {
			let url;
			try { url = new URL(link, pageUrl); } catch { problems.add(`${label}: ${link}: not a URL`); continue; }
			if (url.origin !== ORIGIN) continue;
			let pathname = pct(url.pathname);
			if (BASE !== '/') {
				if (pathname === '/') continue;
				if (pathname !== BASE && !pathname.startsWith(BASE + '/')) {
					problems.add(`${label}: ${link}: outside ${BASE}/`);
					continue;
				}
				pathname = pathname === BASE ? '/' : pathname.slice(BASE.length);
			}
			checked++;
			const file = resolveFile(pathname);
			if (!file) { problems.add(`${label}: ${link}: no such page`); continue; }
			const fragment = pct(url.hash.slice(1));
			if (!fragment || fragment === 'top' || !file.endsWith('.html')) continue;
			if (!ids.get(file)?.has(fragment)) problems.add(`${label}: ${link}: no such anchor`);
		}
	}

	if (problems.size > 0) {
		for (const line of [...problems].sort()) console.error(line);
		return fail(`${problems.size} broken link(s)`);
	}
	if (checked === 0) return fail(`links: no links found in ${dist}`);
	console.log(`links: ${checked} checked on ${files.length} pages`);
}

function fail(message) {
	console.error(message);
	process.exitCode = 1;
}

main();
