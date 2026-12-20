# GenOffice Web Renderers Output Directory

Built static web bundles (`docs/`, `pdf/`, `slides/`, `sheets/`) are generated here by running:

```bash
./scripts/build-office.sh
```

Built outputs are git-ignored so the repository stays lean and fast to clone; release archives and local builds bundle these static directories alongside `./bin/lanoffice`.
