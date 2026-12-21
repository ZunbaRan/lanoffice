# Strict Office (Word-Focused) Open-Source Engine Benchmark

> **Purpose**: Long-term evaluation matrix tracking layout fidelity, lightweight architecture, and license compatibility across open-source and self-hosted strict Office rendering engines.
>
> **Methodology**: Render the exact same high-complexity `.docx` torture document on real hardware and inspect Retina page outputs — **evaluate actual rendered pages, never marketing claims**.

---

## 1. Standard Torture Document & 10-Point Rubric

- **Torture Test Document**: [`complex_torture_test.docx`](benchmark/strict-word/complex_torture_test.docx)
- **Generator Script**: [`generate_complex_docx.py`](benchmark/strict-word/generate_complex_docx.py)

Each engine is scored across 10 core OOXML dimensions (0–1 point each, 10.0 max):

| # | Dimension | Key OOXML Feature | Common Failure Modes |
| :-: | :--- | :--- | :--- |
| 1 | **Formal Red Header & Double Rule** | `GB/T 9704` A4, `28pt` crimson title, `<w:pBdr><w:bottom w:val="double" w:color="C00000"/>` | Double rule dropped or degraded to a single line |
| 2 | **Different First Page & Dynamic Page Numbers** | `<w:titlePg/>`, bottom-bordered header, `PAGE` / `NUMPAGES` fields | Header shown on page 1, static cached page number, or missing footer |
| 3 | **Callout Borders, Shading & Inline Styles** | 4pt left border + shading, `w:highlight`, `w:u w:val="wave"`, 2-em first-line indent | Lost shading/borders or wave underline overlapping glyphs |
| 4 | **Multi-Level CJK Auto-Numbering** | `word/numbering.xml` `chineseCountingThousand` | Degrades to Arabic numerals or flattens all levels to `1.` |
| 5 | **Native Word Track Changes** | `<w:del>` + `<w:ins>` with author & timestamp | Missing redline marks or silently dropping revised text |
| 6 | **Native Word Margin Annotations** | `word/comments.xml` (body paragraph + split-table subtotal cell) | Missing balloons, broken table-cell anchors, cramped line height |
| 7 | **Cross-Page Merged Tables** | 18-row table, `<w:tblHeader/>`, `<w:cantSplit/>`, `<w:vMerge/>`, `<w:gridSpan/>`, dashed inner borders | Overflowing A4 page, missing repeated header row, solid instead of dashed borders |
| 8 | **Page-Bottom Footnotes** | `word/footnotes.xml` (superscript `¹` + separator rule + footnote text) | Superscript rendered without bottom footnote or pushed to document end |
| 9 | **Embedded Charts & Seal Page** | Hard page break + high-DPI PNG chart + two-column signature block + circular seal | `lineRule="exact"` clipping inline images or distorting aspect ratio |
| 10 | **Zero-Cloud Lightweight Architecture** | Zero Docker, zero cloud, pure browser / embeddable footprint | Heavy server containers (>1 GB) or tight desktop-only coupling |

---

## 2. Benchmark Leaderboard (Evaluated: 2026-12-20)

| Tier | Engine / Project | Version / Date | License | Stack | Score | Footprint | Strengths | Watch Items |
| :-: | :--- | :--- | :--- | :--- | :-: | :--- | :--- | :--- |
| **T0** | **ONLYOFFICE DocumentServer** | `latest` (`arm64`) / 2026-12-20 | AGPLv3 | C++/JS Server + Canvas | **10.0** | Docker server (~1.5 GB) | Matches desktop MS Word across all 10 checks | Heavy server container; unsuitable for zero-Docker skill embedding |
| **T0** | **WordCraft** (`storytold/wordcraft`) | `v0.21.0-nightly` / 2026-12-20 | **Apache-2.0** | Pure Rust Clean-Room | **10.0** | Native desktop zip (114 MB) | Only non-Docker 10/10 score; footnotes, numbering, dynamic fields & redlines all pass | Monitor upstream **WASM browser embedding** maturity |
| **T0.5** | **GenOffice** (`genspark-ai/genoffice`) | `v0.14.1121` / 2026-12-20 | **Apache-2.0** | React + TipTap v3 + OOXML pagination core | **9.4** | **Pure browser, zero Docker** (~3.3 MB core TS) | **Best pure-browser engine**: crop marks, multi-level numbering, dynamic page fields, dashed tables, byte-preserving `paragraph-patch` save; covers Docs/Slides/PDF/Sheets | Re-test: (1) orphaned table header at bottom of P1; (2) P1 footnote placement; (3) pure-web Sheets decoupling |
| **T1** | **VibeOffice** (`tcchen2026/VibeOffice`) | `main` / 2026-12-20 | **Apache-2.0** | Zero-dep Vanilla JS | **9.0** | **Ultra-light** (2.0 MB Word, 7.65 MB suite) | Best fidelity-to-size ratio; accurate P1 footnotes, double red rule, rulers & dashed merged tables | Office 2003 retro UI; multi-level CJK numbering falls back to digits |
| **T1** | **EigenPal DOCX Editor** (`@eigenpal/docx-editor`) | `v1.9.0` / 2026-12-20 | Apache-2.0 (Core) | React + ProseMirror + OOXML | **8.8** | Pure browser npm (8.7 MB) | Cleanest cross-page table splitting + repeated header & vertical merge labels | Missing bottom footnotes and custom numbering formats |
| **T1** | **SuperDoc** (`superdoc`) | `v2.42.0` / 2026-12-20 | AGPLv3 / Commercial | ProseMirror + OOXML | **8.7** | Pure browser npm (19 MB) | Accurate multi-level numbering and polished review rail | Missing footnote bar & dynamic footer page numbers; AGPLv3 license |
| **T2** | **CasualOffice · OpenDoc** (`CasualOffice/opendoc`) | `online` / 2026-12-20 | **Apache-2.0** | Pure Rust → WASM | **7.8** | Pure browser WASM | Rust WASM running in browser with modern Ribbon & table cell comments | Missing headers/footers/footnotes; double rule degrades to single line |
| **Note** | **HermesOffice** (`criptogus/HermesOffice`) | `v0.9.0` / 2026-12-20 | Apache-2.0 | Early GenOffice fork | — | Same as GenOffice | Shares `@genoffice/docx-engine` | Trails upstream GenOffice significantly; track GenOffice directly |
| **Drop** | **docx-preview** | `v0.4.1` / 2026-12-20 | MIT | Lightweight DOM previewer | **6.0** | ~100 KB | Fast read-only preview | No true pagination; read-only |
| **Drop** | **canvas-editor + plugin-docx** | `v1.4.0` / 2026-12-20 | MIT | Canvas 2D | **3.5** | ~300 KB | Suitable only for fixed internal form templates | Silently drops Track Changes text and complex OOXML layout |

---

## 3. Selection Decision

1. **Active Production Engine**: **`GenOffice`** (Apache-2.0) — detached pure-browser renderers with byte-level `paragraph-patch` write-back across Docs, PDF, Slides, and Sheets.
2. **Watchlist for Periodic Re-Evaluation**: **`WordCraft`** (Apache-2.0 pure Rust, awaiting production WASM bundle) and **`VibeOffice`** (Apache-2.0 zero-dependency reference).
