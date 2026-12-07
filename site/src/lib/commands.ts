// Every help screen box prints, read from cmd/box/testdata/help when the site is built. Those
// are the golden files cmd/box's help test compares against, so the reference cannot say
// anything `box --help` does not, and a screen added there appears with no edit to the site.
const screens = import.meta.glob<string>('../../../cmd/box/testdata/help/*.txt', {
	query: '?raw',
	import: 'default',
	eager: true,
});

// A screen is named for its file: box.txt is `box`, migrate-apply.txt is `box migrate apply`.
const byName: Record<string, string> = Object.fromEntries(
	Object.entries(screens).map(([path, text]) => [path.replace(/^.*\/|\.txt$/g, ''), text]),
);
// A glob that matches nothing returns nothing: without this, a moved directory is an empty
// page rather than a failed build.
if (!('box' in byName)) {
	throw new Error('cmd/box/testdata/help has no box.txt: the command reference has no screens to read');
}

// The rows a screen lists: two spaces, a lowercase word, two more, its text. `box help`
// lists the commands and `box migrate --help` its subcommands, so the order is box's own.
function listedBy(text: string): string[] {
	return [...text.matchAll(/^ {2}([a-z][a-z0-9]*)\s{2,}\S/gm)].map(([, name]) => name);
}

export type CommandScreen = { slug: string; title: string; help: string; text: string };

// Every command, in the order box's own screens list them; a screen they do not list yet
// comes last, by name.
export function commandScreens(): CommandScreen[] {
	const names: string[] = [];
	const add = (name: string) => {
		if (name in byName && !names.includes(name)) names.push(name);
	};
	add('box');
	for (const name of listedBy(byName.box ?? '')) add(name);
	for (const parent of [...names]) for (const sub of listedBy(byName[parent] ?? '')) add(`${parent}-${sub}`);
	for (const name of Object.keys(byName).sort()) add(name);

	return names.map((name) => {
		const words = name.replace(/-/g, ' ');
		const title = name === 'box' ? 'box' : `box ${words}`;
		return {
			slug: title.replace(/ /g, '-'),
			title,
			help: name === 'box' ? 'box help' : `box help ${words}`,
			text: byName[name],
		};
	});
}
