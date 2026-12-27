# SPEC-KMD — Visual Identity and Design System for `kworkerd`

> **Status:** Single contract for the landing page redesign (`docs/site/index.html`, `style.css`, `app.js`, `icon.svg`) and all 6 interactive architecture visualizations (`docs/site/diagrams/01..06-*.html`).
> **Technical invariants (mandatory without exception):** pure static HTML/CSS/SVG + vanilla JS, **zero CDN**, strict CSP (`default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'none'; object-src 'none'; base-uri 'none'; form-action 'none'`), **0 inline `style="..."`**, **0 `<style>`**, **0 inline `<script>`**, **0 `on*=`**, **0 `element.style.*` mutations in JS**, Light by default + Dark (`[data-theme="dark"]` and `prefers-color-scheme`), `@media print` (A4), `prefers-reduced-motion: reduce`.

---

## 1. Synthesis Rationale: What Was Adopted and Rejected from the 8 Proposals

All 4 independent authors (JS Book Author, Habr/HN Veteran, Bridge Structural Engineer, Mistral Engineer) reached a strikingly consistent diagnosis of the current `docs/site/`: a template "Tailwind SaaS starter" (`#0b1020`, `#2563eb`, `border-radius: 14–16px`, `--shadow` drop shadows, a blue square with `K`, 5 duplicated timing figures across the Hero and `#timings`, and a flat SVG diagram made of identical rectangles).

Moreover, **four of the eight proposals (`FOLIO`, `DATASHEET`, `SPAN-KMD`, `ATELIER SIGNAL`) independently converged on the same core**: a light warm archival sheet / drafting vellum as the primary theme, neutral matte graphite without blue cast for the dark theme, replacing shadows and bubbles with `1px` drafting hairlines, and strict color separation of architectural domains.

Instead of a "Frankenstein" mashup, we distilled that consensus into **one cohesive language, `SPEC-KMD`**:

| Source / Proposal | Adopted into `SPEC-KMD` | Deliberately Rejected (and Why) |
| :--- | :--- | :--- |
| **`FOLIO`** *(JS Book Author)* | Light warm archival sheet as default; explicit color separation between App/JS (`wrangler.json`) and K8s Control Plane responsibilities; marginalia/footnotes for honest engineering caveats and listing annotations (`① ②`); light paper background for code blocks in Light theme. | Serif headings (`Palatino`/`Georgia`) — on dense K8s specs, ports, and `tabular-nums`, they lose clarity to an industrial grotesque and break visual unity with the SVG diagrams. |
| **`PLATE`** *(JS Book Author)* | Zero drop shadows, open `1px` hairline grid, `0–2px` corner geometry, corner registration crosshairs `+` on drawings, and the layered cutaway concept for `Worker Pod` (elevated into diagram `FIG. 02`). | 2.5D isometry for all diagrams — hurts readability of ports, traces, and A4 printing compared to orthogonal `90°` Manhattan routing; dark default. |
| **`DATASHEET`** *(Habr/HN Veteran)* | Printed TI/IEEE datasheet tone; specification stamp header (`SPEC · API · WORKERD · BENCH · STATUS`); section numbering `§01..§05`; single consolidated benchmark ledger (eliminating Hero/Timings duplication); orthogonal `90°` diagrams with port pins (`:8787`, `:7000`, `RO`, `443`); SVG `<pattern>` `45°` hatching for trust zones; bracketed statuses `[PASS]`/`[PENDING]`; single-line monospace inspector bar; print-ready `@media print`. | Full 12-column "form-sheet" borders around every paragraph — crowds the screen; we preserve editorial breathing room between sections. |
| **`OSCILLOSCOPE`** *(Habr/HN Veteran)* | Proportional benchmark scale `0s — 16s` with a vertical dashed cutoff at **`minReadySeconds = 10s`** (visually explains where `14.10s–15.23s` come from); timeline + scrubber (`input[type="range"]`) for DO Handoff (`:7000/ready → 503` while `TCP :8787` stays alive); `[copy]` button in a dedicated snippet header without overlapping code. | Persistent 210px sticky manpage sidebar — steals width from wide C4 diagrams on `1280px` laptops; dark default. |
| **`SPAN-KMD`** *(Bridge Engineer)* | Warm drafting vellum + graphite slate; mineral ink pigments: iron oxide red (App/Worker), Prussian blue (K8s), verdigris (Storage); architectural `45°` dimension ticks; ISO dash-dot `8 4 2 4` for security perimeters; **`SHUTDOWN BUDGET`** safety-margin bar (`20s + 8s + ≥5s ≤ 45s`); double-bordered `Honesty Plaque`; `45°` truss geometry in `icon.svg`. | Outer drafting frame `A·B·C·D` around the entire page — hurts mobile usability and clutters scrolling (registration crosshairs `+` stay only on diagram frames and the Hero stamp). |
| **`CABLE-STAY`** *(Bridge Engineer)* | Achromatic dark cast iron `#121312` (zero `#0b1020` blue tint!); proportional benchmark bars strictly via CSS classes (0 inline `style=""`); **comb-shaped expansion joint** (`.expansion-joint`) as the signature divider between independent architectural layers. | Diagonal cable-stay geometry for diagrams — harder to standardize across 6 varied C4/sequence/security diagrams than an orthogonal `90°` grid; left-edge milestone rail. |
| **`ATELIER SIGNAL`** *(Mistral Engineer)* | Surgical **`45°` chamfer on the top-right corner** (`clip-path`) reserved strictly for 3 entity classes (primary CTA, immutable OCI artifacts, active stamp); **4-pigment `3px` spectral rule** beneath the top bar (encodes the 4 domains); step-by-step context dimming (`opacity: 0.18–0.22`) + discrete square pulse along edges (`stroke-dasharray`, zero neon `blur`). | 5-color palette splitting the `workerd` runtime and OCI bundle across different colors — consolidated strictly into the 4 canonical domains. |
| **`OBSIDIAN RACK`** *(Mistral Engineer)* | Explicit denial stamps on the controller (`[✕ NO OCI PULL]`, `[✕ NO ESBUILD]`, `[✕ NO TENANT CODE]`, `[✕ NO SECRET VALUES]`); double-bordered "Faraday cage" around `:7000`; ASCII glyphs `[—]`, `[+]`, `[!]` in the comparison table; crisp step indicator pills with zero blur. | Phosphor lime `#C6F135` and a global `dot-matrix` page background — clashes with warm archival rigor (the fine grid stays strictly inside diagram canvases). |

**Why `SPEC-KMD` beats generic templates:**
1. **Instant recognizability:** warm archival paper (`#F4F1E8`) + 4 mineral drafting pigments + expansion joints + `45°` chamfer look like a CERN / TI / structural KMD engineering specification, not the hundredth blue Kubernetes landing page.
2. **Visual language = mental model:** the color, hatching, and shape of every node explain at a glance where developer code ends (`FROM scratch` + `wrangler.json`) and where operator boundaries begin (`ClusterStore`, `NetworkPolicy :7000`, `tmpfs /app`, `RefCache`).

---

## 2. Identity Name, Visual Metaphor, and Brand Voice

- **Codename:** **`SPEC-KMD`** *(full name: **SPEC-KMD — Runtime Engineering Datasheet and Signal Atlas**)*
- **Central visual metaphor:** **Detail engineering sheet (KMD / Datasheet)** splitting the four independent structural contours of `kworkerd`, joined across an explicit **expansion joint** (decoupled `FROM scratch` OCI bundle ↔ centralized `cloudflare/workerd`), with honest tolerances (`minReadySeconds`, `SHUTDOWN BUDGET`, `v1alpha1` limits) and switching between a **static drawing (Step 0)** and a **step-by-step signal analyzer (Steps 1..N)**.

### Canonical Coding of the 4 Semantic Domains

Each domain is always encoded as a **triad** (*color + shape/border + hatching/label*) so meaning remains legible even in black-and-white print and for color-vision deficiency:

