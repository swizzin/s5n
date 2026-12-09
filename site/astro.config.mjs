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
			// The app pages put the app's icon beside the title.
			components: { PageTitle: './src/components/PageTitle.astro' },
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
					items: ['guides/configure', 'guides/updates', 'guides/firewall', 'guides/migrate', 'guides/helm'],
				},
				{
					label: 'Apps',
					items: [
						{ label: 'Overview', slug: 'apps' },
						// By name, as the overview lists them.
						'apps/autobrr',
						'apps/bazarr',
						'apps/calibre-web',
						'apps/deluge',
						'apps/emby',
						'apps/filebrowser',
						'apps/flood',
						'apps/jellyfin',
						'apps/lidarr',
						'apps/maintainerr',
						'apps/navidrome',
						'apps/nzbget',
						'apps/netronome',
						'apps/pbh',
						'apps/plex',
						'apps/prowlarr',
						'apps/qbittorrent',
						'apps/qui',
						'apps/radarr',
						'apps/sabnzbd',
						'apps/seerr',
						'apps/sonarr',
						'apps/tautulli',
						'apps/transmission',
					],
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
	],
});
