# s5n.swizzin.ltd

The s5n site: a [Starlight](https://starlight.astro.build) project. The pages are in
`src/content/docs`; the logo comes from `docs/brand` (written by `hack/brand`), the values
reference from `charts/s5n` and the command reference from box's help goldens in
`cmd/box/testdata/help`, so none of them is copied here.

```sh
npm ci
npm run dev     # http://localhost:4321
npm run build   # into dist/, then fails on a broken link or a command reference that disagrees with the help goldens
npm test        # the checkers' own fixtures
```

`.github/workflows/docs.yaml` tests and builds it on every pull request that touches it and
deploys it to GitHub Pages from `main`.