| # | Semantic Domain | Pigment Light / Dark | Graphic Code in UI and SVG | `kworkerd` Entities |
| :---: | :--- | :--- | :--- | :--- |
| **1** | **App / Worker / JS** (`--dom-app`) | Iron oxide red / vermilion `#B53810` / `#F2774B` | Solid `2px` outline, signature `45°` chamfer on artifacts, label `[APP]` | `workerd` V8 isolate, `wrangler.json`, `FROM scratch` OCI (`@sha256:`), `source.inline`, HTTP `:8787` |
| **2** | **Kubernetes Control Plane** (`--dom-k8s`) | Prussian blue `#1A4B73` / `#6FB0E3` | Orthogonal `2px` frame (`rx=0`), dashed `6 4` for watch/reconcile, label `[K8S]` | `ClusterStore`, `Worker`, `kworkerd-controller`, `RefCache`, `Deployment`, `Service`, `PDB`, GitOps |
| **3** | **Object Storage Foundation** (`--dom-store`) | Verdigris / pine slate `#135D4B` / `#49BE9E` | Reinforced `2.5px` base outline + cross-hatched foundation (`#pat-store`), label `[CAS]` | S3 / R2 / Tigris / GCS, CAS leases (`If-None-Match` / `If-Match` / generations), `<bucket>/<ns>/<name>/`, DO `v1/`, `Purge` |
| **4** | **Security & Isolation Perimeter** (`--dom-sec`) | Archival claret / burgundy `#881C44` / `#E67AA1` | Double outline or ISO dash-dot `8 4 2 4`, diagonal `45°` hatching (`#pat-sec` / `#pat-tmpfs`), label `[SEC]` | `NetworkPolicy :7000`, `WORKERD_CLUSTER_KEY`, RAM `tmpfs /app`, bare-`<NAME>` Secrets Store, `[✕ NO OCI PULL]`, `RefCache` zero-value barrier, `PSS restricted` |

### Brand Voice (Copy & Editorial Tone)

- **Honest, measurable, free of marketing adjectives:** instead of *"blazing fast, enterprise-grade, effortless"* — exact facts (`3.05s`, `15.23s`, `maxSurge: 1`, `minReadySeconds: 10s`, `0 B secrets on disk`).
- **Constraints are part of the spec, not fine print:** `always-on (HA=2)`, `single trust domain`, and `pending external gates` are displayed prominently inside `Honesty Plaque` as proof of engineering maturity.
- **Direct peer dialogue with platform engineers and JS developers:** every design decision immediately answers *"why?"* (for example, *why `livenessProbe` is TCP `:8787` rather than `GET :7000/ready`*).

### Anti-Patterns: What `kworkerd` NEVER Looks Like

- **NO** dark-blue SaaS backgrounds (`#0b1020`, `#0f172a`, `#141d35`) or default Tailwind blue (`#2563eb`, `#3b82f6`).
- **NO** dark-purple AI glow, neon `drop-shadow` / `blur`, glassmorphic cards (`backdrop-filter`), or rainbow gradients on headings and buttons.
- **NO** "inflated" cards (`border-radius: 12–16px`, soft `box-shadow: 0 18px 48px ...`) or colored pill badges (`border-radius: 999px`).
- **NO** decorative emojis, stock illustrations, cloud icons, or diagonal arrows at arbitrary angles on diagrams.
- **NO** duplicating the same metrics across two adjacent sections.
- **NO** CDN fonts, external scripts, inline `style="..."`, `<style>` inside HTML/SVG, or `element.style.*` in JS.

---

## 3. Complete CSS Custom Properties Table (`tokens.css`)

Every color pair is mathematically verified against **WCAG 2.1**:
- Primary text and all 4 domain accents: **≥ 4.7:1** on `--bg`, `--surface`, `--bg-alt`, and their own `--*-tint` (most are ≥ 6.0:1).
- UI control borders (`--rule-ui`, `--rule-strong`): **≥ 3.3:1** (WCAG 1.4.11 Non-Text Contrast).
- CTA buttons: white `#FFFFFF` on Light `--dom-app` (`5.94:1`, hover `#992D0B` = `7.68:1`), dark `#121312` on Dark `--dom-app` (`6.67:1`, hover `#F6916B` = `8.14:1`).

### Token Table (Light default vs Dark)

| CSS Token | Light (`:root` default) | Dark (`[data-theme="dark"]`) | Contrast (L / D on `--surface`) | Purpose |
| :--- | :---: | :---: | :---: | :--- |
| `--bg` | `#F4F1E8` | `#121312` | — | Primary sheet (warm vellum / matte cast iron) |
| `--bg-alt` | `#EAE5D8` | `#181A18` | — | Recessed section / canvas backing |
| `--surface` | `#FCFBF7` | `#1C1E1C` | — | Surface for tables, diagrams, panels |
| `--surface-raised` | `#FFFFFF` | `#242724` | — | Active tab, panel hover state |
| `--code-bg` | `#EFECE2` | `#0D0E0D` | — | Code listings and terminal commands |
| `--ink` | `#16181A` | `#ECEAE2` | `17.19` / `13.93` | Primary ink / warm chalk |
| `--ink-secondary` | `#3A3F45` | `#C5C2B8` | `10.26` / `9.41` | Secondary text, notes, table cells |
| `--ink-muted` | `#575C61` | `#99978E` | `6.52` / `5.73` | Marginalia, axis labels, units |
| `--rule` | `#C9C3B4` | `#2E312E` | — | Thin decorative `1px` grid and internal dividers |
| `--rule-ui` | `#8A8476` | `#6D726C` | `3.59` / `3.41` | Outlines for buttons, inputs, scrubbers, diagram frames |
| `--rule-strong` | `#6E6A5F` | `#8C918A` | `5.21` / `5.22` | Structural lines for tables, stamps, double borders |
| `--dom-app` | `#B53810` | `#F2774B` | `5.73` / `6.00` | **Domain 1:** App / Worker / JS, text, CTA fill |
| `--dom-app-strong` | `#992D0B` | `#F6916B` | `7.68` / `8.14`* | Hover CTA, active outline of selected step |
| `--dom-app-stroke` | `#C84317` | `#E05A2B` | `4.75` / `4.38` | Thick SVG strokes and benchmark bars |
| `--dom-app-tint` | `#FBECE6` | `#2E1C16` | `5.16` / `5.81`† | Backing fill for Domain 1 nodes and badges |
| `--dom-app-on` | `#FFFFFF` | `#121312` | `5.94` / `6.67` | Text over `--dom-app` fill |
| `--dom-k8s` | `#1A4B73` | `#6FB0E3` | `8.83` / `7.19` | **Domain 2:** Kubernetes Control Plane, links |
| `--dom-k8s-tint` | `#E8F0F6` | `#172531` | `7.93` / `6.69`† | Backing fill for Control Plane nodes and zones |
| `--dom-store` | `#135D4B` | `#49BE9E` | `7.53` / `7.30` | **Domain 3:** Object Storage CAS Foundation |
| `--dom-store-tint` | `#E6F2EE` | `#152924` | `6.79` / `6.65`† | Backing fill for storage nodes and prefixes |
| `--dom-sec` | `#881C44` | `#E67AA1` | `8.83` / `6.12` | **Domain 4:** Security, `:7000`, `tmpfs`, Secrets, `RefCache` |
| `--dom-sec-tint` | `#F7E9EE` | `#2E1821` | `7.77` / `6.04`† | Backing fill for security perimeters and `tmpfs` |
| `--st-ok` | `#176037` | `#55C482` | `7.34` / `7.67` | `[PASS]`, `Ready=True`, `200 OK`, `TCP :8787 OPEN` |
| `--st-ok-tint` | `#E7F4EC` | `#15291E` | `6.71` / `7.02`† | Success state backing fill |
| `--st-warn` | `#825200` | `#E6AE3C` | `6.43` / `8.38` | `[PENDING]`, `minReadySeconds`, `CEL margin`, caveats |
| `--st-warn-tint` | `#FAF1DF` | `#2B2212` | `5.93` / `7.82`† | Warning and tolerance backing fill |
| `--st-err` | `#A61E22` | `#F06A6D` | `7.17` / `5.58` | `503 DRAIN`, `PurgeFailed`, `[✕]` denials, `SIGTERM` |
| `--st-err-tint` | `#FCEAEA` | `#2E1718` | `6.39` / `5.58`† | Error / denied state backing fill |
| `--focus-ring` | `#1A4B73` | `#F2774B` | — | Keyboard `:focus-visible` (`2px solid`, `offset: 2px`) |

*\*Contrast of `--dom-app-on` text over `--dom-app-strong`. †Contrast of the domain color over its own `--*-tint`.*

### Canonical `docs/site/tokens.css` (single source for the site and all 6 diagrams)

