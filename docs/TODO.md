# Engineering Roadmap (TODO)

Tracked milestones for the `lanoffice` + `artifacts-app` open-source multi-skill repository.

---

## Completed Milestones

- [x] **Host-Level Singleton & Option B Case-Level LAN Isolation** (`pkg/daemon`, `pkg/office`)
- [x] **Two-Track Office Review (Native Margin Annotations vs Docked LAN Comments with `@Lawrence`)**
- [x] **3-Layer Progressive Document Sync (`check` / `delta` / `inspect`)**
- [x] **Zero-Dependency Pure-Go CDP Retina 2x Screenshot Engine (`capture`)**
- [x] **Zero-Gate Direct LAN Entry with Topbar In-Page Rename Pill & macOS Trackpad Pinch/Pan Fix**
- [x] **Multi-Skill Repository Split (`lanoffice` + `artifacts-app`) & Per-Owner Personal Apps (`Calendar` + `Subscriptions`)**

---

## Next Milestones

### P1 · Deep Real-Time Collaborative Editing (`lanoffice`)
- [ ] **Yjs (`y-prosemirror`) Co-Typing Relay in `pkg/lanhub`**
  - Relay binary Yjs update frames through pure-Go room WebSockets while keeping GenOffice's lossless `paragraph-patch` `.docx` persistence on save.
- [ ] **Optional Headless RPC Sidecar for Heavy `.pptx` / `.xlsx` (`office-bridge/`)**
  - Package zero-Electron headless RPC bridge wrapping GenOffice `slides-main` and Apache-2.0 Rust `xlsx-sidecar` (`ironcalc` + `calamine`).
- [ ] **Role-Based Read/Review-Only Share Links**
  - Add read-only / comment-only share tokens alongside full collaborative editor links.

### P2 · Personal Apps & Ecosystem Integration (`artifacts-app` & `agent-lite`)
- [ ] **ICS / CalDAV Export & Import for Owner Calendar**
  - Optional `.ics` feed endpoint (`/app/<token>/calendar.ics`) so users can subscribe from macOS/iOS Calendar on the same LAN.
- [ ] **OPML / RSS XML Export for Subscriptions Feed**
  - Optional `/app/<token>/subscriptions.xml` standard Atom/RSS output for third-party feed readers.
- [ ] **Optional Module Integration for `agent-lite`**
  - Package `lanoffice` and `artifacts-app` as optional plug-in modules using `agent-lite` LAN & Broker SPIs under Apache-2.0.
