// Browser selection capture for annotation authoring. Resolution is
// block-local: each block presentation's DOM root is interpreted against its
// own render plan (annotationPlan.ts), whose mapped text spans
// (data-infrapad-leaf-id) relate DOM text to marker-free surface positions,
// and whose source spans relate those to canonical source coordinates.
// Document-level orchestration combines the blocks a selection touches:
// completely enclosed blocks become whole-block targets; partially selected
// blocks are projected to source fragments and promoted to whole
// sources/members, atomic units, or canonical UTF-8 ranges. Text without
// provenance is never resolved from neighboring text or matching strings; it
// is reported as skipped.

import type { AnnotationSurface, BlockRenderPlan, MarkdownInterval, SurfacePlan, TextProvenance } from "./annotationPlan.js";
import { indexToUtf8Offset } from "./sourceMarkup.js";
import type { SourceSpan } from "./sourceMarkup.js";

/**
 * Target of an annotation action. `path` is record-rooted (empty for the
 * whole block); `range` restricts it to part of the source string.
 */
export interface AnnotationTarget {
  blockNumber: number;
  path: string;
  range?: { start: number; end: number; fingerprint: string };
}

/** A block presentation available for selection resolution. */
export interface BlockSelectionContext {
  blockNumber: number;
  /** DOM root of the block body. */
  root: HTMLElement;
  /** Render plan that produced the root's mapped text (none for specialized renderers). */
  plan?: BlockRenderPlan;
}

/** A browser selection resolved to annotation targets. */
export interface ResolvedSelection {
  targets: AnnotationTarget[];
  /** Some selected content could not be targeted and is not annotated. */
  skipped: boolean;
  /** Plans the targets were resolved against, by block number. */
  plans: Map<number, BlockRenderPlan | undefined>;
}

/** A DOM position resolved to its mapped text leaf. */
export interface DomTextPosition {
  leafId: string;
  surfaceId: string;
  /** UTF-16 offset in the leaf's rendered text. */
  rendered: number;
  /** Marker-free surface position of the character at (or ending at) `rendered`. */
  markdown: number;
}

/** Part of a mapped text leaf's rendered text selected in the DOM. */
export interface LeafSelection {
  leafId: string;
  /** Half-open UTF-16 range of the leaf's rendered text. */
  start: number;
  end: number;
}

/** What a selection covers inside one block's DOM root. */
export interface BlockRangeCapture {
  /** The selection encloses the whole block body. */
  enclosed: boolean;
  leaves: LeafSelection[];
  /** Mapped text leaves currently present in the DOM (not collapsed). */
  rendered: ReadonlySet<string>;
  /** Selected evidence text without provenance. */
  unmapped: boolean;
}

/**
 * Selected text of one source span. `ancestors` are the enclosing spans,
 * outermost first. Text fragments lie in a targetable source (a leaf or
 * atomic span) and carry canonical UTF-16 coordinates of the span's text;
 * decoration fragments are an outer span's own presentation text (e.g. a
 * member's author/timestamp), which is targetable only with the whole span.
 */
export interface SourceFragment {
  kind: "text" | "decoration";
  surfaceId: string;
  span: SourceSpan;
  ancestors: SourceSpan[];
  /** Selected marker-free interval of the surface. */
  plain: MarkdownInterval;
  /** Canonical interval (text fragments only). */
  start: number;
  end: number;
}

/** A block selection projected to source fragments, in surface order. */
export interface BlockProjection {
  fragments: SourceFragment[];
  /** Selected marker-free intervals, merged per surface. */
  selected: Map<string, MarkdownInterval[]>;
  /** Selected evidence without provenance or outside every source. */
  unsourced: boolean;
}

/** Targets promoted from a block projection. */
export interface PromotedSelection {
  targets: AnnotationTarget[];
  /** Selected content that no target covers. */
  skipped: boolean;
}

/**
 * Host-generated UI only, never evidence: annotation controls and labels,
 * card titles, field labels, and generated card links.
 */
