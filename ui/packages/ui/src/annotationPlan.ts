// Block-local annotation render plan. Reads stored record/member annotations,
// extracts presentation source mappings, resolves annotations to occurrences
// in the marker-free card text, and plans marked tokens in which annotation
// fragments and mapped text leaves are explicit custom tokens. The plan is
// built once per block presentation; annotationRendering.ts turns it into
// HTML for the current reveal state. Every mapped text leaf has a record in
// the plan's provenance table, keyed by the leaf ID its rendered span
// carries, relating the leaf's DOM text to positions in its surface.
// Assumes stored annotations have been validated by the backend.

import type { Token, Tokens } from "marked";

import type { AnnotationSegmentRef, InfrapadAnnotation, InfrapadBlock, InfrapadBlockRecord, InfrapadCard } from "./api.js";
import { leafExtent, mapMarkdownPositions, MarkdownMappingError, plainTextLeaf } from "./markdownPositions.js";
import type { MarkdownExtent, MarkdownInterval, MarkdownLeaf, TextMapping } from "./markdownPositions.js";
import {
  canonicalToPlain,
  flattenSourceSpans,
  parseSourceMarkup,
  SourceMarkupError,
  utf8OffsetToIndex,
} from "./sourceMarkup.js";
import type { SourceSpan } from "./sourceMarkup.js";

export type { MarkdownInterval, TextMapping } from "./markdownPositions.js";

/** Whole-block effect, applied around any block renderer. */
export interface BlockAnnotationEffect {
  annotationId: string;
  action: InfrapadAnnotation["action"];
}

/** Source annotation carried by an envelope, with its record-rooted path. */
export interface SourceAnnotation {
  annotation: InfrapadAnnotation;
  path: string;
  /** Carrying member ("" for the record envelope). */
  memberKey: string;
}

/** Annotations read from a record's envelopes, before applying mappings. */
export interface RecordAnnotations {
  block?: BlockAnnotationEffect;
  sources: SourceAnnotation[];
  /** A stored annotation has a shape that cannot be rendered. */
  failed: boolean;
}

/**
 * A card's Markdown or plain-text field value. Positions in the surface are
 * UTF-16 offsets into its marker-free text; its source spans relate them to
 * canonical source strings (and their UTF-8 coordinates).
 */
export interface AnnotationSurface {
  /** Unique within the block, e.g. `c0.markdown` or `c0.f1`. */
  id: string;
  /** Plain-text field values bypass Markdown interpretation. */
  format: "markdown" | "text";
  /** Marker-free text. */
  plain: string;
  /** Top-level source spans (nested spans are their children). */
  spans: SourceSpan[];
}

/** Local rendering occurrence of an annotation, possibly a run of whole-member segments. */
export interface AnnotationOccurrence {
  /** Occurrence-local reveal key, unique within the block. */
  id: string;
  /** Logical annotation ID (shared by segments of one annotation). */
  annotationId: string;
  action: InfrapadAnnotation["action"];
  /** Whole member/source (`unit`) or a partial text range (`text`). */
  kind: "unit" | "text";
  surfaceId: string;
  /** Half-open marker-free UTF-16 range within the surface. */
  start: number;
  end: number;
  /** Reveal-control label while hidden. */
  label: string;
  /** Consecutive whole members combined into this local hidden occurrence. */
  itemCount?: number;
  /**
   * Exact stored segments this occurrence renders: one, or every member of
   * a combined hidden run. In-memory references for removal, never a new
   * stored or transport representation.
   */
  segments: AnnotationSegmentRef[];
}

/**
 * Provenance of one rendered text leaf: its DOM text and which positions of
 * its surface's marker-free text produce it (see TextMapping). Text without
 * source backing (controls, labels, unsupported HTML) has no record.
 */
export interface TextProvenance {
  surfaceId: string;
  /** Decoded text expected in the DOM. */
  text: string;
  mappings: TextMapping[];
}

/** Planned rendering of one surface. */
export interface SurfacePlan {
  surfaceId: string;
  /**
   * Planned marked tokens: block tokens for Markdown, inline tokens for
   * plain text. Absent when the Markdown has no annotations and could not
   * be mapped; it is then rendered without provenance.
   */
  tokens?: Token[];
  /**
   * Marker-free intervals rendered without provenance (raw HTML with text,
   * images); a selection never completely covers a source containing them.
   */
  opaque: MarkdownInterval[];
}

