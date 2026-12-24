# s5n.swizzin.ltd

The s5n site: a [Starlight](https://starlight.astro.build) project. The pages are in
`src/content/docs`; the logo comes from `docs/brand` (written by `hack/brand`), the values
reference from `charts/s5n` and the command reference from box's help goldens in
`cmd/box/testdata/help`, so none of them is copied here.

```sh
npm ci
npm run dev     # http://localhost:4321
npm run build   # into dist/, then fails on a broken link, a preview/release check, or a command reference that disagrees with the help goldens
npm test        # the checkers' own fixtures

# Preview mode at /next/ with a source banner and noindex:
DOCS_BASE=/next DOCS_PREVIEW_SOURCE='main @ abc1234' npm run build
```

`.github/workflows/docs.yaml` tests and builds it on every pull request that touches it and
deploys one combined site. The release pages at `/` come from the newest stable release's
branch. The preview pages at `/next/` come from the newest `s5n-v*-rc.*` tag if it is newer
than that release, else from `main`.
