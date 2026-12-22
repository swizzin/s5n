// Checks a built tree: preview pages all carry the source banner and noindex, and
// release pages carry neither. DOCS_PREVIEW_SOURCE selects preview mode.
import { existsSync, readFileSync, readdirSync } from 'node:fs';
import { dirname, join, relative, resolve, sep } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

const here = dirname(fileURLToPath(import.meta.url));

const ENTITIES = { amp: '&', lt: '<', gt: '>', quot: '"', apos: "'", nbsp: '\u00a0' };
const decode = (s) => s.replace(/&(?:#(\d+)|#[xX]([0-9a-fA-F]+)|([a-zA-Z][a-zA-Z0-9]*));/g,
	(m, d, h, n) => (d ? String.fromCodePoint(+d) : h ? String.fromCodePoint(parseInt(h, 16)) : ENTITIES[n] ?? m));

export function htmlFiles(dir, { skip = [] } = {}) {
	const walk = (d, top) => readdirSync(d, { withFileTypes: true }).flatMap((e) => {
		if (top && skip.includes(e.name)) return [];
		const path = join(d, e.name);
		return e.isDirectory() ? walk(path, false) : e.name.endsWith('.html') ? [path] : [];
	});
	return walk(dir, true).sort();
}

function robotsProblem(dir) {
	const path = join(dir, 'robots.txt');
	if (!existsSync(path)) return `robots.txt: missing in ${dir}`;
	if (!/^\s*Disallow:\s*\/next\/\s*$/mi.test(readFileSync(path, 'utf8'))) {
		return 'robots.txt: does not disallow /next/';
	}
	return null;
}

export function checkPreviewTree(dist, source) {
	let files;
	try {
		files = htmlFiles(dist);
	} catch {
		files = [];
	}
	if (files.length === 0) return { pages: 0, problems: [`preview: no HTML pages in ${dist}`] };

	const problems = [];
	const rels = new Set(files.map((f) => relative(dist, f).split(sep).join('/')));
	if (!rels.has('testing-this-release-candidate/index.html')) {
		problems.push('preview: no testing-this-release-candidate page');
	}
	const wantText = `Unreleased documentation for ${source} — not a release. See the release documentation.`;
	for (const file of files) {
		const label = relative(dist, file).split(sep).join('/');
		const html = readFileSync(file, 'utf8');
		if (/-rc\.\d+$/.test(source) && html.includes('/releases/latest/download/')) {
			problems.push(`${label}: downloads the latest stable box, not ${source}`);
		}
		const banner = /<div\b([^>]*\bdata-preview-banner\b[^>]*)>([\s\S]*?)<\/div>/i.exec(html);
		if (!banner) {
			problems.push(`${label}: no preview banner`);
		} else {
			const sourceMatch = /\bdata-preview-source\s*=\s*(?:"([^"]*)"|'([^']*)')/i.exec(banner[1]);
			const got = decode(sourceMatch?.[1] ?? sourceMatch?.[2] ?? '');
			if (got !== source) problems.push(`${label}: banner source is "${got}", want "${source}"`);
			const text = decode(banner[2].replace(/<[^>]*>/g, '')).replace(/\s+/g, ' ').trim();
			if (text !== wantText) problems.push(`${label}: banner text is "${text}", want "${wantText}"`);
			if (!/<a\b[^>]*\bhref\s*=\s*["']\/["'][^>]*>release documentation<\/a>/i.test(banner[2])) {
				problems.push(`${label}: banner has no link to the release documentation at /`);
			}
		}
		const meta = /<meta\b[^>]*\bname\s*=\s*["']robots["'][^>]*>/i.exec(html);
		if (!meta) {
			problems.push(`${label}: no robots meta`);
		} else {
			const content = /\bcontent\s*=\s*["']([^"']*)["']/i.exec(meta[0])?.[1] ?? '';
			const tokens = content.toLowerCase().split(/[\s,]+/).filter(Boolean);
			if (!tokens.includes('noindex') || !tokens.includes('nofollow')) {
				problems.push(`${label}: robots meta is "${content}", want noindex, nofollow`);
			}
		}
	}
	const robots = robotsProblem(dist);
	if (robots) problems.push(robots);
	return { pages: files.length, problems };
}

export function checkReleaseTree(dist, { skip = [] } = {}) {
	let files;
	try {
		files = htmlFiles(dist, { skip });
	} catch {
		files = [];
	}
	if (files.length === 0) return { pages: 0, problems: [`release: no HTML pages in ${dist}`] };

	const problems = [];
	for (const file of files) {
		const label = relative(dist, file).split(sep).join('/');
		const html = readFileSync(file, 'utf8');
		if (/\bdata-preview-banner\b|\bdata-preview-source\b/i.test(html)) {
			problems.push(`${label}: release page has the preview banner`);
		}
		for (const meta of html.matchAll(/<meta\b[^>]*\bname\s*=\s*["']robots["'][^>]*>/gi)) {
			const content = /\bcontent\s*=\s*["']([^"']*)["']/i.exec(meta[0])?.[1] ?? '';
			if (/\bnoindex\b/i.test(content) || /\bnofollow\b/i.test(content)) {
				problems.push(`${label}: release page has robots meta "${content}"`);
			}
		}
	}
	const robots = robotsProblem(dist);
	if (robots) problems.push(robots);
	return { pages: files.length, problems };
}

export function fail(message) {
	console.error(message);
	process.exitCode = 1;
}

function main() {
	const dist = resolve(process.argv[2] ?? join(here, '..', 'dist'));
	const source = process.env.DOCS_PREVIEW_SOURCE ?? '';
	const result = source ? checkPreviewTree(dist, source) : checkReleaseTree(dist);
	if (result.problems.length > 0) {
		for (const line of result.problems.sort()) console.error(line);
		return fail(`${result.problems.length} preview check problem(s)`);
	}
	if (source) console.log(`preview: ${result.pages} pages carry the banner and noindex for ${source}`);
	else console.log(`release: ${result.pages} pages carry no preview banner or noindex`);
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) main();