export interface CardPlan {
  card: InfrapadCard;
  markdown: SurfacePlan;
  fields: SurfacePlan[];
}

export interface BlockRenderPlan {
  block?: BlockAnnotationEffect;
  /** Present when the presentation can be rendered with its mappings. */
  cards?: CardPlan[];
  surfaces: Map<string, AnnotationSurface>;
  occurrences: Map<string, AnnotationOccurrence>;
  /** Provenance of every mapped text leaf, by leaf ID (local to this plan). */
  textLeaves: Map<string, TextProvenance>;
  /** Some annotations could not be displayed. */
  failed: boolean;
}

/**
 * Wraps ordinary structure or mapped text affected by one occurrence: a
 * whole-unit wrapper around block or inline tokens, or a partial-text run.
 */
export interface AnnotationFragmentToken {
  type: "infrapadAnnotation";
  raw: string;
  occurrenceId: string;
  shape: "block" | "inline" | "text";
  /**
   * marked's paragraph context for block children: false inside tight
   * list items, whose text renders without paragraphs.
   */
  top: boolean;
  /** Carries the occurrence's label or reveal control. */
  control: boolean;
  tokens: Token[];
}

/**
 * A run of list items hidden by one local occurrence. marked's list-item
 * adapter renders just the first item when collapsed, all originals when
 * revealed. This avoids empty bullets without changing the revealed list.
 */
export interface HiddenListItemRun extends Tokens.ListItem {
  hiddenRun: { occurrenceId: string; items: Tokens.ListItem[] };
}

/** A mapped text leaf, rendered as a host span carrying its leaf ID. */
export interface MappedTextToken {
  type: "infrapadText";
  raw: string;
  leafId: string;
}

/** Fenced/indented code whose contents are planned tokens. */
export interface MappedCodeToken {
  type: "infrapadCode";
  raw: string;
  lang: string;
  /** marked ends code with a newline that the source text lacks. */
  appendNewline: boolean;
  tokens: Token[];
}

/** Code span whose contents are planned tokens. */
export interface MappedCodespanToken {
  type: "infrapadCodespan";
  raw: string;
  tokens: Token[];
}

/**
 * Reads the whole-block effect and record-rooted source annotations from a
 * record's envelopes: standalone records carry both; collections carry
 * whole-block annotations, their members carry member/source annotations.
 */
export function recordAnnotations(record: InfrapadBlockRecord | undefined): RecordAnnotations {
  const result: RecordAnnotations = { sources: [], failed: false };
  for (const annotation of record?.annotations ?? []) {
    if (!annotation.path) {
      result.block ??= { annotationId: annotation.id, action: annotation.action };
    } else if (record?.items) {
      result.failed = true;
    } else {
      result.sources.push({ annotation, path: annotation.path, memberKey: "" });
    }
  }
  for (const item of record?.items ?? []) {
    for (const annotation of item.annotations ?? []) {
      result.sources.push({ annotation, path: `/items/@${item.key}${annotation.path ?? ""}`, memberKey: item.key });
    }
  }
  return result;
}

/**
 * Plans the block's presentation cards with their annotations. The
 * whole-block effect is reported separately, independent of mappings.
 * Annotations that cannot be rendered safely leave the plan without cards.
 */