```css
:root {
  color-scheme: light dark;

  /* Surfaces & Paper */
  --bg: #F4F1E8;
  --bg-alt: #EAE5D8;
  --surface: #FCFBF7;
  --surface-raised: #FFFFFF;
  --code-bg: #EFECE2;

  /* Ink & Rules */
  --ink: #16181A;
  --ink-secondary: #3A3F45;
  --ink-muted: #575C61;
  --rule: #C9C3B4;
  --rule-ui: #8A8476;
  --rule-strong: #6E6A5F;

  /* 4 Semantic Domains */
  --dom-app: #B53810;
  --dom-app-strong: #992D0B;
  --dom-app-stroke: #C84317;
  --dom-app-tint: #FBECE6;
  --dom-app-on: #FFFFFF;

  --dom-k8s: #1A4B73;
  --dom-k8s-tint: #E8F0F6;

  --dom-store: #135D4B;
  --dom-store-tint: #E6F2EE;

  --dom-sec: #881C44;
  --dom-sec-tint: #F7E9EE;

  /* Status & Telemetry */
  --st-ok: #176037;
  --st-ok-tint: #E7F4EC;
  --st-warn: #825200;
  --st-warn-tint: #FAF1DF;
  --st-err: #A61E22;
  --st-err-tint: #FCEAEA;

  --focus-ring: #1A4B73;

  /* Typography (Zero CDN) */
  --font-display: "Bahnschrift", "DIN Alternate", "Helvetica Neue", ui-sans-serif, "Segoe UI", Arial, sans-serif;
  --font-sans: ui-sans-serif, system-ui, -apple-system, "Segoe UI", "Liberation Sans", sans-serif;
  --font-mono: ui-monospace, "Cascadia Mono", "JetBrains Mono", "SFMono-Regular", Menlo, Consolas, "Liberation Mono", monospace;

  /* Geometry & Layout */
  --radius-none: 0px;
  --radius-sharp: 2px;
  --chamfer-sm: polygon(0 0, calc(100% - 7px) 0, 100% 7px, 100% 100%, 0 100%);
  --chamfer-md: polygon(0 0, calc(100% - 10px) 0, 100% 10px, 100% 100%, 0 100%);
  --container-max: 1180px;
  --measure-prose: 66ch;
}

:root[data-theme="dark"] {
  color-scheme: dark;
  --bg: #121312;
  --bg-alt: #181A18;
  --surface: #1C1E1C;
  --surface-raised: #242724;
  --code-bg: #0D0E0D;

  --ink: #ECEAE2;
  --ink-secondary: #C5C2B8;
  --ink-muted: #99978E;
  --rule: #2E312E;
  --rule-ui: #6D726C;
  --rule-strong: #8C918A;

  --dom-app: #F2774B;
  --dom-app-strong: #F6916B;
  --dom-app-stroke: #E05A2B;
  --dom-app-tint: #2E1C16;
  --dom-app-on: #121312;

  --dom-k8s: #6FB0E3;
  --dom-k8s-tint: #172531;

  --dom-store: #49BE9E;
  --dom-store-tint: #152924;

  --dom-sec: #E67AA1;
  --dom-sec-tint: #2E1821;

  --st-ok: #55C482;
  --st-ok-tint: #15291E;
  --st-warn: #E6AE3C;
  --st-warn-tint: #2B2212;
  --st-err: #F06A6D;
  --st-err-tint: #2E1718;

  --focus-ring: #F2774B;
}

@media (prefers-color-scheme: dark) {
  :root:not([data-theme="light"]) {
    color-scheme: dark;
    --bg: #121312;
    --bg-alt: #181A18;
    --surface: #1C1E1C;
    --surface-raised: #242724;
    --code-bg: #0D0E0D;
    --ink: #ECEAE2;
    --ink-secondary: #C5C2B8;
    --ink-muted: #99978E;
    --rule: #2E312E;
    --rule-ui: #6D726C;
    --rule-strong: #8C918A;
    --dom-app: #F2774B;
    --dom-app-strong: #F6916B;
    --dom-app-stroke: #E05A2B;
    --dom-app-tint: #2E1C16;
    --dom-app-on: #121312;
    --dom-k8s: #6FB0E3;
    --dom-k8s-tint: #172531;
    --dom-store: #49BE9E;
    --dom-store-tint: #152924;
    --dom-sec: #E67AA1;
    --dom-sec-tint: #2E1821;
    --st-ok: #55C482;
    --st-ok-tint: #15291E;
    --st-warn: #E6AE3C;
    --st-warn-tint: #2B2212;
    --st-err: #F06A6D;
    --st-err-tint: #2E1718;
    --focus-ring: #F2774B;
  }
}

@media print {
  :root,
  :root[data-theme="dark"] {
    color-scheme: light;
    --bg: #FFFFFF;
    --bg-alt: #F8F8F6;
    --surface: #FFFFFF;
    --surface-raised: #FFFFFF;
    --code-bg: #F5F5F2;
    --ink: #111111;
    --ink-secondary: #2A2A2A;
    --ink-muted: #4A4A4A;
    --rule: #BDBDBD;
    --rule-ui: #666666;
    --rule-strong: #222222;
    --dom-app: #9E2E0C;
    --dom-app-stroke: #9E2E0C;
    --dom-app-tint: #FBF1ED;
    --dom-k8s: #153E60;
    --dom-k8s-tint: #EEF3F7;
    --dom-store: #0E4B3C;
    --dom-store-tint: #EDF5F2;
    --dom-sec: #701537;
    --dom-sec-tint: #F7ECF0;
    --st-ok: #13502D;
    --st-warn: #6E4500;
    --st-err: #8F181C;
  }
}
```

> **Theme precedence rule:** `tokens.css` sets Light as the base `:root` theme; when the OS prefers dark mode, Dark activates unless the user has explicitly selected `[data-theme="light"]` or `[data-theme="dark"]`. In `app.js` / `diagram.js`, the choice can be persisted in `localStorage` (`kwd-theme`) inside `try/catch` (safe in private mode / `file://`).

---

## 4. Typography, Grid, Geometry, and Signature Micro-details

### 4.1 Typography (Zero CDN)

- **Display / Headings (`--font-display`):** `"Bahnschrift", "DIN Alternate", "Helvetica Neue", ui-sans-serif, "Segoe UI", Arial, sans-serif` — an industrial DIN feel (preinstalled on Windows 10/11 and macOS, clean fallback on Linux).
  - `H1`: `clamp(2.05rem, 4.4vw, 3.35rem)`, `font-weight: 700`, `line-height: 1.06`, `letter-spacing: -0.03em`.
  - `H2` (section heading): `clamp(1.38rem, 2.5vw, 1.85rem)`, `font-weight: 700`, `line-height: 1.18`, `letter-spacing: -0.02em`.
  - `H3`: `1.02rem`, `font-weight: 700`, `line-height: 1.3`.
- **Prose and UI (`--font-sans`):** `1rem` (`16px`), `line-height: 1.6`, paragraph measure capped at `max-width: 66ch`.
- **Technical labels, numbers, YAML, ports, tables (`--font-mono`):**
  - **Mandatory everywhere for numbers:** `font-variant-numeric: tabular-nums lining-nums;`.
  - Section indices (`§01`, `FIG. 04`, `SPEC`), ports (`:8787`, `:7000`), bracketed statuses (`[PASS]`, `[RO]`): `0.75rem`, `text-transform: uppercase`, `letter-spacing: 0.08em`, `font-weight: 600`.
  - Inline `<code>`: `0.875em`, background `--code-bg`, border `1px solid var(--rule)`, `padding: 0.08em 0.34em`, `border-radius: 2px`.

### 4.2 Grid and Geometry (Zero "Inflated" Cards)

