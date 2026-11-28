# s5n.swizzin.ltd

The s5n site: a [Starlight](https://starlight.astro.build) project. The pages are in
`src/content/docs`; the logo comes from `docs/brand` (written by `hack/brand`) and the values
reference from `charts/s5n`, so neither is copied here.

```sh
npm ci
npm run dev     # http://localhost:4321
npm run build   # into dist/
```

`.github/workflows/docs.yaml` builds it on every pull request that touches it and deploys
it to GitHub Pages from `main`.