export function planBlockAnnotations(block: Pick<InfrapadBlock, "blockNumber" | "record" | "presentation">): BlockRenderPlan {
  const { block: effect, sources, failed } = recordAnnotations(block.record);
  const plan: BlockRenderPlan = {
    block: effect,
    surfaces: new Map(),
    occurrences: new Map(),
    textLeaves: new Map(),
    failed,
  };
  const unrenderable = (): BlockRenderPlan => ({
    block: effect,
    surfaces: new Map(),
    occurrences: new Map(),
    textLeaves: new Map(),
    failed: true,
  });
  const addSurface = (id: string, format: AnnotationSurface["format"], markup: string) => {
    const { spans, plain } = parseSourceMarkup(markup);
    plan.surfaces.set(id, { id, format, plain, spans });
    return id;
  };
  let cards: Array<{ card: InfrapadCard; markdown: string; fields: string[] }>;
  try {
    cards = (block.presentation?.cards ?? []).map((card, c) => ({
      card,
      markdown: addSurface(`c${c}.markdown`, "markdown", card.markdown ?? ""),
      fields: (card.fields ?? []).map((field, f) => addSurface(`c${c}.f${f}`, "text", field.value)),
    }));
  } catch (err) {
    if (!(err instanceof SourceMarkupError)) throw err;
    // Without annotations this is the plain-Markdown fallback.
    return { ...unrenderable(), failed: failed || sources.length > 0 };
  }
  if (sources.length > 0 && (cards.length === 0 || !resolveOccurrences(plan, block.blockNumber, sources))) return unrenderable();
  try {
    plan.cards = cards.map(({ card, markdown, fields }) => ({
      card,
      markdown: planSurface(plan, markdown),
      fields: fields.map((field) => planSurface(plan, field)),
    }));
  } catch (err) {
    if (!(err instanceof MarkdownMappingError)) throw err;
    return unrenderable();
  }
  return plan;
}

// Applies every source annotation to all spans mapping its exact path;
// returns false if any cannot be rendered.
function resolveOccurrences(plan: BlockRenderPlan, blockNumber: number, sources: SourceAnnotation[]): boolean {
  const hiddenMembers: AnnotationOccurrence[] = [];
  for (const [n, { annotation, path, memberKey }] of sources.entries()) {
    const segment: AnnotationSegmentRef = { blockNumber, memberKey, annotation };
    let matches = 0;
    for (const surface of plan.surfaces.values()) {
      for (const span of flattenSourceSpans(surface.spans)) {
        if (span.path !== path) continue;
        const range = occurrenceRange(span, annotation);
        if (!range) return false;
        const id = `a${n}.${matches++}`;
        const occurrence: AnnotationOccurrence = {
          id,
          annotationId: annotation.id,
          action: annotation.action,
          kind: annotation.range ? "text" : "unit",
          surfaceId: surface.id,
          label: annotation.range ? "Hidden text" : MEMBER_PATH.test(path) ? "Hidden item" : "Hidden content",
          segments: [segment],
          ...range,
        };
        plan.occurrences.set(id, occurrence);
        if (annotation.action === "hide" && !annotation.range && MEMBER_PATH.test(path)) hiddenMembers.push(occurrence);
      }
    }
    if (matches === 0) return false;
  }
  combineHiddenMembers(plan, hiddenMembers);
  return true;
}

// Combine only adjacent whole members of the same logical hide annotation.
// Source spans and stored segments remain separate; reveal is local to this
// contiguous run, not every segment sharing the logical ID.
function combineHiddenMembers(plan: BlockRenderPlan, hiddenMembers: AnnotationOccurrence[]): void {
  for (const surface of plan.surfaces.values()) {
    const members = hiddenMembers
      .filter((o) => o.surfaceId === surface.id)
      .sort((a, b) => a.start - b.start);
    let run: AnnotationOccurrence | undefined;
    for (const member of members) {
      if (run && run.annotationId === member.annotationId && run.end <= member.start &&
          surface.plain.slice(run.end, member.start).trim() === "") {
        run.end = member.end;
        run.itemCount = (run.itemCount ?? 1) + 1;
        run.label = `Hidden items (${run.itemCount})`;
        run.segments = [...run.segments, ...member.segments];
        plan.occurrences.delete(member.id);
      } else {
        run = member;
      }
    }
  }
}

const MEMBER_PATH = /^\/items\/@[^/]+$/;

function occurrenceRange(span: SourceSpan, annotation: InfrapadAnnotation): { start: number; end: number } | undefined {
  if (!annotation.range) return { start: span.start, end: span.end };
  if (span.atomic) return undefined;
  const start = utf8OffsetToIndex(span.text, annotation.range.start);
  const end = utf8OffsetToIndex(span.text, annotation.range.end);
  if (start === undefined || end === undefined || start >= end) return undefined;
  return { start: canonicalToPlain(span, start), end: canonicalToPlain(span, end - 1) + 1 };
}