- **Container:** `width: min(var(--container-max), 100% - 2rem); margin-inline: auto;`.
- **Zero drop shadows:** `box-shadow: none` across the entire site and all diagrams. Hierarchy is built using `1px solid var(--rule)`, `1px solid var(--rule-ui)`, `2px solid var(--rule-strong)`, and plane shifts (`--bg` ↔ `--surface` ↔ `--bg-alt`).
- **Exposed hairline grid:** multi-column panels (`pillars`, `atlas`, `docs`) are assembled with `gap: 1px; background: var(--rule); border: 1px solid var(--rule-ui);`, while inner cells use `background: var(--surface); border-radius: 0;` — blocks are cut from a single sheet rather than floating as "bubbles".
- **Corner discipline:**
  - Globally: `border-radius: 0px` (panels, tables, diagrams, catalog cards) or `2px` (control buttons, inputs, inline `code`).
  - **Signature `45°` chamfer (`clip-path: var(--chamfer-md)` / `var(--chamfer-sm)`)** is permitted **strictly on 3 element classes**:
    1. Primary action button (`.btn-primary`, color `--dom-app`).
    2. Immutable OCI / `FROM scratch` artifact nodes in diagrams (`.d-node--artifact`).
    3. `icon.svg` and the active version stamp in the header.
    *(Do not apply to ordinary cards, tables, or text blocks — otherwise the chamfer loses its semantic meaning!)*

### 4.3 Signature `SPEC-KMD` Micro-details

1. **4-pigment spectral rule below the sticky top bar (`.spectral-rule`):**
   Height `3px`, 4 equal segments (`linear-gradient(90deg, var(--dom-app) 0 25%, var(--dom-k8s) 25% 50%, var(--dom-store) 50% 75%, var(--dom-sec) 75% 100%)`). Encodes the 4 domains from the very first pixel of the page.
2. **Section index badges (`§01 .. §05`):**
   Before each `H2` sits a strict monospace prefix badge `.section-index` (`border: 1px solid var(--rule-strong); padding: 0.15rem 0.45rem; font-family: var(--font-mono); font-size: 0.74rem;`), e.g. `§01 // MEASURED LATENCY`, `§02 // ARCHITECTURE ATLAS`.
3. **Comb-shaped expansion joint (`.expansion-joint`):**
   Divider between key structural sections (height `10px`, `border-block: 1px solid var(--rule-ui)`), implemented in **pure CSS** (no SVG files and no inline `style=""`):
   ```css
   .expansion-joint {
     height: 10px;
     border-block: 1px solid var(--rule-ui);
     background-color: var(--bg-alt);
     background-image:
       repeating-linear-gradient(90deg, var(--rule-strong) 0 8px, transparent 8px 18px),
       repeating-linear-gradient(90deg, transparent 0 9px, var(--rule) 9px 17px, transparent 17px 18px);
     background-size: 18px 5px, 18px 5px;
     background-position: 0 0, 0 5px;
     background-repeat: repeat-x;
   }
   ```
   Visually symbolizes the "expansion joint" between the application (`FROM scratch`) and the runtime (`workerd`).
4. **Proportional benchmark bars (100% CSP-clean, 0 inline `style=""`):**
   Single linear scale `0s — 16s` (`100% = 16000 ms`) with a vertical dashed cutoff line `.bench-ref-10s` at `left: 62.5%` (`minReadySeconds = 10s`, color `--st-warn`). Bar widths are defined strictly by static classes in `style.css`:
   - `.bench-bar--install` (`width: 19.05%`, color `--dom-k8s`) — `T_INSTALL = 3.05s` (`3047.7 ms`)
   - `.bench-bar--store` (`width: 8.74%`, color `--dom-store`) — `T_STORE = 1.40s` (`1398.6 ms`)
   - `.bench-bar--inline-v1` (`width: 93.23%`, color `--dom-app-stroke`) — `T_INLINE_V1 = 14.92s` (`14916.0 ms`)
   - `.bench-bar--inline-v2` (`width: 88.13%`, color `--dom-app-stroke`) — `T_INLINE_V2 = 14.10s` (`14100.7 ms`)
   - `.bench-bar--oci-v2` (`width: 95.21%`, color `--dom-app-stroke`) — `T_OCI_V2 = 15.23s` (`15232.9 ms`)
   *(For other scales, such as `SHUTDOWN BUDGET` `0s — 45s` inside diagrams, use SVG `<rect width="...">` or dedicated CSS classes `.budget-delay { width: 44.44%; }`, `.budget-stop { width: 17.78%; }`, `.budget-cel { width: 11.11%; }`, `.budget-headroom { width: 26.67%; }` — always 0 inline `style=""`!)*
5. **Non-overlapping code listing header (`.code-listing`):**
   The `[copy]` button **never** floats `position: absolute` over code lines (as it did in the old `style.css`!). Each listing consists of two stacked bands with a `3px` domain-colored left spine (`.code-listing--app`, `--k8s`, `--sec`):
   - `.code-header`: `display: flex; justify-content: space-between; align-items: center;` — left: `LISTING 03.2 · deploy/worker.yaml`, right: monospace mode tag + `[copy]` button (switches to `[copied]` on click, class `.is-copied` in `--st-ok`).
   - `.code-body`: `<pre><code>...</code></pre>` on `--code-bg` with sufficient `overflow-x: auto` and zero overlap on mobile.
6. **Marginalia and footnotes (`.sidenote` / `.marginalia`):**
   For benchmark methodology, code annotations, and honest constraints: a block with a `2px dashed var(--rule-strong)` left border, `--bg-alt` background, small monospace heading (`NOTE †1 · METHODOLOGY`, `SCOPE · V1ALPHA1`), and high-contrast `--ink-secondary` copy. On desktop `≥ 1040px`, it sits in the right-hand column (`280px`) of the Quickstart and Benchmarks sections; on narrower screens it flows beneath the block.
7. **Honesty Plaque (`.honesty-plaque`):**
   Double structural outline (`border: 2px solid var(--rule-strong); outline: 1px solid var(--rule-ui); outline-offset: -5px;`), top technical strip `HONEST SCOPE PLAQUE · V1ALPHA1 · PRE-V0.1.0`, bracketed markers `[ALWAYS-ON: HA=2]`, `[SINGLE TRUST DOMAIN]`, `[PENDING: REMOTE CI / GHCR / GCS / WI]`.
8. **Corner registration crosshairs (`+`):**
   Placed only at the 4 corners of diagram plate frames (`.diag-plate`) via CSS `::before`/`::after` or an SVG `<g class="d-regmarks">` group.

### 4.4 Rules for `@media print` and `prefers-reduced-motion`

- **`@media print`:**
  - Hide `.topbar-nav`, `#theme-toggle`, `.copy-btn`, `.diag-controls` (Play/Pause/Scrubber toolbar).
  - Force the light print palette (`#FFFFFF` background, `#111111` ink, preserving SVG `<pattern>` hatching).
  - On every diagram, force **all layers to `opacity: 1`** (equivalent to Step 0) + expand the printable step list `.diag-captions` (`display: block` in print) so every printed page is a self-contained A4 document (`break-inside: avoid` on `.diag-plate`, `.honesty-plaque`, `.bench-ledger`).
- **`@media (prefers-reduced-motion: reduce)`:**
  - Completely disable `animation: none` on all SVG edge pulses and transitions `transition: none`.
  - In `diagram.js`, prohibit auto-starting the Play loop (if the user manually clicks Play, steps advance discretely without smooth animations, or the Play button is labeled `Step mode`). Step-by-step navigation via `Prev/Next/Pills/Scrubber/Keyboard` remains 100% functional!

---

## 5. Exact Specification for the New `docs/site/icon.svg`

The old `icon.svg` (a rounded `#2563eb` blue square with a system-font letter `K`) is replaced entirely with the **purely geometric 64×64 vector emblem `SPEC-KMD` — "Isolated Truss Joint `K`"** (0 `<text>` elements, 5 pure geometric primitives, crisp legibility at `16×16` favicon and `64×64` header size, works on both light and dark backgrounds thanks to its own contrasting edge).

### Symbolism and Coordinate Anatomy (`viewBox="0 0 64 64"`)

1. **Outer plate with `45°` chamfer** (`M2 2 H50 L62 14 V62 H2 Z`, fill `#16181A`, stroke `#6E736D` `2px`) — recognizable industrial `SPEC-KMD` silhouette that neither blends into warm vellum nor disappears into a dark browser tab.
2. **Left vertical column** (`x=13..22`, `y=13..51`, color `#6FB0E3`, contrast `7.63:1`) — **Kubernetes Control Plane** (`ClusterStore`, `Worker`, `kworkerd-controller`).
3. **Lower `45°` diagonal strut** (`(22,31)→(33,31)→(49,47)→(38,47)`, color `#ECEAE2`, contrast `14.78:1`) — **HA `workerd` fleet (`replicas: 2+`)**, rigidly connected to the control column.
4. **Base foundation plate** (`x=35..51`, `y=47..51`, color `#49BE9E`, contrast `7.75:1`) — **Object Storage CAS Foundation** (`s3://` / `gs://`), aligned strictly along baseline `y=51`.
5. **Upper detached `45°` block** (`(26,27)→(40,13)→(51,13)→(37,27)`, color `#F06435`, contrast `5.58:1`) — **App / `FROM scratch` OCI Bundle / JS Isolate**, aligned along top line `y=13` and **physically separated by an exact `4px` air gap** horizontally (`x=22..26`) and vertically (`y=27..31`) — the literal visual symbol of *the expansion joint, `readOnlyRootFilesystem`, and zero code execution inside the controller*.

