import { readFileSync } from 'node:fs';
import { pathToFileURL } from 'node:url';

const TAG = /^s5n-v(\d+)\.(\d+)\.(\d+)(?:-rc\.(\d+))?$/;

function parseTag(name) {
	const m = TAG.exec(name);
	if (!m) return null;
	return { name, parts: [m[1], m[2], m[3]].map(Number), rc: m[4] === undefined ? Infinity : Number(m[4]) };
}

function compare(a, b) {
	for (let i = 0; i < 3; i++) if (a.parts[i] !== b.parts[i]) return a.parts[i] - b.parts[i];
	return a.rc === b.rc ? 0 : a.rc - b.rc;
}

export function sources(lsRemote) {
	const refs = new Map();
	for (const line of lsRemote.split('\n')) {
		const [sha, ref] = line.trim().split(/\s+/);
		if (ref) refs.set(ref, sha);
	}
	const tags = [...refs.keys()]
		.filter((ref) => ref.startsWith('refs/tags/') && !ref.endsWith('^{}'))
		.map((ref) => parseTag(ref.slice('refs/tags/'.length)))
		.filter(Boolean)
		.sort(compare);
	const stable = tags.filter((t) => t.rc === Infinity).at(-1);
	if (!stable) throw new Error('no stable s5n-v* tag');
	const branch = `release/${stable.parts[0]}.${stable.parts[1]}`;
	const releaseSha = refs.get(`refs/heads/${branch}`);
	if (!releaseSha) throw new Error(`${stable.name} is the newest stable release, and there is no ${branch} branch`);
	const newest = tags.at(-1);
	if (newest.rc !== Infinity) {
		const ref = `refs/tags/${newest.name}`;
		return { branch, releaseSha, previewSha: refs.get(`${ref}^{}`) ?? refs.get(ref), source: newest.name.slice('s5n-v'.length) };
	}
	const mainSha = refs.get('refs/heads/main');
	if (!mainSha) throw new Error('no main branch');
	return { branch, releaseSha, previewSha: mainSha, source: `main @ ${mainSha.slice(0, 12)}` };
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
	try {
		const s = sources(readFileSync(0, 'utf8'));
		console.log(`release_branch=${s.branch}\nrelease_sha=${s.releaseSha}\npreview_sha=${s.previewSha}\nsource=${s.source}`);
	} catch (err) {
		console.error(`pages-sources: ${err.message}`);
		process.exit(1);
	}
}