// Throws MarkdownMappingError only when an annotated surface cannot be mapped.
function planSurface(plan: BlockRenderPlan, surfaceId: string): SurfacePlan {
  const surface = plan.surfaces.get(surfaceId)!;
  const occurrences = [...plan.occurrences.values()].filter((o) => o.surfaceId === surfaceId);
  if (surface.format === "text") {
    // One literal leaf; no Markdown lexing.
    const token: Tokens.Text = { type: "text", raw: surface.plain, text: surface.plain };
    const leaf = plainTextLeaf(surface.plain);
    const planner = new SurfacePlanner(plan, surface, occurrences, new WeakMap([[token, leaf]]), new WeakMap([[token, leafExtent(leaf)]]));
    return { surfaceId, tokens: planner.inlineContext([token]), opaque: [] };
  }
  let mapping;
  try {
    mapping = mapMarkdownPositions(surface.plain);
  } catch (err) {
    if (err instanceof MarkdownMappingError && occurrences.length === 0) {
      return { surfaceId, opaque: [{ start: 0, end: surface.plain.length }] };
    }
    throw err;
  }
  const planner = new SurfacePlanner(plan, surface, occurrences, mapping.leaves, mapping.extents);
  return { surfaceId, tokens: planner.blocks(mapping.tokens, true), opaque: mapping.opaque };
}

/**
 * Plans one surface's token tree in rendering order. Runs of tokens wholly
 * covered by a whole-unit occurrence get one wrapper; leaf text is split
 * into mapped leaves by the remaining occurrences intersecting it.
 */
class SurfacePlanner {
  /** Occurrences applied by an enclosing wrapper. */
  private handled = new Set<string>();
  /** Unit occurrences already wrapped once (later wrappers omit controls). */
  private wrapped = new Set<string>();
  /** Partial-text controls claimed per occurrence and inline context. */
  private controls = new Set<string>();
  /** Current inline context (paragraph, heading, cell, code block, field). */
  private context = 0;

  constructor(
    private plan: BlockRenderPlan,
    private surface: AnnotationSurface,
    private occurrences: AnnotationOccurrence[],
    private leaves: WeakMap<Token, MarkdownLeaf>,
    private extents: WeakMap<Token, MarkdownExtent>,
  ) {}

  blocks(tokens: Token[], top: boolean): Token[] {
    return this.group(tokens, "block", top, (run) => this.blocks(run, top), (token) => [this.block(token)]);
  }

  /** Inline tokens starting a new control context. */
  inlineContext(tokens: Token[]): Token[] {
    this.context++;
    return this.inlines(tokens);
  }

  private inlines(tokens: Token[]): Token[] {
    return this.group(tokens, "inline", false, (run) => this.inlines(run), (token) => this.inline(token));
  }

  private block(token: Token): Token {
    switch (token.type) {
      case "paragraph":
      case "heading": {
        const t = token as Tokens.Paragraph | Tokens.Heading;
        return { ...t, tokens: this.inlineContext(t.tokens) };
      }
      case "text": {
        const t = token as Tokens.Text;
        return { ...t, tokens: this.inlineContext(t.tokens ?? [t]) };
      }
      case "code": {
        const t = token as Tokens.Code;
        // Code does not pass through inline rendering: its own context.
        this.context++;
        const code: MappedCodeToken = {
          type: "infrapadCode",
          raw: t.raw,
          lang: t.lang ?? "",
          appendNewline: !t.text.endsWith("\n"),
          tokens: this.leafTokens(this.leaves.get(t)!),
        };
        return code;
      }
      case "blockquote": {
        const t = token as Tokens.Blockquote;
        return { ...t, tokens: this.blocks(t.tokens, true) };
      }
      case "list": {
        const t = token as Tokens.List;
        return { ...t, items: this.listItems(t.items) };
      }
      case "table": {
        const t = token as Tokens.Table;
        const cell = (c: Tokens.TableCell) => ({ ...c, tokens: this.inlineContext(c.tokens) });
        const header = t.header.map(cell);
        return { ...t, header, rows: t.rows.map((row) => row.map(cell)) };
      }
      default:
        return token;
    }
  }