### Ready-to-use `docs/site/icon.svg`

```xml
<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64" role="img" aria-label="kworkerd emblem">
  <path d="M2 2 H50 L62 14 V62 H2 Z" fill="#16181A" stroke="#6E736D" stroke-width="2" stroke-linejoin="miter"/>
  <rect x="13" y="13" width="9" height="38" fill="#6FB0E3"/>
  <polygon points="22,31 33,31 49,47 38,47" fill="#ECEAE2"/>
  <rect x="35" y="47" width="16" height="4" fill="#49BE9E"/>
  <polygon points="26,27 40,13 51,13 37,27" fill="#F06435"/>
</svg>
```

---

## 6. Static + Dynamic Diagram Grammar (`C4` & Motion Contract)

This section is the **strict shared contract** for both the agent building the 6 interactive HTML/SVG visualizations and the agent building `docs/site/`. Any diagram built to this contract works without a single edit:
1. as a **standalone HTML page** (`docs/site/diagrams/01..06-*.html`);
2. as an **embedded interactive plate** inside `docs/site/index.html`;
3. as a **static C4 drawing** without JavaScript (`Step 0`) and when printed to PDF (`@media print`).

### 6.1 Unified File Architecture (`docs/site/`)

```text
docs/site/
├── index.html                          # Landing page (embeds FIG. 02 + showcase of all 6 plates)
├── icon.svg                            # New 64×64 SPEC-KMD emblem
├── tokens.css                          # Shared tokens (Light/Dark/Print)
├── style.css                           # Landing page and benchmark ledger styles
├── diagram.css                         # Shared styles for ALL diagrams (SVG archetypes, controls, motion)
├── diagram.js                          # Shared step-by-step playback controller [data-diagram]
├── app.js                              # Theme toggle, Quickstart tabs, [copy], calls KwdDiagram.initAll()
└── diagrams/
    ├── 01-business-value-flow.html     # FIG. 01 [BUSINESS] · Value, Decoupled CI & Measured Speed
    ├── 02-architecture-c4.html         # FIG. 02 [ARCHITECTURE] · C4 System Context & Control/Data Plane Separation
    ├── 03-pod-staging-anatomy.html     # FIG. 03 [CORE 1/4] · Worker Pod Anatomy, OCI Staging & RAM-only /app
    ├── 04-secrets-refcache.html        # FIG. 04 [CORE 2/4] · Zero-Disk Secrets Pipeline & Value-Stripping RefCache
    ├── 05-do-handoff-rollout.html      # FIG. 05 [CORE 3/4] · Zero-Downtime Rollout, DO Handoff & Shutdown Budget
    └── 06-security-cas-purge.html      # FIG. 06 [CORE 4/4] · Security Perimeters, CAS Prefix Jailing & Retain vs Purge
```

Each standalone page in `docs/site/diagrams/` links **strictly the same external files** (`../tokens.css`, `../diagram.css`, `../diagram.js`), carries the same `<meta http-equiv="Content-Security-Policy" ...>`, includes a compact top navigation bar `.plate-topbar` (`← kworkerd` | switcher `FIG. 01 · 02 · 03 · 04 · 05 · 06` | theme toggle button), and hosts the main plate `<section class="diag-plate" data-diagram="...">`.

### 6.2 Strict CSP Checklist for Diagrams

- **FORBIDDEN:** `style="..."` on any HTML/SVG element, `<style>` inside `<head>` or `<svg>`, inline `<script>`, `onclick=`/`oninput=`, `el.style.opacity = ...`, `el.style.width = ...`.
- **ALLOWED and RECOMMENDED:**
  - CSS classes from `diagram.css` (`class="d-node d-node--app"`, `.is-active`, `.is-traced`, `.is-dimmed`, `.is-step-hidden`).
  - `data-*` attributes (`data-diagram`, `data-step`, `data-steps`, `data-persist`, `data-only-steps`, `data-theme`).
  - SVG geometry/presentation attributes (`x`, `y`, `width`, `height`, `d`, `points`, `viewBox`, `marker-end`, `text-anchor`) — these do **not** violate `style-src 'self'`. Assign colors, stroke widths, and dashes through `diagram.css` classes so Light/Dark/Print themes switch automatically!

### 6.3 SVG Grammar: Grid, Lines, Hatching, and Node Archetypes

#### Canvas and Routing
- **Recommended `viewBox`:** `0 0 1040 520` (or `0 0 1040 580` for dense diagrams `FIG. 03`, `FIG. 05`, `FIG. 06`) — a comfortable 16:8–16:9 ratio for `1280px+` screens and landscape/portrait A4 print.
- **Canvas background (`.d-canvas`):** filled with `--surface` plus a fine SVG coordinate grid `<pattern id="pat-grid" width="24" height="24">` (`stroke: var(--rule); stroke-opacity: 0.45; stroke-width: 0.5`).
- **Strictly orthogonal Manhattan routing (`90°`):** all connectors are `<path d="M ... H ... V ...">` with `stroke-linejoin: miter; stroke-linecap: square;`. No diagonal lines and no decorative Bezier curves.
- **Stroke weight hierarchy:**
  - `2.5px` — structural outlines (`Worker Pod`, `ClusterStore` foundation, cluster boundaries).
  - `2.0px` — standard nodes and active data-plane edges (`.d-edge--data`).
  - `1.5px` — control-plane edges (`.d-edge--ctrl`, `stroke-dasharray: 6 4`).
  - `1.5px` — security perimeters (`.d-zone--sec`, `stroke-dasharray: 8 4 2 4`, ISO centerline).
  - `1.0px` — dimension and witness lines (`.d-dim`) with architectural `45°` ticks (`marker-start`/`marker-end` `#m-tick`).

#### Mandatory `<defs>` Block (Markers and Hatch Patterns for 100% B/W Legibility)
Every SVG diagram includes a shared `<defs>` set (using a unique prefix `id` when embedding multiple SVGs on one page, e.g., `p1-arrow-app`, `p1-pat-sec`):
- **Arrowheads / terminators:** sharp `7×7` triangular arrows (`#m-arrow-app`, `#m-arrow-k8s`, `#m-arrow-store`, `#m-arrow-sec`, `#m-arrow-ink`), `5×5` square anchor pin (`#m-pin`), `45°` tick (`#m-tick`) for dimension lines (`20s`, `8s`, `≥5s`).
- **4 canonical `<pattern>` hatches:**
  1. `#pat-tmpfs`: dense `45°` diagonal hatching (`spacing: 7px`, `stroke: var(--dom-sec)`, `opacity: 0.22`) — **RAM-only `emptyDir: Memory` (`/app`)** zone.
  2. `#pat-sec`: sparse reverse `-45°` diagonal (`spacing: 10px`, `stroke: var(--dom-sec)`, `opacity: 0.16`) — **isolation perimeter (`NetworkPolicy :7000`, Faraday cage)**.
  3. `#pat-store`: cross-hatched foundation (`spacing: 10px`, `stroke: var(--dom-store)`, `opacity: 0.14`) — **Object Storage (`s3://` / `gs://`) foundation**.
  4. `#pat-sandbox`: sparse dot/cross grid (`spacing: 12px`, `stroke: var(--dom-k8s)`, `opacity: 0.18`) — **optional `runtimeClassName` (gVisor / Kata)**.

#### Node Archetypes and CSS Classes (`diagram.css`)

