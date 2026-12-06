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

type Links = { home?: string; github?: string; docs?: string; lightIcon?: boolean };
const links = (parse(linksRaw) ?? {}) as Record<string, Links>;
{
	// The links file and the catalog name the same apps, so a new app gets an entry.
	const want = Object.keys(catalog);
	const noIcon = want.filter((n) => !(n in icons));
	if (noIcon.length > 0) {
		throw new Error(`site/src/assets/apps has no icon for ${noIcon.join(', ')}: add <app>.svg or .png`);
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
	tautulli: 'Tautulli',
	seerr: 'Seerr',
	qui: 'qui',
	autobrr: 'autobrr',
	pbh: 'PeerBanHelper',
	filebrowser: 'FileBrowser Quantum',
	'calibre-web': 'Calibre-Web',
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
	image: string;
	// The default variant's tag: the build the release pins and its e2e ran.
	tag: string;
	variants: string[];
	snapshot: string[];
	links: AppLink[];
	icon: ImageMetadata;
	lightIcon: boolean;
};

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
	// An app on its own host, or one whose route strips the prefix, serves at its root;
	// every other app keeps /<name> as its own URL base.
	const base = host || v.rewritePath === true ? '' : (v.urlBase ?? `/${name}`);
	// Authelia is box's login. An `own` app signs its users in itself, and its host bypasses
	// Authelia; an OIDC app is signed in to through Authelia's provider.
	let signIn = 'Authelia';
	if (c.login === 'own') signIn = 'own accounts';
	else if (c.oidc) signIn = 'OIDC (Authelia)';
	const l = links[name] ?? {};
	const appVariants = variants[name] ?? {};
	return {
		name,
		displayName: displayNames[name] ?? name,
		description: c.description,
		instances: c.instances,
		address: host ? `https://${name}.<domain>` : `https://<domain>${base}`,
		inCluster: `http://${name}:${v.port}${base}`,
		signIn,
		calls: c.calls ?? [],
		calledBy: Object.keys(catalog).filter((other) => (catalog[other].calls ?? []).includes(name)),
		image: appVariants.default?.repository ?? '',
		tag: appVariants.default?.tag ?? '',
		variants: Object.keys(appVariants),
		snapshot: c.snapshot ?? [],
		links: (
			[
				{ kind: 'home', label: 'Home', href: l.home ?? '' },
				{ kind: 'source', label: sourceLabel(l.github ?? ''), href: l.github ?? '' },
				{ kind: 'docs', label: 'Docs', href: l.docs ?? '' },
			] as AppLink[]
		).filter((x) => x.href !== ''),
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