  private listItems(items: Tokens.ListItem[]): Tokens.ListItem[] {
    const result: Tokens.ListItem[] = [];
    for (let i = 0; i < items.length;) {
      const extent = this.extents.get(items[i]);
      const occurrence = extent && extent.min >= 0 ? this.outermostUnit(extent) : undefined;
      let j = i + 1;
      if (occurrence?.itemCount) {
        while (j < items.length) {
          const next = this.extents.get(items[j]);
          if (!next || next.min < 0 || this.outermostUnit(next) !== occurrence) break;
          j++;
        }
      }
      const planned = items.slice(i, j).map((item) => ({ ...item, tokens: this.blocks(item.tokens, item.loose) }));
      if (planned.length > 1 && occurrence) {
        const run: HiddenListItemRun = {
          ...planned[0],
          hiddenRun: { occurrenceId: occurrence.id, items: planned },
        };
        result.push(run);
      } else {
        result.push(...planned);
      }
      i = j;
    }
    return result;
  }

  private inline(token: Token): Token[] {
    switch (token.type) {
      case "text":
      case "escape":
        return this.leafTokens(this.leaves.get(token)!);
      case "codespan": {
        const codespan: MappedCodespanToken = {
          type: "infrapadCodespan",
          raw: token.raw,
          tokens: this.leafTokens(this.leaves.get(token)!),
        };
        return [codespan];
      }
      case "strong":
      case "em":
      case "del":
      case "link":
        return [{ ...token, tokens: this.inlines(token.tokens ?? []) } as Token];
      default:
        return [token];
    }
  }

  /**
   * Plans runs of tokens wholly covered by a unit occurrence as one
   * fragment; tokens without mapped text join a fragment they lie inside.
   */
  private group(
    tokens: Token[],
    shape: "block" | "inline",
    top: boolean,
    nested: (run: Token[]) => Token[],
    plain: (token: Token) => Token[],
  ): Token[] {
    const NEUTRAL = null;
    const covering = tokens.map((token) => {
      const extent = this.extents.get(token);
      return !extent || extent.min < 0 ? NEUTRAL : this.outermostUnit(extent);
    });
    const chosen = covering.map((occurrence, i) => {
      if (occurrence !== NEUTRAL) return occurrence;
      const prev = covering.slice(0, i).reverse().find((c) => c !== NEUTRAL);
      const next = covering.slice(i + 1).find((c) => c !== NEUTRAL);
      return prev && prev === next ? prev : undefined;
    });
    const out: Token[] = [];
    for (let i = 0; i < tokens.length;) {
      let j = i + 1;
      while (j < tokens.length && chosen[j] === chosen[i]) j++;
      const run = tokens.slice(i, j);
      const occurrence = chosen[i];
      if (occurrence) {
        const control = !this.wrapped.has(occurrence.id);
        this.wrapped.add(occurrence.id);
        out.push(this.fragment(occurrence, shape, top, control, () => nested(run)));
      } else {
        out.push(...run.flatMap(plain));
      }
      i = j;
    }
    return out;
  }

  /** The largest unapplied whole-unit occurrence covering all mapped text. */
  private outermostUnit(extent: MarkdownExtent): AnnotationOccurrence | undefined {
    let best: AnnotationOccurrence | undefined;
    for (const o of this.occurrences) {
      if (o.kind !== "unit" || this.handled.has(o.id)) continue;
      if (o.start <= extent.min && extent.max < o.end && (!best || o.end - o.start > best.end - best.start)) best = o;
    }
    return best;
  }

  // Descendants are already covered by the fragment; do not apply the same
  // occurrence again while planning them.
  private fragment(
    occurrence: AnnotationOccurrence,
    shape: AnnotationFragmentToken["shape"],
    top: boolean,
    control: boolean,
    children: () => Token[],
  ): AnnotationFragmentToken {
    this.handled.add(occurrence.id);
    let tokens: Token[];
    try {
      tokens = children();
    } finally {
      this.handled.delete(occurrence.id);
    }
    return { type: "infrapadAnnotation", raw: tokens.map((t) => t.raw).join(""), occurrenceId: occurrence.id, shape, top, control, tokens };
  }