const UI_ONLY_SELECTOR = ".infrapad-annotation-toggle, .infrapad-annotation-menu-trigger, .infrapad-annotation-label, [data-infrapad-ui-only]";
const LEAF_SELECTOR = "[data-infrapad-leaf-id]";

/**
 * Resolves a DOM range to targets in the blocks it touches, in document
 * order. Returns undefined when it touches no block content.
 */
export function resolveDocumentSelection(range: Range, contexts: BlockSelectionContext[]): ResolvedSelection | undefined {
  const result: ResolvedSelection = { targets: [], skipped: false, plans: new Map() };
  for (const context of contexts) {
    if (!context.root.isConnected || !range.intersectsNode(context.root)) continue;
    const capture = captureBlockRange(context.root, context.plan, range);
    if (!capture.enclosed && capture.leaves.length === 0 && !capture.unmapped) continue;
    result.plans.set(context.blockNumber, context.plan);
    if (capture.enclosed) {
      result.targets.push({ blockNumber: context.blockNumber, path: "" });
    } else if (!context.plan) {
      result.skipped = true;
    } else {
      const promoted = promoteBlockSelection(context.blockNumber, context.plan, capture, projectBlockSelection(context.plan, capture));
      result.targets.push(...promoted.targets);
      result.skipped ||= promoted.skipped;
    }
  }
  return result.plans.size > 0 ? result : undefined;
}

/** Resolves one DOM position inside a block root to its mapped text leaf. */
export function lookupDomPosition(root: Element, plan: BlockRenderPlan, node: Node, offset: number): DomTextPosition | undefined {
  if (node.nodeType !== Node.TEXT_NODE) return undefined;
  const leaf = mappedLeaf(root, plan, node as Text);
  if (!leaf) return undefined;
  const rendered = leaf.offset + offset;
  for (const m of leaf.provenance.mappings) {
    if (rendered < m.renderedStart || rendered > m.renderedEnd) continue;
    const markdown = isLiteral(m) ? m.markdownStart + rendered - m.renderedStart : rendered === m.renderedEnd ? m.markdownEnd : m.markdownStart;
    return { leafId: leaf.id, surfaceId: leaf.provenance.surfaceId, rendered, markdown };
  }
  return undefined;
}

/** Collects what `range` selects inside one block's DOM root. */
export function captureBlockRange(root: HTMLElement, plan: BlockRenderPlan | undefined, range: Range): BlockRangeCapture {
  const body = root.ownerDocument.createRange();
  body.selectNodeContents(root);
  const enclosed =
    range.compareBoundaryPoints(Range.START_TO_START, body) <= 0 && range.compareBoundaryPoints(Range.END_TO_END, body) >= 0;
  const rendered = new Set<string>();
  if (plan) {
    for (const span of root.querySelectorAll<HTMLElement>(LEAF_SELECTOR)) {
      const id = span.dataset.infrapadLeafId!;
      if (plan.textLeaves.get(id)?.text === span.textContent) rendered.add(id);
    }
  }
  const capture: BlockRangeCapture = { enclosed, leaves: [], rendered, unmapped: false };
  const walker = root.ownerDocument.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  for (let node = walker.nextNode() as Text | null; node; node = walker.nextNode() as Text | null) {
    if (!range.intersectsNode(node)) continue;
    const start = node === range.startContainer ? range.startOffset : 0;
    const end = node === range.endContainer ? range.endOffset : node.length;
    if (start >= end) continue;
    const leaf = plan && mappedLeaf(root, plan, node);
    if (leaf && rendered.has(leaf.id)) {
      capture.leaves.push({ leafId: leaf.id, start: leaf.offset + start, end: leaf.offset + end });
    } else if (/\S/.test(node.data.slice(start, end)) && !node.parentElement?.closest(UI_ONLY_SELECTOR)) {
      capture.unmapped = true;
    }
  }
  return capture;
}