| SVG Class | Purpose | Visual Properties |
| :--- | :--- | :--- |
| `.d-node` | Base node group `<g>` | `opacity 0.18s ease` transition; contains background rectangle `.d-box`, top bar/spine `.d-accent-bar`, title `.d-title`, subtitles `.d-sub`, tag `.d-tag` |
| `.d-node--app` | **Domain 1** (App / Worker / JS) | `.d-box { fill: var(--surface); stroke: var(--dom-app); stroke-width: 2; }`, `.d-accent-bar { fill: var(--dom-app); }`, header fill `--dom-app-tint` |
| `.d-node--artifact` | Immutable OCI / `FROM scratch` bundle | Modifier on `.d-node--app`: outline drawn as a `<polygon>` with a `45°` chamfer at the top-right corner (`12px`) |
| `.d-node--k8s` | **Domain 2** (K8s Control Plane) | `.d-box { fill: var(--surface); stroke: var(--dom-k8s); stroke-width: 2; }`, `.d-accent-bar { fill: var(--dom-k8s); }`, backing `--dom-k8s-tint` |
| `.d-node--store` | **Domain 3** (Object Storage CAS) | `.d-box { fill: var(--surface); stroke: var(--dom-store); stroke-width: 2.5; }`, `4px` bottom foundation bar `--dom-store`, optional background fill `url(#pat-store)` |
| `.d-node--sec` | **Domain 4** (Security / Secrets / `tmpfs`) | `.d-box { fill: var(--dom-sec-tint); stroke: var(--dom-sec); stroke-width: 2; }`, double outline or `stroke-dasharray: 8 4 2 4` for barriers/fences |
| `.d-zone` | Trust container zone (`Namespace`, `Worker Pod`, `PSS restricted`) | Transparent or hatched backing, monospace top tab label `.d-zone-label`, `data-persist="always"` |
| `.d-port` | Port pin on block edge (`:8787`, `:7000`, `RO`, `443`) | Small `rx=0` rectangle, `fill: var(--surface-raised)`, `stroke: <domain>`, monospace `10px` `font-weight: 700` |
| `.d-deny` | Denial stamp on controller (`[✕ NO OCI PULL]`, etc.) | Fill `--st-err-tint`, border `1px solid var(--st-err)`, text `--st-err`, mono `9.5px` uppercase |
| `.d-status-ok` / `--warn` / `--err` | Status indicator (`200 OK`, `10s WAIT`, `503 DRAIN`) | Rectangular badge with a `5×5` square marker on the left (zero glowing round traffic lights!) |
| `.d-edge` | Orthogonal connector `<path>` | `fill: none; stroke-width: 1.75;`, domain modifiers `.d-edge--app`, `--k8s`, `--store`, `--sec`, `--err`, dashed `.d-edge--ctrl` (`6 4`), label `.d-edge-label` on a `--surface` rectangular mask (so the line never crosses through text!) |

#### Typography Inside SVG
- `.d-title`: `font-family: var(--font-display); font-size: 13.5px; font-weight: 700; fill: var(--ink);`
- `.d-sub`: `font-family: var(--font-sans); font-size: 11px; fill: var(--ink-secondary);`
- `.d-mono`: `font-family: var(--font-mono); font-size: 10.5px; fill: var(--ink-secondary); font-variant-numeric: tabular-nums;`
- `.d-zone-label`: `font-family: var(--font-mono); font-size: 10px; font-weight: 700; letter-spacing: 0.06em; text-transform: uppercase;`
- `.d-edge-label`: `font-family: var(--font-mono); font-size: 10px; font-weight: 600; fill: var(--ink);`

### 6.4 Static-First + Step-by-Step Motion Contract (`diagram.js` & DOM Protocol)

#### Plate Markup (`.diag-plate`) — identical for standalone and embedded

```html
<section class="diag-plate" id="plate-02" data-diagram="02-architecture-c4" data-step="0" data-steps="6" tabindex="0" aria-labelledby="plate-02-title">
  <header class="diag-head">
    <div class="diag-meta">
      <span class="diag-fig">FIG. 02</span>
      <h3 class="diag-title" id="plate-02-title">System Architecture &amp; Control/Data Plane Separation</h3>
    </div>
    <div class="diag-domains" aria-label="Semantic domains">
      <span class="dom-chip dom-chip--app">APP/JS</span>
      <span class="dom-chip dom-chip--k8s">K8S CTRL</span>
      <span class="dom-chip dom-chip--store">CAS STORE</span>
      <span class="dom-chip dom-chip--sec">SEC/ISO</span>
    </div>
  </header>

  <div class="diag-viewport">
    <svg class="diag-svg" viewBox="0 0 1040 520" role="img" aria-describedby="plate-01-desc">
      <title>kworkerd System Context Diagram</title>
      <desc id="plate-01-desc">Full description of the diagram for screen readers and static fallback...</desc>
      <!-- Nodes with data-steps="1 3", zones with data-persist="always", transient badges with data-only-steps="3 4" -->
    </svg>
  </div>

  <!-- Single-line monospace inspector (updated from .diag-captions on step change) -->
  <div class="diag-inspector" role="status" aria-live="polite">
    <span class="diag-inspector-step" data-role="step-badge">STEP 00/06 · OVERVIEW</span>
    <span class="diag-inspector-text" data-role="step-text">Complete kworkerd topology: four independent contours with zero tenant code execution inside the controller.</span>
  </div>

  <!-- Control toolbar (hidden in @media print; Step 0 remains fully readable with no-JS) -->
  <div class="diag-controls" role="toolbar" aria-label="Diagram step controls">
    <div class="diag-transport">
      <button type="button" class="d-btn d-btn--play" data-action="play" aria-pressed="false">Play</button>
      <button type="button" class="d-btn" data-action="prev" aria-label="Previous step">← Prev</button>
      <button type="button" class="d-btn" data-action="next" aria-label="Next step">Next →</button>
      <button type="button" class="d-btn" data-action="reset" aria-label="Show full overview">Reset (0)</button>
    </div>
    <div class="diag-scrubber-wrap">
      <label class="sr-only" for="scrub-01">Timeline step</label>
      <input id="scrub-01" class="diag-scrubber" type="range" min="0" max="6" step="1" value="0" data-role="scrubber">
    </div>
    <div class="diag-pills" role="tablist" aria-label="Jump to step">
      <button type="button" class="d-pill is-current" role="tab" aria-selected="true" data-goto="0">00 All</button>
      <button type="button" class="d-pill" role="tab" aria-selected="false" data-goto="1">01 CI→OCI</button>
      <!-- ... 02..06 -->
    </div>
  </div>

  <!-- Semantic list of captions for all steps: single source of truth for diagram.js, no-JS, and @media print! -->
  <ol class="diag-captions">
    <li data-caption-step="0" data-label="OVERVIEW">Complete topology...</li>
    <li data-caption-step="1" data-label="CI → OCI">App CI builds...</li>
    <!-- ... -->
  </ol>
</section>
```

#### Exact State Logic (`diagram.js` + `diagram.css`)

1. **Step 0 (default static overview):**
   - `data-step="0"` — `.is-active`, `.is-traced`, and `.is-dimmed` are removed from all elements. All base nodes and edges display at `opacity: 1`.
   - Elements with `data-only-steps="3 4"` (not containing `0`) receive `.is-step-hidden` (`display: none`). Elements with `data-only-steps="0"` (e.g., static summary badge `200 → 503 on SIGTERM`) are visible on Step 0 and hidden on dynamic steps!
2. **Step `k` (`1 <= k <= N`):**
   For every SVG element with `data-steps`, `data-persist`, or `data-only-steps`:
   - If the element has `data-only-steps`: show (remove `.is-step-hidden`) if and only if `k` is listed in `data-only-steps`; if shown and `k > 0`, add `.is-active`.
   - If `k` is listed in `data-steps`: assign **`.is-active`** (`opacity: 1`; `.d-box` increases to `stroke-width: 2.75px`; `.d-edge` activates the discrete pulse flow!).
   - Otherwise, if `data-persist="always"` (outer frames, scale axes, legends): neutral context (`opacity: 0.72`).
   - Otherwise, if at least one step `s < k` is listed in `data-steps` (completed history): assign **`.is-traced`** (`opacity: 0.50`, solid line with no pulse).
   - Otherwise (future/unused branches): assign **`.is-dimmed`** (`opacity: 0.18`).
