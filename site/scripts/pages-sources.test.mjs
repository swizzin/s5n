import assert from 'node:assert/strict';
import test from 'node:test';
import { sources } from './pages-sources.mjs';

const MAIN = 'a'.repeat(40);
const REL = 'b'.repeat(40);
const TAGGED = 'c'.repeat(40);
const refs = (...lines) => [`${MAIN}\trefs/heads/main`, `${REL}\trefs/heads/release/0.9`, ...lines].join('\n');
const tag = (name, sha = 'd'.repeat(40)) => `${sha}\trefs/tags/${name}`;

test('the release pages come from the newest stable tag\'s branch and the preview from main', () => {
	const got = sources(refs(tag('s5n-v0.8.48'), tag('s5n-v0.9.0'), tag('s5n-v0.9.10'), tag('box-v0.9.0')));
	assert.deepEqual(got, { branch: 'release/0.9', releaseSha: REL, previewSha: MAIN, source: `main @ ${MAIN.slice(0, 12)}` });
});

test('a candidate newer than stable is the preview, at the commit its tag names', () => {
	const got = sources(refs(tag('s5n-v0.9.3'), tag('s5n-v0.10.0-rc.2'), tag('s5n-v0.10.0-rc.10'), tag('s5n-v0.10.0-rc.10^{}', TAGGED)));
	assert.equal(got.source, '0.10.0-rc.10');
	assert.equal(got.previewSha, TAGGED);
	assert.equal(got.branch, 'release/0.9');
});

test('a candidate of a released version is not the preview', () => {
	assert.equal(sources(refs(tag('s5n-v0.9.0-rc.7'), tag('s5n-v0.9.0'))).previewSha, MAIN);
});

test('a stable release with no branch is refused by name', () => {
	assert.throws(() => sources(refs(tag('s5n-v0.8.48'))), /s5n-v0\.8\.48 .* no release\/0\.8 branch/);
});