/** Projects selected leaf text to marker-free surface intervals and source fragments. */
export function projectBlockSelection(plan: BlockRenderPlan, capture: BlockRangeCapture): BlockProjection {
  const projection: BlockProjection = { fragments: [], selected: new Map(), unsourced: capture.unmapped };
  const bySurface = new Map<string, MarkdownInterval[]>();
  for (const { leafId, start, end } of capture.leaves) {
    const leaf = plan.textLeaves.get(leafId);
    if (!leaf) continue;
    const intervals = bySurface.get(leaf.surfaceId) ?? [];
    intervals.push(...renderedToMarkdown(leaf, start, end));
    bySurface.set(leaf.surfaceId, intervals);
  }
  for (const [surfaceId, intervals] of bySurface) {
    const surface = plan.surfaces.get(surfaceId)!;
    const selected = mergeIntervals(intervals);
    projection.selected.set(surfaceId, selected);
    if (collectFragments(surface, surface.spans, [], selected, projection.fragments)) projection.unsourced = true;
  }
  return projection;
}

/**
 * Promotes a block's source fragments to targets: atomic units touched by
 * the selection and sources/members whose rendered evidence is completely
 * selected become whole targets; other text becomes canonical UTF-8 ranges
 * with the server-provided complete-source fingerprint. Within a source,
 * gaps consisting only of Markdown syntax are bridged; gaps containing
 * evidence (unselected, collapsed, or opaque) are not.
 */
export function promoteBlockSelection(
  blockNumber: number,
  plan: BlockRenderPlan,
  capture: BlockRangeCapture,
  projection: BlockProjection,
): PromotedSelection {
  const targets = new Map<string, AnnotationTarget>();
  const ranges = new Map<string, { surfaceId: string; span: SourceSpan; intervals: MarkdownInterval[] }>();
  const surfacePlans = surfacePlansById(plan);
  const promotedSpans = new Set<SourceSpan>();
  let skipped = projection.unsourced;
  const complete = (surfaceId: string, span: SourceSpan) =>
    completelySelected(plan, surfacePlans.get(surfaceId), capture.rendered, projection.selected.get(surfaceId) ?? [], surfaceId, span);
  for (const fragment of projection.fragments) {
    const chain = [...fragment.ancestors, fragment.span];
    const promoted = chain.find((span) =>
      promotedSpans.has(span) || span.atomic || complete(fragment.surfaceId, span));
    if (promoted) {
      promotedSpans.add(promoted);
      targets.set(promoted.path, { blockNumber, path: promoted.path });
    } else if (fragment.kind === "decoration") {
      skipped = true;
    } else {
      const key = `${fragment.surfaceId} ${fragment.span.start} ${fragment.span.path}`;
      const entry = ranges.get(key) ?? { surfaceId: fragment.surfaceId, span: fragment.span, intervals: [] };
      entry.intervals.push(fragment.plain);
      ranges.set(key, entry);
    }
  }
  for (const { surfaceId, span, intervals } of ranges.values()) {
    if (targets.has(span.path)) continue;
    const evidence = surfaceEvidence(plan, surfacePlans.get(surfaceId), surfaceId);
    for (const interval of bridgeSyntax(mergeIntervals(intervals), evidence)) {
      const { start, end } = codePointBounds(span.text, {
        start: plainToCanonical(span, interval.start),
        end: plainToCanonical(span, interval.end),
      });
      if (start >= end) continue;
      if (start === 0 && end === span.text.length) {
        targets.set(span.path, { blockNumber, path: span.path });
        break;
      }
      // The span's server-provided complete-source fingerprint, copied
      // unchanged from the same source occurrence as the range coordinates
      // and treated as opaque; the UI never hashes. Canonical-text markers
      // carry it by contract; a missing value is a server contract defect,
      // not an older-server mode, so it passes through (the wire format's
      // spelling of an absent value) for the backend's authoritative
      // fingerprint validation to reject, rather than being skipped,
      // substituted, or recomputed here.
      const range = {
        start: indexToUtf8Offset(span.text, start),
        end: indexToUtf8Offset(span.text, end),
        fingerprint: span.fingerprint ?? "",
      };
      targets.set(`${span.path}#${range.start}`, { blockNumber, path: span.path, range });
    }
  }
  return { targets: [...targets.values()], skipped };
}

