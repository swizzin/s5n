// Fails the site build unless the command reference has one screen for every box help
// golden, and names no command whose golden is missing.
import { readFileSync, readdirSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const here = dirname(fileURLToPath(import.meta.url));

const ENTITIES = { amp: '&', lt: '<', gt: '>', quot: '"', apos: "'", nbsp: '\u00a0' };
const decode = (s) => s.replace(/&(?:#(\d+)|#[xX]([0-9a-fA-F]+)|([a-zA-Z][a-zA-Z0-9]*));/g,
	(m, d, h, n) => (d ? String.fromCodePoint(+d) : h ? String.fromCodePoint(parseInt(h, 16)) : ENTITIES[n] ?? m));
const text = (html) => decode(html.replace(/<[^>]*>/g, '')).replace(/\s+/g, ' ').trim();

function attr(attrs, name) {
	const m = new RegExp(`(?:^|\\s)${name}\\s*=\\s*(?:"([^"]*)"|'([^']*)'|([^\\s"'=<>]+))`, 'i').exec(attrs);
	return m ? decode(m[1] ?? m[2] ?? m[3] ?? '') : undefined;
}

function fail(message) {
	console.error(message);
	process.exitCode = 1;
}

function main() {
	const dist = resolve(process.argv[2] ?? join(here, '..', 'dist'));
	const goldens = resolve(process.argv[3] ?? join(here, '..', '..', 'cmd', 'box', 'testdata', 'help'));
	const pagePath = join(dist, 'reference', 'commands', 'index.html');

	let files;
	try {
		files = readdirSync(goldens).filter((f) => f.endsWith('.txt')).sort();
	} catch {
		return fail(`commands: cannot read help goldens in ${goldens}`);
	}
	if (files.length === 0) return fail(`commands: no help goldens in ${goldens}`);

	const want = new Map(files.map((file) => {
		const name = file.slice(0, -'.txt'.length);
		const title = name === 'box' ? 'box' : `box ${name.replace(/-/g, ' ')}`;
		return [title.replace(/ /g, '-'), { file, title }];
	}));

	let html;
	try {
		html = readFileSync(pagePath, 'utf8');
	} catch {
		return fail(`commands: no reference page at ${pagePath}`);
	}

	const headings = [...html.matchAll(/<h2\b([^>]*)>([\s\S]*?)<\/h2>/gi)]
		.map(([, attrs, body]) => ({ slug: attr(attrs, 'id'), title: text(body) }));
	const links = [...html.matchAll(/<a\b([^>]*)>([\s\S]*?)<\/a>/gi)]
		.map(([, attrs, body]) => ({ href: attr(attrs, 'href'), title: text(body) }))
		.filter(({ href }) => href?.startsWith('#') && href !== '#_top')
		.map(({ href, title }) => ({ slug: decodeURIComponent(href.slice(1)), title }));

	const problems = [];
	for (const [slug, { file, title }] of want) {
		const hs = headings.filter((h) => h.slug === slug);
		if (hs.length === 0) problems.push(`help golden ${file}: no screen #${slug} (${title}) in reference/commands`);
		else if (hs.length > 1) problems.push(`reference/commands has ${hs.length} screens #${slug}`);
		else if (hs[0].title !== title) problems.push(`reference/commands #${slug} heading is "${hs[0].title}", want "${title}"`);
		const ls = links.filter((l) => l.slug === slug);
		if (ls.length === 0) problems.push(`help golden ${file}: no jump link #${slug} in reference/commands`);
		else if (ls.length > 1) problems.push(`reference/commands has ${ls.length} jump links #${slug}`);
		else if (ls[0].title !== title) problems.push(`reference/commands #${slug} jump link is "${ls[0].title}", want "${title}"`);
	}
	for (const { slug, title } of headings) {
		if (!slug) problems.push(`reference/commands heading "${title}" has no id`);
		else if (!want.has(slug)) problems.push(`reference/commands names ${title} (#${slug}) with no help golden`);
	}
	for (const { slug, title } of links) {
		if (!want.has(slug)) problems.push(`reference/commands jump link names ${title} (#${slug}) with no help golden`);
	}

	if (problems.length > 0) {
		for (const line of [...new Set(problems)].sort()) console.error(line);
		return fail(`${problems.length} command reference problem(s)`);
	}
	console.log(`commands: ${want.size} screens match the help goldens`);
}

main();
