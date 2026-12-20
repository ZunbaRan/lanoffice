# Optional Headless Office RPC Bridge (GenOffice Slides & Sheets)

- **GenOffice Docs (`.docx`)** and **GenOffice PDF (`.pdf`)** run **100% inside the browser** via `pkg/office/bridges/docs-bridge.js` and `pkg/office/bridges/pdf-bridge.js` — no Node or Rust runtime is needed!
- **GenOffice Slides (`.pptx`)** and **GenOffice Sheets (`.xlsx`)** use stateful session backends (`slides-main.ts` and the Apache-2.0 Rust `xlsx-sidecar` crate using `ironcalc` + `calamine`) in upstream GenOffice.
- When running `./bin/lanoffice serve --rpc-bridge http://127.0.0.1:7891`, `LanOffice` automatically proxies `/api/office/rpc/{slides,sheets}/*` to this bridge. Without the bridge, users can still open and co-edit lightweight Slides & 85+ formula Sheets directly in the built-in pure-Go Artifacts Studio (`pkg/artifacts`).