// Records fragments of the innermost spans containing selected text. Returns
// true when selected non-whitespace text lies outside every span.
function collectFragments(
  surface: AnnotationSurface,
  spans: SourceSpan[],
  ancestors: SourceSpan[],
  selected: MarkdownInterval[],
  out: SourceFragment[],
): boolean {
  let rest = selected;
  for (const span of spans) {
    const inside = clip(selected, span.start, span.end);
    if (inside.length === 0) continue;
    rest = subtract(rest, span.start, span.end);
    if (span.children.length > 0 && !span.atomic) {
      if (collectFragments(surface, span.children, [...ancestors, span], inside, out)) {
        // The span's own text outside its children.
        for (const plain of visible(surface, subtractAll(inside, span.children))) {
          out.push({ kind: "decoration", surfaceId: surface.id, span, ancestors, plain, start: -1, end: -1 });
        }
      }
      continue;
    }
    for (const plain of inside) {
      out.push({
        kind: "text",
        surfaceId: surface.id,
        span,
        ancestors,
        plain,
        start: plainToCanonical(span, plain.start),
        end: plainToCanonical(span, plain.end),
      });
    }
  }
  return visible(surface, rest).length > 0;
}

// A source is completely selected when every mapped non-whitespace text
// position of its surface lying in the span is rendered and selected, and
// the span contains no content rendered without provenance.
function completelySelected(
  plan: BlockRenderPlan,
  surfacePlan: SurfacePlan | undefined,
  rendered: ReadonlySet<string>,
  selected: MarkdownInterval[],
  surfaceId: string,
  span: SourceSpan,
): boolean {
  const surface = plan.surfaces.get(surfaceId)!;
  if (!surfacePlan?.tokens) return false;
  if (surfacePlan.opaque.some((o) => o.start < span.end && span.start < o.end)) return false;
  let required = 0;
  for (const [id, leaf] of plan.textLeaves) {
    if (leaf.surfaceId !== surfaceId) continue;
    for (const m of leaf.mappings) {
      const start = Math.max(m.markdownStart, span.start);
      const end = Math.min(m.markdownEnd, span.end);
      if (start >= end) continue;
      const unselected = rendered.has(id) ? subtractAll([{ start, end }], selected) : [{ start, end }];
      if (unselected.some((i) => /\S/.test(surface.plain.slice(i.start, i.end)))) return false;
      required++;
    }
  }
  return required > 0;
}

function surfacePlansById(plan: BlockRenderPlan): Map<string, SurfacePlan> {
  const result = new Map<string, SurfacePlan>();
  for (const card of plan.cards ?? []) {
    for (const surfacePlan of [card.markdown, ...card.fields]) result.set(surfacePlan.surfaceId, surfacePlan);
  }
  return result;
}

/** Intervals of a surface holding evidence: mapped leaf text (rendered or not) and opaque content. */
function surfaceEvidence(plan: BlockRenderPlan, surfacePlan: SurfacePlan | undefined, surfaceId: string): MarkdownInterval[] {
  const evidence: MarkdownInterval[] = [...(surfacePlan?.opaque ?? [])];
  for (const leaf of plan.textLeaves.values()) {
    if (leaf.surfaceId !== surfaceId) continue;
    for (const m of leaf.mappings) evidence.push({ start: m.markdownStart, end: m.markdownEnd });
  }
  return mergeIntervals(evidence);
}

/** Joins consecutive intervals separated only by non-evidence (Markdown syntax). */
function bridgeSyntax(selected: MarkdownInterval[], evidence: MarkdownInterval[]): MarkdownInterval[] {
  const out: MarkdownInterval[] = [];
  for (const interval of selected) {
    const last = out[out.length - 1];
    if (last && !evidence.some((e) => e.start < interval.start && last.end < e.end)) {
      last.end = interval.end;
    } else {
      out.push({ ...interval });
    }
  }
  return out;
}