  /**
   * Splits a leaf into mapped text leaves by the occurrences intersecting
   * it, wrapping each in partial-text fragments: hides outside highlights.
   */
  private leafTokens(leaf: MarkdownLeaf): Token[] {
    const active = this.occurrences.filter((o) =>
      !this.handled.has(o.id) && leaf.mappings.some((m) => overlaps(o, m)));
    const runs: Array<{ set: AnnotationOccurrence[]; mappings: TextMapping[] }> = [];
    for (const piece of leaf.mappings.flatMap((m) => splitMapping(m, active))) {
      const set = active.filter((o) => overlaps(o, piece));
      const last = runs[runs.length - 1];
      if (last && sameOccurrences(last.set, set)) last.mappings.push(piece);
      else runs.push({ set, mappings: [piece] });
    }
    return runs.map(({ set, mappings }) => {
      let token: Token = this.mappedText(leaf, mappings);
      const outerToInner = [...set.filter((o) => o.action === "hide"), ...set.filter((o) => o.action !== "hide")];
      for (const occurrence of outerToInner.reverse()) {
        token = this.fragment(occurrence, "text", false, this.claimControl(occurrence), () => [token]);
      }
      return token;
    });
  }

  // Registers the run's provenance, relative to its own text.
  private mappedText(leaf: MarkdownLeaf, mappings: TextMapping[]): MappedTextToken {
    const offset = mappings[0].renderedStart;
    const leafId = `t${this.plan.textLeaves.size}`;
    const rebased = mergeMappings(mappings.map((m) => ({ ...m, renderedStart: m.renderedStart - offset, renderedEnd: m.renderedEnd - offset })));
    this.plan.textLeaves.set(leafId, {
      surfaceId: this.surface.id,
      text: leaf.text.slice(offset, mappings[mappings.length - 1].renderedEnd),
      mappings: rebased,
    });
    const raw = this.surface.plain.slice(
      Math.min(...mappings.map((m) => m.markdownStart)),
      Math.max(...mappings.map((m) => m.markdownEnd)),
    );
    return { type: "infrapadText", raw, leafId };
  }

  /** True for the first partial-text fragment of an occurrence in its context. */
  private claimControl(occurrence: AnnotationOccurrence): boolean {
    const key = `${occurrence.id}@${this.context}`;
    if (this.controls.has(key)) return false;
    this.controls.add(key);
    return true;
  }
}

function overlaps(o: AnnotationOccurrence, m: TextMapping): boolean {
  return o.start < m.markdownEnd && m.markdownStart < o.end;
}

function sameOccurrences(a: AnnotationOccurrence[], b: AnnotationOccurrence[]): boolean {
  return a.length === b.length && a.every((o, i) => o === b[i]);
}

function isLiteral(m: TextMapping): boolean {
  return m.renderedEnd - m.renderedStart === m.markdownEnd - m.markdownStart;
}

/** Splits a character-by-character mapping at occurrence boundaries. */
function splitMapping(m: TextMapping, occurrences: AnnotationOccurrence[]): TextMapping[] {
  if (!isLiteral(m)) return [m];
  const cuts = [...new Set(occurrences.flatMap((o) => [o.start, o.end]))]
    .filter((p) => m.markdownStart < p && p < m.markdownEnd)
    .sort((a, b) => a - b);
  const pieces: TextMapping[] = [];
  let start = m.markdownStart;
  for (const end of [...cuts, m.markdownEnd]) {
    const shift = start - m.markdownStart;
    pieces.push({
      renderedStart: m.renderedStart + shift,
      renderedEnd: m.renderedStart + shift + end - start,
      markdownStart: start,
      markdownEnd: end,
    });
    start = end;
  }
  return pieces;
}

function mergeMappings(mappings: TextMapping[]): TextMapping[] {
  const merged: TextMapping[] = [];
  for (const m of mappings) {
    const last = merged[merged.length - 1];
    if (last && isLiteral(last) && isLiteral(m) && last.markdownEnd === m.markdownStart && last.renderedEnd === m.renderedStart) {
      last.renderedEnd = m.renderedEnd;
      last.markdownEnd = m.markdownEnd;
    } else {
      merged.push({ ...m });
    }
  }
  return merged;
}
