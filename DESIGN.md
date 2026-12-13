---
name: CraftedSignal Query converter
description: A restrained local query conversion workspace.
colors:
  canvas: "#070b12"
  text: "#e4eaf5"
  muted: "#a0aec3"
  line: "#253044"
  accent: "#7ed0c0"
  blue: "#77b7f0"
  panel: "#0e1421"
  output-panel: "#101827"
  output-text: "#a9dfd3"
  warning: "#efd195"
  error: "#ffb5ad"
typography:
  headline:
    fontFamily: "Space Grotesk, Inter, sans-serif"
    fontSize: "34px"
    fontWeight: 600
    lineHeight: 1.2
    letterSpacing: "-1.1px"
  body:
    fontFamily: "Inter, system-ui, sans-serif"
    fontSize: "14px"
    fontWeight: 400
  label:
    fontFamily: "Inter, system-ui, sans-serif"
    fontSize: "12px"
    fontWeight: 400
  query:
    fontFamily: "ui-monospace, SFMono-Regular, Consolas, Liberation Mono, monospace"
    fontSize: "13px"
    lineHeight: 1.85
rounded:
  control: "5px"
  compact-surface: "8px"
spacing:
  small: "8px"
  medium: "16px"
  large: "20px"
  editor-inline: "22px"
  section: "24px"
components:
  button-copy:
    backgroundColor: "#1a293b"
    textColor: "#dfebf7"
    rounded: "{rounded.control}"
    padding: "8px 11px"
  button-copy-hover:
    backgroundColor: "#243a4b"
  button-text:
    backgroundColor: "transparent"
    textColor: "#aabed5"
    padding: "8px 0"
  button-text-hover:
    textColor: "{colors.accent}"
  button-primary:
    backgroundColor: "{colors.accent}"
    textColor: "#082223"
    rounded: "{rounded.control}"
    padding: "10px 16px"
  button-primary-hover:
    backgroundColor: "#a0e3d5"
  language-select:
    backgroundColor: "transparent"
    textColor: "{colors.text}"
    rounded: "{rounded.control}"
    padding: "8px 26px 8px 10px"
  query-editor:
    backgroundColor: "transparent"
    textColor: "{colors.text}"
    typography: "{typography.query}"
    padding: "24px 22px"
  query-output:
    textColor: "{colors.output-text}"
---

# Design System: CraftedSignal Query converter

## Overview

**Creative North Star: "CraftedSignal’s restrained tool workspace"**

CraftedSignal’s restrained tool identity uses a dark navy canvas, finely divided editor surfaces, and blue and mint brand details. Space Grotesk supplies compact headings and the wordmark; Inter keeps the surrounding interface quiet and readable.

The shipped converter makes the editable source and readonly result the dominant visual material. Status remains textual, with color reinforcing meaning. Native controls, visible keyboard focus, and diagnostics beside the working area support deliberate technical work.

**Key Characteristics:**
- Flat tonal surfaces with hairline divisions.
- Compact brand typography around readable monospaced queries.
- Color reinforces explicit labels and interaction states.

Source authority: `src/style.css` owns the implemented visual values; `index.html` owns the component structure; `src/main.ts` owns visible state changes. The inherited world and minimal composition are recorded in `.impeccable/direction.md`; no approved image comp exists. Production Chromium evidence is in `.impeccable/review/desktop.png`, `mobile.png`, `unsupported.png`, and `incomplete.png`. The reporting panel has functional consent/preview browser coverage but has not received screenshot review: production reporting remains disabled pending the paid edge configuration. This document records its source-defined treatment without implying visual approval.

## Colors

Dark navy neutrals carry the working area; pale blue marks brand identity and mint marks useful interaction and output.

### Primary
- **Mint accent:** wordmark punctuation, local-processing indicator, focus rings, successful status, and the explicit report-send action (`--accent`).

### Secondary
- **Pale blue:** the opening wordmark segment and working status (`--blue`).

### Neutral
- **Near-black navy:** page canvas (`:root` background).
- **Editor navy:** source workspace (`--panel`); the output uses a subtly lighter navy.
- **Cool white:** main interface and source-query text (`:root` color).
- **Blue-gray:** secondary explanations (`--muted`) and structural hairlines (`--line`).
- **Pale mint output:** readonly translated text.

Warning amber and error salmon distinguish labeled diagnostic states. Incomplete uses a subdued lavender; working uses blue. These colors describe states, not decorative categories.

**The Text First Rule.** Every diagnostic and translation state has a visible textual label; color reinforces that label.

## Typography

**Display Font:** Space Grotesk, with Inter and sans-serif fallbacks; local weight (600).
**Body Font:** Inter, with system-ui and sans-serif fallbacks; local weights (400, 600).
**Label/Mono Font:** the native monospaced stack recorded in `typography.query` and `--mono`.

**Character:** Compact geometric headings carry the company identity. Plain interface copy and generous query leading keep dense technical content legible.

