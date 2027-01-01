// @ts-check
import { readFileSync, readdirSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { defineConfig } from 'astro/config';
import starlight from '@astrojs/starlight';

// The site for s5n.swizzin.ltd. Pages live in src/content/docs; the logo is the one
// hack/brand writes to docs/brand, and the values reference reads charts/s5n directly,
// so neither is copied here to drift.
//
// DOCS_BASE=/next builds the unreleased preview at /next/; DOCS_PREVIEW_SOURCE names its
// source (the rc tag or main @ <sha>) and turns on the preview banner, noindex and
// testing page.
const previewSource = process.env.DOCS_PREVIEW_SOURCE ?? '';
const base = (process.env.DOCS_BASE ?? '/').replace(/\/+$/, '') || '/';

// Preview pages are served under /next/, so internal links written as `/apps/...` in
// content and components get the base prefix; the banner's release-docs link stays at /.
function previewIntegration() {
	return {
		name: 's5n-preview',
		hooks: {
			'astro:config:setup': ({ injectRoute }) => {
				if (!previewSource) return;
				injectRoute({
					pattern: 'testing-this-release-candidate',
					entrypoint: './src/preview/testing-this-release-candidate.astro',
				});
			},
			'astro:build:done': ({ dir }) => {
				if (base === '/') return;
				const root = fileURLToPath(dir);
				const walk = (d) => readdirSync(d, { withFileTypes: true }).flatMap((e) => {
					const path = join(d, e.name);
					return e.isDirectory() ? walk(path) : e.name.endsWith('.html') ? [path] : [];
				});
				const attr = /(\s(?:href|src)=["'])(\/(?!\/)[^"']*)(["'])/g;
				for (const file of walk(root)) {
					const before = readFileSync(file, 'utf8');
					const after = before.replace(attr, (match, lead, url, trail) =>
						url === '/' || url === base || url.startsWith(base + '/') ? match : lead + base + url + trail,
					);
					if (after !== before) writeFileSync(file, after);
				}
			},
		},
	};
}

export default defineConfig({
	site: 'https://s5n.swizzin.ltd',
	base,
	vite: {
		envPrefix: ['PUBLIC_', 'DOCS_'],
		// The logo and the chart files sit outside site/.
		server: { fs: { allow: ['..'] } },
	},
	integrations: [
		starlight({
			title: 's5n',
			description:
				'swizzin re-imagined for a modern era: a free, self-hosted seedbox on Kubernetes, installed and kept current by box.',
			logo: {
				dark: '../docs/brand/s5n-dark.svg',
				light: '../docs/brand/s5n-light.svg',
				replacesTitle: true,
			},
			favicon: '/favicon.svg',
			customCss: ['./src/styles/s5n.css'],
			// The app pages put the app's icon beside the title.
			components: {
				PageTitle: './src/components/PageTitle.astro',
				...(previewSource
					? {
							Banner: './src/components/PreviewBanner.astro',
							Head: './src/components/PreviewHead.astro',
						}
					: {}),
			},
			social: [{ icon: 'github', label: 'GitHub', href: 'https://github.com/swizzin/s5n' }],
			editLink: { baseUrl: 'https://github.com/swizzin/s5n/edit/main/site/' },
			lastUpdated: true,
			sidebar: [
				{
					label: 'Start here',
					items: [
						'start/requirements',
						'start/install',
						...(previewSource
							? [{ label: 'Testing this release candidate', link: '/testing-this-release-candidate/' }]
							: []),
					],
				},
				{
					label: 'Guides',
					items: ['guides/configure', 'guides/dashboard', 'guides/updates', 'guides/passwords', 'guides/firewall', 'guides/migrate-swizzin', 'guides/migrate', 'guides/helm'],
				},
				{
					label: 'Apps',
					// Every page under apps/, by file name; the overview leads (its sidebar.order).
					items: [{ autogenerate: { directory: 'apps' } }],
				},
				{
					label: 'Reference',
					items: ['reference/data-layout', 'reference/values', 'reference/commands'],
				},
				{
					label: 'Project',
					items: ['project/roadmap', 'project/development', 'project/about'],
				},
			],
		}),
		...(previewSource || base !== '/' ? [previewIntegration()] : []),
	],
});