3. **Signal-flow animation on active edges (zero neon glow!):**
   Atop the active base line `.d-edge` (or on its duplicate `<path class="d-pulse">`), square segments advance mechanically in discrete steps:
   ```css
   @keyframes kwd-signal-flow {
     from { stroke-dashoffset: 28; }
     to { stroke-dashoffset: 0; }
   }
   .d-edge.is-active {
     stroke-width: 2.5;
   }
   .d-edge.is-active.d-edge--animated,
   .d-pulse.is-active {
     stroke-dasharray: 5 9;
     animation: kwd-signal-flow 0.9s linear infinite;
   }
   @media (prefers-reduced-motion: reduce) {
     .d-edge.is-active.d-edge--animated,
     .d-pulse.is-active {
       animation: none;
       stroke-dasharray: none;
     }
   }
   ```
   *(The SVG `<path>` direction must always match the data/signal flow direction so that positive `28 → 0` `stroke-dashoffset` drives the pulse strictly from source to sink!)*
4. **Keyboard navigation (when focus is inside `.diag-plate` or on a standalone page):**
   - `ArrowRight` → next step (`0 → 1 → ... → N → 0`).
   - `ArrowLeft` → previous step (`0 ← 1 ← ... ← N`).
   - `Space` → Play / Pause autoplay (`3200 ms` interval; pauses automatically on manual click, `blur`/tab hide via `visibilitychange`, and under `prefers-reduced-motion: reduce`).
   - `Home` or `0` → Reset to Step `0` (full overview).
   - `End` → last step `N`.
   - Digits `1`..`9` → jump directly to that step (if `<= data-steps`).
   *(Call `e.preventDefault()` on `Space` / `ArrowLeft` / `ArrowRight` for a focused plate, but do not intercept input when focus is inside `<input>`/`<a>`.)*
5. **`.diag-captions` visibility:**
   - On screen with JS active (`html.js-ready`): `.diag-captions` is compactly hidden (or expandable via `<details>`), and the current caption renders in the single-line `.diag-inspector`.
   - **Without JS** (no `.js-ready` class) and in **`@media print`**: `.diag-captions` renders in full as a neat numbered drafting legend beneath the diagram!

### 6.5 Catalog of 6 Required Interactive Visualizations (`1 Business + 1 Architecture + 4 Core`)

| ID and File | Category and Plate Title | Core Engineering / Business Question | Steps (`0` = static overview + `1..N`) |
| :--- | :--- | :--- | :--- |
| **`FIG. 01`** `diagrams/01-business-value-flow.html` | **[BUSINESS]** **Business Value, Decoupled Delivery & Measured Speed** | Why does a platform team pick `kworkerd` over hand-rolled manifests: how are CI and Runtime decoupled, where do bucket secrets live, and what makes up the real `3.05s – 15.23s` timings? | `0` Full value map · `1` Hand-rolled manifest problem (N repos rebuild `workerd`, risk of leaking bucket keys into CI) · `2` `kworkerd` flow: CI builds only `FROM scratch` (`no_bundle: true`, 0 bucket keys) · `3` Centralized V8/`workerd` CVE patch via one `--workerd-image` flag · `4` Automatic security defaults (`NetPol :7000`, `PDB`, `ClusterKey`, `PSS restricted`) · `5` Measured `Step 9.3 Run 2` scale (`3.05s / 1.40s / 14.92s / 14.10s / 15.23s` vs `minReadySeconds=10s`) |
| **`FIG. 02`** `diagrams/02-architecture-c4.html` | **[ARCHITECTURE]** **System Architecture & Control/Data Plane Separation** *(C4 L1–L2, flagship embedded in `index.html`)* | How are CI, GitOps, controller, pods, and Object Storage separated — and why does the controller never touch tenant code or secret values? | `0` Full C4 topology · `1` CI `esbuild → FROM scratch` + `@sha256` · `2` GitOps pin `Worker CR` · `3` Reconcile + `[✕ NO OCI PULL / ESBUILD / TENANT CODE / SECRET VALUES]` · `4` `initContainer` staging `/app` (`tmpfs`) · `5` HTTP `:8787` & CAS `v1/` · `6` Centralized `--workerd-image` patch |
| **`FIG. 03`** `diagrams/03-pod-staging-anatomy.html` | **[CORE 1/4]** **Worker Pod Anatomy, OCI Staging & RAM-only `/app`** *(C4 L3)* | What happens inside a `PSS restricted (UID 65532)` pod from pulling `@sha256:` to mounting read-only `/app`? | `0` Full pod cutaway · `1` Pull `@sha256:` (`originGuardTransport`, system CAs) · `2` Verify-before-extract into `stage-tmp` (`os.OpenRoot`, rejects symlinks/path traversal) · `3` `wrangler.jsonc → wrangler.json` (19 cluster keys, `no_bundle: true`) · `4` Build `overlay.json` (`ContractVersion=4`) → `tmpfs /app` (RO) · `5` Start `workerd` (`--data-dir=/data`, `:8787`, `:7000`) |
| **`FIG. 04`** `diagrams/04-secrets-refcache.html` | **[CORE 2/4]** **Zero-Disk Secrets Pipeline & Value-Stripping `RefCache`** | How do secrets reach `workerd` memory with `0 B` on disk and in the bucket, and how does S3 rotation differ from GCS? | `0` Flow and barrier map · `1` `RefCache` strips `Data`/`StringData`/`BinaryData` right after wire-decode → `kworkerd-hmac-key` over `UID+resourceVersion` · `2` `secretsStoreRefs` → bare `<NAME>` env in `workerd` RAM · `3` `secretRefs` → `0400` in `stage` → `tmpfs /app/wrangler.json` · `4` Rotation: `s3://` (`AWS_CREDENTIALS_FILE` zero-restart) vs `gs://` (`store-creds-revision` rollout) and `SSL_CERT_FILE` · `5` Fail-closed guards (SA tokens, managed secrets, `0 B` disk/bucket) |
| **`FIG. 05`** `diagrams/05-do-handoff-rollout.html` | **[CORE 3/4]** **Zero-Downtime Rollout, DO Handoff & Shutdown Budget** *(Swimlane Timeline)* | Why does a rollout take `~14–15s`, and why must `livenessProbe` be `TCP :8787` instead of `GET :7000/ready`? | `0` HA state + `SHUTDOWN BUDGET` bar (`20s + 8s + ≥5s ≤ 45s`) · `1` `maxSurge: 1` launches `Pod B (v2)` · `2` `Pod B` acquires lease → `:7000/ready 200` + `minReadySeconds: 10s` · `3` `SIGTERM` to `Pod A`: **`:7000/ready → 503`**, while **`TCP :8787 OPEN`** (liveness does not kill it!) · `4` Flush DO commits to `v1/` and hand off ownership to `Pod B` · `5` Clean `Pod A` exit with headroom before `SIGKILL (45s)` |
| **`FIG. 06`** `diagrams/06-security-cas-purge.html` | **[CORE 4/4]** **Security Perimeters, CAS Prefix Jailing & `Retain` vs `Purge`** | How are `:7000` and the bucket protected (NetPol, WI, `runtimeClassName`), how does prefix jailing work, and why does `Purge` refuse `--cascade=foreground`? | `0` Full perimeter and lifecycle map · `1` "Faraday cage" `NetworkPolicy/<name>-cluster` (`:7000` HMAC) + `httpIngressFrom` (`:8787`) + `runtimeClassName` (gVisor/Kata) · `2` `ClusterStore` trust boundary: shared `credentialsSecretRef` vs EKS/GKE WI (`<bucket>/<ns>/*`) + 6-request CAS probe `_kworkerd-probe/` · `3` Prefix jailing `<bucket>/<ns>/<name>/` (spares `w10`/`w2`) + `kworkerd.io/in-use` · `4` `deletionPolicy: Retain` (immediate finalizer removal, preserves `v1/`, re-attach) · `5` `deletionPolicy: Purge` (refuses `foregroundDeletion`, scale-to-0 without mutating `spec.replicas`, `<name>-purge` `Job`, `skip-purge-on-delete`) |

---

## 7. Landing Page Architecture Plan (`docs/site/index.html`, Anti-Duplication Blueprint)

Primary structural fix: **eliminating the duplication of the 5 benchmark numbers** between `.hero-card` and `#timings`. Each measured number now appears **exactly once** — in the unified `§01` section, visually calibrated against `minReadySeconds = 10s`.

### Top-to-Bottom Section Structure

1. **`<header class="topbar">` + `.spectral-rule` (`3px`):**
   - Left: `<img src="./icon.svg" width="32" height="32">` + `kworkerd` + `V1ALPHA1` stamp (`1px` border, no pill rounding).
   - Nav: `Benchmarks` (`#benchmarks`), `Diagrams (6)` (`#diagrams`), `Quickstart` (`#quickstart`), `Comparison` (`#comparison`), `Docs` (`#docs`), theme toggle `#theme-toggle` (`[DARK]` / `[LIGHT]`).
   - Directly beneath the header — the 4-color `3px` `.spectral-rule`.