// Maps a rendered range of a leaf to marker-free intervals; indivisible
// mappings (entities, escapes, CRLF) map to their complete spelling.
function renderedToMarkdown(leaf: TextProvenance, start: number, end: number): MarkdownInterval[] {
  const out: MarkdownInterval[] = [];
  for (const m of leaf.mappings) {
    if (m.renderedEnd <= start || m.renderedStart >= end) continue;
    if (!isLiteral(m)) {
      out.push({ start: m.markdownStart, end: m.markdownEnd });
      continue;
    }
    out.push({
      start: m.markdownStart + Math.max(start, m.renderedStart) - m.renderedStart,
      end: m.markdownStart + Math.min(end, m.renderedEnd) - m.renderedStart,
    });
  }
  return out;
}

function mappedLeaf(root: Element, plan: BlockRenderPlan, node: Text) {
  const span = node.parentElement;
  if (!span?.matches(LEAF_SELECTOR) || !root.contains(span)) return undefined;
  const id = span.dataset.infrapadLeafId!;
  const provenance = plan.textLeaves.get(id);
  if (!provenance || provenance.text !== span.textContent) return undefined;
  let offset = 0;
  for (let sibling = node.previousSibling; sibling; sibling = sibling.previousSibling) offset += sibling.textContent?.length ?? 0;
  return { id, provenance, offset };
}

// Canonical index of a marker-free position inside the span; positions in
// removed list indentation map to the next canonical character.
function plainToCanonical(span: SourceSpan, position: number): number {
  const offset = position - span.start;
  const index = span.canonicalOffsets.findIndex((o) => o >= offset);
  return index < 0 ? span.text.length : index;
}

/** Widens a UTF-16 interval so it does not split surrogate pairs. */
function codePointBounds(text: string, { start, end }: MarkdownInterval): MarkdownInterval {
  const low = (i: number) => i > 0 && i < text.length && /[\uDC00-\uDFFF]/.test(text[i]) && /[\uD800-\uDBFF]/.test(text[i - 1]);
  return { start: low(start) ? start - 1 : start, end: low(end) ? end + 1 : end };
}

function isLiteral(m: { renderedStart: number; renderedEnd: number; markdownStart: number; markdownEnd: number }): boolean {
  return m.renderedEnd - m.renderedStart === m.markdownEnd - m.markdownStart;
}

function mergeIntervals(intervals: MarkdownInterval[]): MarkdownInterval[] {
  const sorted = intervals.filter((i) => i.start < i.end).sort((a, b) => a.start - b.start);
  const out: MarkdownInterval[] = [];
  for (const interval of sorted) {
    const last = out[out.length - 1];
    if (last && interval.start <= last.end) last.end = Math.max(last.end, interval.end);
    else out.push({ ...interval });
  }
  return out;
}

function clip(intervals: MarkdownInterval[], start: number, end: number): MarkdownInterval[] {
  return intervals
    .map((i) => ({ start: Math.max(i.start, start), end: Math.min(i.end, end) }))
    .filter((i) => i.start < i.end);
}

function subtract(intervals: MarkdownInterval[], start: number, end: number): MarkdownInterval[] {
  return intervals.flatMap((i) => [
    { start: i.start, end: Math.min(i.end, start) },
    { start: Math.max(i.start, end), end: i.end },
  ]).filter((i) => i.start < i.end);
}

function subtractAll(intervals: MarkdownInterval[], removed: MarkdownInterval[]): MarkdownInterval[] {
  return removed.reduce((rest, r) => subtract(rest, r.start, r.end), intervals);
}

/** Intervals containing non-whitespace text of the surface. */
function visible(surface: AnnotationSurface, intervals: MarkdownInterval[]): MarkdownInterval[] {
  return intervals.filter((i) => /\S/.test(surface.plain.slice(i.start, i.end)));
}
