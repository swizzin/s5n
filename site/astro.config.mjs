// @ts-check
import { defineConfig } from 'astro/config';
import starlight from '@astrojs/starlight';

// The site for s5n.swizzin.ltd. Pages live in src/content/docs; the logo is the one
// hack/brand writes to docs/brand, and the values reference reads charts/s5n directly,
// so neither is copied here to drift.
export default defineConfig({
	site: 'https://s5n.swizzin.ltd',
	vite: {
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
			social: [{ icon: 'github', label: 'GitHub', href: 'https://github.com/swizzin/s5n' }],
			editLink: { baseUrl: 'https://github.com/swizzin/s5n/edit/develop/site/' },
			lastUpdated: true,
			sidebar: [
				{
					label: 'Start here',
					items: ['start/requirements', 'start/install'],
				},
				{
					label: 'Guides',
					items: ['guides/configure', 'guides/updates', 'guides/migrate', 'guides/helm'],
				},
				{
					label: 'Apps',
					items: [
						{ label: 'Overview', slug: 'apps' },
						// The defaults, then the opt-ins, in catalog.yaml's order.
						'apps/qbittorrent',
						'apps/sonarr',
						'apps/radarr',
						'apps/prowlarr',
						'apps/plex',
						'apps/tautulli',
						'apps/seerr',
						{
							label: 'Opt-in',
							items: [
								'apps/jellyfin',
								'apps/qui',
								'apps/autobrr',
								'apps/pbh',
								'apps/lidarr',
								'apps/bazarr',
								'apps/sabnzbd',
								'apps/filebrowser',
								'apps/maintainerr',
							],
						},
					],
				},
				{
					label: 'Reference',
					items: ['reference/data-layout', 'reference/values'],
				},
				{
					label: 'Project',
					items: ['project/roadmap', 'project/development', 'project/about'],
				},
			],
		}),
	],
});