### Hierarchy
- **Headline:** the frontmatter headline role is the desktop page title. At the mobile breakpoint it becomes (29px) with tracking (-0.8px).
- **Title:** report section heading uses Space Grotesk (19px, 600, line-height 1.4), reduced to (17px) on mobile. This is source-evidenced, not screenshot-approved.
- **Body:** base interface text uses the body role; introductory copy has line-height (1.6).
- **Label:** controls and explanations principally use the label role. Selector text is semibold (13px), reduced to (12px) at the intermediate breakpoint.
- **Query:** desktop editor text uses the query role. At (900px) and below its size becomes (12px); mobile leading becomes (1.8).
- **Support:** metadata uses (10–11px); diagnostics use (12px) with line-height (1.7). Privacy prose is constrained to (80ch).

**The Query Voice Rule.** Use the monospaced stack for query content and exact-query previews; retain Inter for controls and explanations.

## Layout

The header and main area share a centered maximum width (1440px), with desktop inline padding (48px). The footer aligns to that content inset. The introduction separates title/copy from a compact local-processing indicator. Main desktop padding begins at (50px) above the introduction; very wide screens (1600px and up) increase it to (64px).

The workspace uses two equal grid columns, each permitted to shrink with `min-width: 0`. Its toolbar is (70px) tall. Editors share generous vertical area using `clamp(350px,43vh,520px)` and support vertical resizing. Bottom metadata rows and the central divider maintain alignment. Repeated spacing concentrates around the frontmatter scale; it is an observed vocabulary, not a mandatory arithmetic grid.

At (900px) and below, page gutters become (28px), editor inline padding becomes (16px), and controls tighten. At (650px) and below, gutters become (20px), source stacks above output, the internal divider becomes horizontal, toolbars become (63px), and editors use height (230px) with minimum height (190px). Diagnostics wrap into block rows, report actions stack, and the footer becomes a column. The body minimum width is (320px).

**The Shared Frame Rule.** Keep the paired editors inside one continuous bordered workspace with an internal divider.

## Elevation & Depth

The shipped interface has no box shadows. Depth comes from the canvas/editor/output tonal differences and thin borders. The report area is an inline bordered surface below the editors, with a darker inset preview; it is not an overlay. Focus outlines express interaction, not elevation.

## Shapes

Controls and query previews share the compact control radius. Larger inline surfaces use gently rounded corners: the main workspace is (10px) on desktop and adopts the compact-surface radius on mobile; the report container uses that compact-surface radius. Editors themselves have square corners inside the clipped shared frame. Hairline borders (1px) organize surfaces. The small local-processing dot is circular.

## Components

### Buttons

Compact, explicit actions use normal sentence case. Copy has a blue-gray fill, border, and inline SVG icon; text actions remain transparent. The report-send button uses mint fill and dark text. Hover changes color, fill, or border without movement. Disabled buttons use opacity (.46) and the default cursor. Color and border transitions take (.16s ease); reduced-motion disables transitions.

Keyboard focus uses a mint outline (2px), offset (5px). Button variants and padding are recorded in frontmatter; complete state snippets live in `.impeccable/design.json`.

### Inputs / Fields

Native language selectors use a dark color scheme, transparent fill, thin blue-gray border, and semibold text. Query editors are borderless within the framed workspace, with ample padding and a mint caret. Their keyboard focus uses an inset outline (1px, `#4e8299`), offset (-2px). The translated query is readonly and pale mint. Copy becomes available only for the current safe output; editing clears stale output.

### Cards / Containers

The shared editor frame is the primary container, with hairline internal divisions and tonal output separation. The inline reporting container has its own muted border, inset exact-query preview, checkbox consent, and explicit send action. Reporting configuration determines availability; eligible results show a visible explanation when reporting is unconfigured.

### Navigation

The topbar pairs the blue/white/mint wordmark with a muted source-code link and stroke SVG arrow. The footer repeats the wordmark at a smaller size with one company link. Hover brightens links; focus remains visible. Mobile preserves both topbar anchors and stacks footer content.

### Diagnostics and status

A small text status occupies the output metadata row; despite the source class name, it has no filled pill shape. Diagnostics appear beneath the shared frame with explicit Warning, Error, or Note labels and wrapping prose. The diagnostics region announces changes politely. Target-specific warnings explain the current translation’s limits. Query content and diagnostics are inserted as text.

### Reporting preview

Opening an eligible report reveals an inline snapshot and moves focus to its heading. Changing the query or languages closes it. Send requires affirmative consent; cancel restores focus to Report issue. The panel’s source-defined styling is documented above, while its full visual appearance remains unreviewed.

## Do's and Don'ts

### Do:
- **Do** preserve the inherited CraftedSignal wordmark, Space Grotesk headings, and Inter interface text.
- **Do** keep keyboard focus visible, including the inset editor outline.
- **Do** put precise diagnostics below the editor frame and allow their text to wrap.
- **Do** stack source above output at the mobile breakpoint and retain their individual toolbars.

### Don't:
- **Don't** use status color as the only explanation of a result.
- **Don't** replace exact-query text with rendered HTML.
- **Don't** promote the reporting panel’s source-defined appearance into a claim of screenshot approval.