2. **Hero (`§00 SPEC SHEET`, `#top`):**
   - Top monospace stamp strip `.spec-strip`:
     `SPEC: KWORKERD · API: kworkerd.io/v1alpha1 · PIN: workerd 2026-12-23 · GO: 1.26.12 · BENCH: 05f7b89 · STATUS: PRE-V0.1.0`
   - **Left column (`1.15fr`):**
     - `H1`: *Ship `cloudflare/workerd` to Kubernetes — zero bucket secrets in CI.*
     - Brief lead: two focused CRDs (`ClusterStore`, `Worker`), native `wrangler.json`, digest-pinned `FROM scratch` OCI, hardened defaults.
     - CTA row: `.btn-primary` (`45°` chamfer, `--dom-app`) → `Get Started (#quickstart)`, `.btn-secondary` → `6 Interactive Diagrams (#diagrams)`, `.btn-secondary` → `Business Value`.
     - Compact verification status strip (`envtest 1.28.3 & 1.35.0`, `80.8%`, `govulncheck=0`, `kind + Calico v3.33.1`; list of pending cloud gates).
   - **Right column (`0.95fr`) — Ownership Split-Plate *(instead of duplicating timings!)*:**
     - Compact engineering passport **"Ownership Boundary (Zero Schema Duplication)"** color-coded across the 4 domains:
       - **Your repository `[APP/JS]` (`--dom-app`):** `wrangler.json` (DO, KV, D1, R2, Queues, Workflows, Crons, Assets, Rate Limits) + `FROM scratch` OCI `@sha256:` (or 12 lines of `inline`).
       - **Operator `[K8S CTRL]` (`--dom-k8s`):** `Deployment` (`maxSurge: 1`), `Service :80→:8787`, `PDB`, `topologySpread`, central `--workerd-image`.
       - **Storage `[CAS STORE]` (`--dom-store`):** `ClusterStore` (`s3://` / `gs://`), prefix `<bucket>/<ns>/<name>/`, CAS probe, opt-in `Purge`.
       - **Perimeter `[SEC/ISO]` (`--dom-sec`):** `NetworkPolicy :7000`, `WORKERD_CLUSTER_KEY`, RAM `tmpfs /app`, bare-`<NAME>` Secrets Store, `RefCache` (0 values).
     - Bottom of the plate — single anchor link: `Measured local kind timings (3.05s – 15.23s) → §01`.

3. **`.expansion-joint`** *(comb-shaped expansion joint)*.

4. **`§01` — Measured Setup & Rollout Latency (`#benchmarks`) — THE ONLY place showing benchmark numbers:**
   - Grid `1fr 290px` (single column below `1040px`):
     - Left: **Load-Test Ledger** (bar table for `Step 9.3 Run 2 · 05f7b89`) — 5 rows (`T_INSTALL 3.05s / 3047.7 ms`, `T_STORE 1.40s / 1398.6 ms`, `T_INLINE_V1 14.92s / 14916.0 ms`, `T_INLINE_V2 14.10s / 14100.7 ms`, `T_OCI_V2 15.23s / 15232.9 ms`).
     - Each row displays: metric code, description, exact duration (`s` and `ms`, `tabular-nums`), and a **proportional CSS bar on the `0s — 16s` scale** crossing a shared vertical dashed line at **`minReadySeconds = 10s`** (`left: 62.5%`). Readers immediately see that `14.1–15.2s` is the honest HA window (`10s minReadySeconds + staging + 2 replicas`), not a slow operator!
     - Right (`.marginalia`): **Methodology Disclosure (`†1`)** — `kindest/node:v1.32.2`, `Calico v3.33.1`, `workerd 2026-12-23` (`sha256:157a3e0a...` / `amd64` `sha256:bcb59271...`), `busybox` poll `0.5s`, note excluding CI build and remote registry pull + link to `docs/business-value.md`.

5. **`.expansion-joint`**.

6. **`§02` — Architecture & Interactive Engineering Plates (`#diagrams`):**
   - **Flagship embedded interactive plate:** full **`FIG. 02` (`02-architecture-c4`)** embedded directly in `index.html` with live controls (`Play/Pause`, `Prev/Next`, `Scrubber`, `Step pills 00..06`, `Keyboard`, `Inspector bar`) and 100% readable static `Step 0`.
   - **4 architectural pillars (`.pillars-grid`, exposed `1px` grid):** exactly 4 cells with `3px` top colored edge across the 4 domains (`Native wrangler.json`, `Central Runtime Patching & Pure K8s Fit`, `CAS Object Storage Only`, `Hardened by Default`).
   - **Showcase of all 6 interactive plates (`.atlas-grid`, 3×2 desktop, 2×3 tablet, 1×6 mobile):**
     Cards `FIG. 01` .. `FIG. 06`, each showing the plate number, category tag (`BUSINESS` / `ARCHITECTURE` / `CORE`), domain chips, title, 1-line engineering/business question (from table §6.5), `STATIC + N STEPS` badge, and `Open Interactive Plate →` link to `./diagrams/01-business-value-flow.html` .. `./diagrams/06-security-cas-purge.html`.

7. **`§03` — Quickstart & Supply-Chain Verification (`#quickstart`):**
   - Strict bottom-underlined tabs (`01 Install` · `02 Inline Worker` · `03 OCI CI Workflow` · `04 Verify Release`), zero rounded pills.
   - `.code-listing` blocks on light `--code-bg` paper (Dark: `#0D0E0D`) with a `3px` domain spine, dedicated top header (filename + `[copy]` button, zero overlap with code text), and side/bottom marginalia explaining key flags (`--server-side`, `API_CIDR`, `no_bundle: true`, keyless `cosign`).

8. **`§04` — Raw Manifests vs. `kworkerd` & Honest Scope (`#comparison`):**
   - Ruled comparison ledger with a double line beneath the header, monospace glyphs `[—]` / `[+]` / `[!]`, and `1px` vertical dividers.
   - Immediately below — **`.honesty-plaque` (`HONEST SCOPE PLAQUE · V1ALPHA1`)** inside a double border with 3 candid items (`Always-on HA=2`, `Single trust domain + runtimeClassName`, `Pending external gates`).

9. **`§05` — Documentation Index (`#docs`):**
   - `1px` grid `3×2` (`DOC-01` .. `DOC-06` + links to `architecture.md` and `roadmap.md`) with clear document index, title, and 1-line annotation.

10. **`<footer class="footer">`:**
    - Engineering colophon: `kworkerd · SPEC-KMD · Zero CDN · Strict CSP · Printable A4`, quick links to `Repository`, `Diagrams Atlas (#diagrams)`, `Architecture`, `Roadmap`.

### Responsive Breakpoints and Accessibility (A11y)

- **Breakpoints:**
  - `≥ 1040px`: 2-column Hero, Benchmarks + `290px` right marginalia, 3-column Atlas/Docs, 4-column Pillars.
  - `680px – 1039px`: 1-column Hero/Benchmarks (marginalia moves below), 2-column Pillars / Atlas / Docs; `.diag-viewport` scrolls horizontally if needed (`min-width: 760px` on SVG with scroll indicator).
  - `< 680px`: 1 column, stamp header wraps into a compact `2×N` grid, `.diag-controls` collapses into 2 tidy rows (transport buttons + scrubber on top, horizontal step-pills strip below), buttons ≥ `38px` tall for comfortable touch targets.
- **Accessibility (WCAG 2.1 AA):**
  - Skip-link `<a class="skip-link" href="#main-content">Skip to content</a>` (visible on `:focus-visible`).
  - Explicit `:focus-visible { outline: 2px solid var(--focus-ring); outline-offset: 2px; }` on all links, buttons, tabs, scrubber, and `.diag-plate`.
  - Every SVG diagram includes `<title>`, `<desc>`, `aria-describedby`, and `role="img"`, and `.diag-inspector` carries `role="status" aria-live="polite"`.
  - No meaning is conveyed by color alone: it is always redundant with text (`[APP]`, `[✕ NO OCI PULL]`, `503 DRAIN`), hatching (`<pattern>`), and stroke style (solid / dashed / ISO dash-dot).
