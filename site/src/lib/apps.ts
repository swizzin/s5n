// The app facts every app page shows, read from the chart when the site is built:
// catalog.yaml (what each app is, who it calls, how it is served and signed in to),
// variants.yaml (the images it may run) and values.yaml (its port and path handling).
// Nothing here is typed out a second time, so a page cannot disagree with the chart it
// ships beside. The one thing the chart does not know, where each project lives upstream,
// is src/data/app-links.yaml.
import { parse } from 'yaml';
import catalogRaw from '../../../charts/s5n/catalog.yaml?raw';
import variantsRaw from '../../../charts/s5n/variants.yaml?raw';
import valuesRaw from '../../../charts/s5n/values.yaml?raw';
import linksRaw from '../data/app-links.yaml?raw';
import type { ImageMetadata } from 'astro';

// src/assets/apps/<app>.svg or .png, one per catalog app (SOURCES.md there says where each
// came from).
const iconFiles = import.meta.glob<ImageMetadata>('../assets/apps/*.{svg,png}', {
	eager: true,
	import: 'default',
});
const icons: Record<string, ImageMetadata> = Object.fromEntries(
	Object.entries(iconFiles).map(([path, img]) => [path.replace(/^.*\/|\.[a-z]+$/g, ''), img]),
);

type CatalogEntry = {
	description: string;
	instances: boolean;
	default: boolean;
	exposure?: 'host' | 'path';
	login?: 'own' | 'portal';
	oidc?: boolean;
	calls?: string[];
	snapshot?: string[];
};

type Variant = { repository: string; tag?: string };

const catalog = (parse(catalogRaw) as { apps: Record<string, CatalogEntry> }).apps;
const variants = parse(variantsRaw) as Record<string, Record<string, Variant>>;
const values = (parse(valuesRaw) as { apps: Record<string, { port?: number; rewritePath?: boolean; urlBase?: string }> })
	.apps;

type Links = { home?: string; github?: string; docs?: string; lightIcon?: boolean; with?: Record<string, Links> };

// An image an app's pod runs beside the app's own, named in variants.yaml under its own key
// (the chart's workloads.yaml pulls it into that app's pod), and the platform's own images,
// which no app page shows. Every key in variants.yaml is one of these or a catalog app.
const companions: Record<string, string[]> = { rtorrent: ['rutorrent'] };
const companionNames: Record<string, string> = { rutorrent: 'ruTorrent' };
const platformImages = ['nginx', 'toolbox', 's5n', 's5n-prep'];
const links = (parse(linksRaw) ?? {}) as Record<string, Links>;
{
	// The links file and the catalog name the same apps, so a new app gets an entry.
	const want = Object.keys(catalog);
	const noIcon = want.filter((n) => !(n in icons));
	if (noIcon.length > 0) {
		throw new Error(`site/src/assets/apps has no icon for ${noIcon.join(', ')}: add <app>.svg or .png`);
	}
	const owned = new Set([...want, ...Object.values(companions).flat(), ...platformImages]);
	const loose = Object.keys(variants).filter((n) => !owned.has(n));
	if (loose.length > 0) {
		throw new Error(
			`charts/s5n/variants.yaml has images no app page shows: ${loose.join(', ')}. ` +
				`Add each to companions (beside the app whose pod runs it) or platformImages in site/src/lib/apps.ts`,
		);
	}
	for (const [n, cs] of Object.entries(companions)) {
		const extra = Object.keys(links[n]?.with ?? {}).filter((c) => !cs.includes(c));
		const none = cs.filter((c) => !(c in (links[n]?.with ?? {})));
		if (extra.length > 0 || none.length > 0) {
			throw new Error(`site/src/data/app-links.yaml: ${n}'s with: must name exactly ${cs.join(', ')}`);
		}
	}
	const missing = want.filter((n) => !(n in links));
	const extra = Object.keys(links).filter((n) => !want.includes(n));
	if (missing.length > 0 || extra.length > 0) {
		throw new Error(
			`site/src/data/app-links.yaml disagrees with charts/s5n/catalog.yaml: ` +
				[missing.length && `missing ${missing.join(', ')}`, extra.length && `not in the catalog: ${extra.join(', ')}`]
					.filter(Boolean)
					.join('; '),
		);
	}
}

