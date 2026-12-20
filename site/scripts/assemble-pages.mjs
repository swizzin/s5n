// Combines the release tree at / with the preview tree under /next/, proving the release
// pages are the release build unchanged before and after the preview is copied.
import { copyFileSync, cpSync, existsSync, mkdirSync, readFileSync, readdirSync, rmSync } from 'node:fs';
import { createHash } from 'node:crypto';
import { join, relative, resolve, sep } from 'node:path';
import { checkPreviewTree, checkReleaseTree } from './check-preview.mjs';

function fail(message) {
	console.error(message);
	process.exit(1);
}

function parseArgs(argv) {
	const out = {};
	for (let i = 0; i < argv.length; i += 2) {
		if (!argv[i]?.startsWith('--') || argv[i + 1] === undefined) fail(`bad argument: ${argv[i] ?? ''}`);
		out[argv[i].slice(2)] = argv[i + 1];
	}
	const want = ['release', 'preview', 'out', 'source', 'release-sha', 'expected-release-sha', 'preview-sha', 'expected-preview-sha'];
	const missing = want.filter((k) => !out[k]);
	if (missing.length > 0) fail(`missing arguments: ${missing.map((k) => `--${k}`).join(', ')}`);
	return out;
}

function manifest(dir) {
	const out = new Map();
	const walk = (d) => {
		for (const e of readdirSync(d, { withFileTypes: true })) {
			const path = join(d, e.name);
			if (e.isDirectory()) walk(path);
			else {
				const rel = relative(dir, path).split(sep).join('/');
				out.set(rel, createHash('sha256').update(readFileSync(path)).digest('hex'));
			}
		}
	};
	walk(dir);
	return out;
}

function checkRootRelease(out, releaseManifest, addedRobots) {
	const now = manifest(out);
	const root = new Map([...now].filter(([rel]) => !rel.startsWith('next/') && !(addedRobots && rel === 'robots.txt')));
	if (root.size !== releaseManifest.size) {
		const extra = [...root.keys()].filter((rel) => !releaseManifest.has(rel));
		const missing = [...releaseManifest.keys()].filter((rel) => !root.has(rel));
		return `release tree changed: ${[
			missing.length && `missing ${missing.join(', ')}`,
			extra.length && `extra ${extra.join(', ')}`,
		].filter(Boolean).join('; ')}`;
	}
	for (const [rel, hash] of releaseManifest) {
		if (root.get(rel) !== hash) return `release file changed: /${rel}`;
	}
	return null;
}

function main() {
	const args = parseArgs(process.argv.slice(2));
	const releaseDir = resolve(args.release);
	const previewDir = resolve(args.preview);
	const out = resolve(args.out);
	if (out === releaseDir || out === previewDir) fail('--out must differ from --release and --preview');
	if (args['release-sha'] !== args['expected-release-sha']) {
		fail(`release tree is ${args['release-sha']}, want main ${args['expected-release-sha']}`);
	}
	if (args['preview-sha'] !== args['expected-preview-sha']) {
		fail(`preview tree is ${args['preview-sha']}, want ${args['expected-preview-sha']}`);
	}
	if (!existsSync(join(releaseDir, 'index.html'))) fail(`release tree has no index.html: ${releaseDir}`);
	if (!existsSync(join(previewDir, 'index.html'))) fail(`preview tree has no index.html: ${previewDir}`);

	rmSync(out, { recursive: true, force: true });
	mkdirSync(out, { recursive: true });
	cpSync(releaseDir, out, { recursive: true });
	const releaseManifest = manifest(releaseDir);
	const before = checkRootRelease(out, releaseManifest, false);
	if (before) fail(`release copy is not the release tree: ${before}`);

	if (existsSync(join(out, 'next'))) {
		fail('release tree already has a next/ directory; refusing to let the preview overlap it');
	}
	cpSync(previewDir, join(out, 'next'), { recursive: true });

	let addedRobots = false;
	const robots = join(out, 'robots.txt');
	if (!existsSync(robots)) {
		const previewRobots = join(previewDir, 'robots.txt');
		if (!existsSync(previewRobots)) fail('release tree has no robots.txt and the preview tree has none');
		copyFileSync(previewRobots, robots);
		addedRobots = true;
	}

	const after = checkRootRelease(out, releaseManifest, addedRobots);
	if (after) fail(`preview changed the release tree: ${after}`);

	const release = checkReleaseTree(out, { skip: ['next'] });
	const preview = checkPreviewTree(join(out, 'next'), args.source);
	const problems = [...release.problems, ...preview.problems];
	if (problems.length > 0) {
		for (const line of problems.sort()) console.error(line);
		fail(`${problems.length} combined pages problem(s)`);
	}
	console.log(
		`pages: / from ${args['release-sha']}, /next/ from ${args.source} (${args['preview-sha']}); ` +
			`${release.pages} release pages, ${preview.pages} preview pages`,
	);
}

main();
