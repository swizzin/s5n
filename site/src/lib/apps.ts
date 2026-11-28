// The app facts every app page shows, read from the chart when the site is built:
// catalog.yaml (what each app is, who it calls, how it is served and signed in to),
// variants.yaml (the images it may run) and values.yaml (its port and path handling).
// Nothing here is typed out a second time, so a page cannot disagree with the chart it
// ships beside.
import { parse } from 'yaml';
import catalogRaw from '../../../charts/s5n/catalog.yaml?raw';
import variantsRaw from '../../../charts/s5n/variants.yaml?raw';
import valuesRaw from '../../../charts/s5n/values.yaml?raw';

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
const values = (parse(valuesRaw) as { apps: Record<string, { port?: number; rewritePath?: boolean }> })
	.apps;

// The names people know the apps by; the catalog's keys are what box and the values use.
export const displayNames: Record<string, string> = {
	qbittorrent: 'qBittorrent',
	sonarr: 'Sonarr',
	radarr: 'Radarr',
	lidarr: 'Lidarr',
	prowlarr: 'Prowlarr',
	bazarr: 'Bazarr',
	sabnzbd: 'SABnzbd',
	plex: 'Plex',
	jellyfin: 'Jellyfin',
	tautulli: 'Tautulli',
	seerr: 'Seerr',
	qui: 'qui',
	autobrr: 'autobrr',
	pbh: 'PeerBanHelper',
	filebrowser: 'FileBrowser Quantum',
	maintainerr: 'Maintainerr',
};

export type AppFacts = {
	name: string;
	displayName: string;
	description: string;
	byDefault: boolean;
	instances: boolean;
	address: string;
	inCluster: string;
	signIn: string;
	calls: string[];
	calledBy: string[];
	image: string;
	variants: string[];
	snapshot: string[];
};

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
	const base = host || v.rewritePath === true ? '' : `/${name}`;
	let signIn = "box's login, at the gateway";
	if (c.login === 'own') signIn = "its own accounts: box's login is not in front of it";
	else if (c.oidc) signIn = "box's login, which also signs you in to the app (OIDC)";
	const appVariants = variants[name] ?? {};
	return {
		name,
		displayName: displayNames[name] ?? name,
		description: c.description,
		byDefault: c.default,
		instances: c.instances,
		address: host ? `https://${name}.<domain>` : `https://<domain>/${name}`,
		inCluster: `http://${name}:${v.port}${base}`,
		signIn,
		calls: c.calls ?? [],
		calledBy: Object.keys(catalog).filter((other) => (catalog[other].calls ?? []).includes(name)),
		image: appVariants.default?.repository ?? '',
		variants: Object.keys(appVariants),
		snapshot: c.snapshot ?? [],
	};
}

export function apps(): AppFacts[] {
	return appNames().map(app);
}