// The names people know the apps by; the catalog's keys are what box and the values use.
export const displayNames: Record<string, string> = {
	qbittorrent: 'qBittorrent',
	transmission: 'Transmission',
	rtorrent: 'rTorrent',
	deluge: 'Deluge',
	sonarr: 'Sonarr',
	radarr: 'Radarr',
	lidarr: 'Lidarr',
	prowlarr: 'Prowlarr',
	jackett: 'Jackett',
	nzbhydra2: 'NZBHydra2',
	bazarr: 'Bazarr',
	sabnzbd: 'SABnzbd',
	nzbget: 'NZBGet',
	plex: 'Plex',
	jellyfin: 'Jellyfin',
	emby: 'Emby',
	tautulli: 'Tautulli',
	seerr: 'Seerr',
	qui: 'qui',
	autobrr: 'autobrr',
	flood: 'Flood',
	pbh: 'PeerBanHelper',
	filebrowser: 'FileBrowser Quantum',
	'calibre-web': 'Calibre-Web',
	'jfa-go': 'jfa-go',
	maintainerr: 'Maintainerr',
	netronome: 'Netronome',
	syncthing: 'Syncthing',
	navidrome: 'Navidrome',
};

export type AppFacts = {
	name: string;
	displayName: string;
	description: string;
	instances: boolean;
	address: string;
	inCluster: string;
	signIn: string;
	calls: string[];
	calledBy: string[];
	images: AppImage[];
	snapshot: string[];
	links: AppLink[];
	icon: ImageMetadata;
	lightIcon: boolean;
};

// One image the app's pod runs: its default build (the one the release pins and its e2e ran)
// and the names of the other builds a values file may choose.
export type AppImage = { label: string; image: string; tag: string; others: string[] };

function image(name: string): AppImage {
	const v = variants[name] ?? {};
	return {
		label: displayNames[name] ?? companionNames[name] ?? name,
		image: v.default?.repository ?? '',
		tag: v.default?.tag ?? '',
		others: Object.keys(v).filter((k) => k !== 'default'),
	};
}

function upstream(l: Links, prefix: string): AppLink[] {
	return (
		[
			{ kind: 'home', label: `${prefix}Home`, href: l.home ?? '' },
			{ kind: 'source', label: `${prefix}${sourceLabel(l.github ?? '')}`, href: l.github ?? '' },
			{ kind: 'docs', label: `${prefix}Docs`, href: l.docs ?? '' },
		] as AppLink[]
	).filter((x) => x.href !== '');
}

// One upstream link: what it is, for the icon, and what it says.
export type AppLink = { kind: 'home' | 'source' | 'docs'; label: string; href: string };

// A source link is named after the forge it is on.
function sourceLabel(href: string): string {
	const host = (() => {
		try {
			return new URL(href).hostname;
		} catch {
			return '';
		}
	})();
	if (host === 'github.com') return 'GitHub';
	if (host.startsWith('gitlab.')) return 'GitLab';
	if (host === 'codeberg.org') return 'Codeberg';
	return 'Source';
}

export function appNames(): string[] {
	return Object.keys(catalog);
}

export function app(name: string): AppFacts {
	const c = catalog[name];
	if (!c) throw new Error(`no app "${name}" in charts/s5n/catalog.yaml`);
	const v = values[name] ?? {};
	const host = c.exposure === 'host';
	const path = host ? '' : (v.urlBase ?? `/${name}`);
	// Authelia is box's login. An `own` app signs its users in itself, and its host bypasses
	// Authelia; an OIDC app is signed in to through Authelia's provider.
	let signIn = 'Authelia';
	if (c.login === 'own') signIn = 'own accounts';
	else if (c.oidc) signIn = 'OIDC (Authelia)';
	const l = links[name] ?? {};
	return {
		name,
		displayName: displayNames[name] ?? name,
		description: c.description,
		instances: c.instances,
		address: host ? `https://${name}.<domain>` : `https://<domain>${path}`,
		inCluster: `http://${name}:${v.port}${v.rewritePath === true ? '' : path}`,
		signIn,
		calls: c.calls ?? [],
		calledBy: Object.keys(catalog).filter((other) => (catalog[other].calls ?? []).includes(name)),
		images: [name, ...(companions[name] ?? [])].map(image),
		snapshot: c.snapshot ?? [],
		// A companion's links follow the app's, each named for the project it belongs to.
		links: [
			...upstream(l, ''),
			...(companions[name] ?? []).flatMap((c) => upstream(l.with?.[c] ?? {}, `${companionNames[c] ?? c} `)),
		],
		icon: icons[name],
		lightIcon: l.lightIcon === true,
	};
}

// Every app, in the order people would look for it: by name.
export function apps(): AppFacts[] {
	return appNames()
		.map(app)
		.sort((a, b) => a.displayName.localeCompare(b.displayName, 'en', { sensitivity: 'base' }));
}
