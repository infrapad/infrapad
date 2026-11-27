// Maps record/member annotations to occurrences in presentation text and
// renders highlights and hide/reveal controls as unsanitized HTML.
// Assumes stored annotations have been validated by the backend.
// Callers own sanitization, reveal state, and rendering-failure fallback.

import { marked, Parser, Renderer } from "marked";
import type { Token, Tokens } from "marked";

import type { InfrapadAnnotation, InfrapadBlock, InfrapadBlockRecord, InfrapadCard } from "./api.js";
import { escapeMarkdownHtml, mapMarkdownPositions } from "./markdownPositions.js";
import type { MarkdownExtent, MarkdownLeaf, MarkdownMapping } from "./markdownPositions.js";
import {
  canonicalToPlain,
  flattenSourceSpans,
  parseSourceMarkup,
  SourceMarkupError,
  utf8OffsetToIndex,
} from "./sourceMarkup.js";
import type { SourceSpan } from "./sourceMarkup.js";

/** One annotation segment applied to one rendered source occurrence. */
export interface AnnotationOccurrence {
  /** Local reveal key, unique within the block. */
  id: string;
  /** Logical annotation ID (shared by segments of one annotation). */
  annotationId: string;
  action: InfrapadAnnotation["action"];
  /** Whole member/source (`unit`) or a partial text range (`text`). */
  kind: "unit" | "text";
  /** Half-open marker-free UTF-16 range within its surface. */
  start: number;
  end: number;
  /** Reveal-control label while hidden. */
  label: string;
}

/** Marker-free card text (Markdown or a plain field value) and its occurrences. */
export interface AnnotatedSurface {
  plain: string;
  spans: SourceSpan[];
  occurrences: AnnotationOccurrence[];
}

export interface AnnotatedCard {
  card: InfrapadCard;
  markdown: AnnotatedSurface;
  fields: AnnotatedSurface[];
}

/** Whole-block effect, applied around any block renderer. */
export interface BlockAnnotationEffect {
  annotationId: string;
  action: InfrapadAnnotation["action"];
}

export interface BlockAnnotations {
  block?: BlockAnnotationEffect;
  /** Present when the presentation can be rendered with its mappings. */
  cards?: AnnotatedCard[];
  /** Some annotations could not be displayed. */
  failed: boolean;
}

/** Source annotation carried by an envelope, with its record-rooted path. */
export interface SourceAnnotation {
  annotation: InfrapadAnnotation;
  path: string;
}

/** Annotations read from a record's envelopes, before applying mappings. */
export interface RecordAnnotations {
  block?: BlockAnnotationEffect;
  sources: SourceAnnotation[];
  /** A stored annotation has a shape that cannot be rendered. */
  failed: boolean;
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
      result.sources.push({ annotation, path: annotation.path });
    }
  }
  for (const item of record?.items ?? []) {
    for (const annotation of item.annotations ?? []) {
      result.sources.push({ annotation, path: `/items/@${item.key}${annotation.path ?? ""}` });
    }
  }
  return result;
}

/**
 * Applies the record's source annotations to the presentation cards. The
 * whole-block effect is reported separately, independent of mappings.
 */
export function prepareBlockAnnotations(block: Pick<InfrapadBlock, "record" | "presentation">): BlockAnnotations {
  const { block: effect, sources, failed } = recordAnnotations(block.record);
  let cards: AnnotatedCard[];
  try {
    cards = (block.presentation?.cards ?? []).map((card) => ({
      card,
      markdown: annotatedSurface(card.markdown ?? ""),
      fields: (card.fields ?? []).map((field) => annotatedSurface(field.value)),
    }));
  } catch (err) {
    if (!(err instanceof SourceMarkupError)) throw err;
    // Without annotations this is the previous plain-Markdown fallback.
    return { block: effect, failed: failed || sources.length > 0 };
  }
  if (sources.length > 0 && (cards.length === 0 || !resolveOccurrences(cards, sources))) {
    return { block: effect, failed: true };
  }
  return { block: effect, cards, failed };
}

function annotatedSurface(markup: string): AnnotatedSurface {
  const { spans, plain } = parseSourceMarkup(markup);
  return { plain, spans: flattenSourceSpans(spans), occurrences: [] };
}

// Applies every source annotation to all spans mapping its exact path;
// returns false if any cannot be rendered.
function resolveOccurrences(cards: AnnotatedCard[], sources: SourceAnnotation[]): boolean {
  const surfaces = cards.flatMap((card) => [card.markdown, ...card.fields]);
  for (const [n, { annotation, path }] of sources.entries()) {
    let matches = 0;
    for (const surface of surfaces) {
      for (const span of surface.spans) {
        if (span.path !== path) continue;
        const range = occurrenceRange(span, annotation);
        if (!range) return false;
        surface.occurrences.push({
          id: `a${n}.${matches++}`,
          annotationId: annotation.id,
          action: annotation.action,
          kind: annotation.range ? "text" : "unit",
          label: annotation.range ? "Hidden text" : MEMBER_PATH.test(path) ? "Hidden item" : "Hidden content",
          ...range,
        });
      }
    }
    if (matches === 0) return false;
  }
  return true;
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

/**
 * Renders card Markdown with its annotation occurrences. Throws
 * MarkdownMappingError when positions cannot be recovered. The result
 * still needs sanitization.
 */
export function renderAnnotatedMarkdown(surface: AnnotatedSurface, revealed: ReadonlySet<string>): string {
  if (surface.occurrences.length === 0) return marked.parse(surface.plain, { async: false }) as string;
  const mapping = mapMarkdownPositions(surface.plain);
  const state = new RenderState(surface.occurrences, revealed, mapping);
  const renderer = new AnnotatedRenderer(state);
  const parser = new AnnotatedParser(state, { ...marked.defaults, renderer });
  return parser.parse(mapping.tokens);
}

/** Renders a plain-text field value with its occurrences (unsanitized HTML). */
export function renderAnnotatedText(surface: AnnotatedSurface, revealed: ReadonlySet<string>): string {
  const renderState = new RenderState(surface.occurrences, revealed);
  return renderState.renderPlainTextField(surface.plain);
}

// ---- Rendering state shared by the parser and renderer ----

class RenderState {
  /** Occurrences already applied by an enclosing wrapper. */
  private handled = new Set<string>();
  /** Reveal controls already emitted per inline context. */
  private emitted = new Set<string>();
  /** Unit occurrences already wrapped at least once. */
  private units = new Set<string>();
  /** Current inline context (paragraph, heading, cell, code block, field). */
  context = 0;
  inlineDepth = 0;

  constructor(
    readonly occurrences: AnnotationOccurrence[],
    readonly revealed: ReadonlySet<string>,
    readonly mapping?: MarkdownMapping,
  ) {}

  /** Renders whole-field wrappers around the field's annotated text ranges. */
  renderPlainTextField(text: string): string {
    // A field is one inline context, so each hidden range gets one control.
    this.context++;

    const wholeFieldOccurrences = this.occurrences
      .filter((occurrence) => text.length > 0 && occurrence.kind === "unit" &&
        occurrence.start <= 0 && occurrence.end >= text.length)
      // Apply enclosing units first, preserving input order for equal sizes.
      .sort((left, right) => (right.end - right.start) - (left.end - left.start));

    // Plain text has no Markdown syntax to strip: each UTF-16 character maps
    // to the same input position. Reuse the leaf renderer for partial ranges.
    const fieldTextLeaf: MarkdownLeaf = {
      text,
      positions: Array.from({ length: text.length }, (_, index) => index),
      encode: true,
    };
    const renderTextRanges = () => this.renderAnnotatedLeaf(fieldTextLeaf) ?? escapeMarkdownHtml(text, true);
    return this.renderInlineUnits(wholeFieldOccurrences, renderTextRanges);
  }

  /** The largest unapplied whole-unit occurrence covering all visible text. */
  outermostUnit(extent: MarkdownExtent): AnnotationOccurrence | undefined {
    let best: AnnotationOccurrence | undefined;
    for (const o of this.occurrences) {
      if (o.kind !== "unit" || this.handled.has(o.id)) continue;
      if (o.start <= extent.min && extent.max < o.end && (!best || o.end - o.start > best.end - best.start)) best = o;
    }
    return best;
  }

  /**
   * Renders runs of tokens wholly covered by a unit occurrence inside one
   * wrapper; tokens without visible text join a wrapper they lie inside.
   */
  groups(tokens: Token[], block: boolean, plain: (run: Token[]) => string, nested: (run: Token[]) => string): string {
    const NEUTRAL = null;
    const chosen = tokens.map((token) => {
      const extent = this.mapping?.extents.get(token);
      if (!extent || extent.min < 0) return NEUTRAL;
      return this.outermostUnit(extent);
    });
    for (let i = 0; i < tokens.length; i++) {
      if (chosen[i] !== NEUTRAL) continue;
      const prev = chosen.slice(0, i).reverse().find((c) => c !== NEUTRAL);
      const next = chosen.slice(i + 1).find((c) => c !== NEUTRAL);
      chosen[i] = prev && prev === next ? prev : undefined;
    }
    let out = "";
    for (let i = 0; i < tokens.length;) {
      let j = i + 1;
      while (j < tokens.length && chosen[j] === chosen[i]) j++;
      const run = tokens.slice(i, j);
      const occurrence = chosen[i];
      out += occurrence ? this.renderWholeSourceAnnotation(occurrence, block ? "div" : "span", () => nested(run)) : plain(run);
      i = j;
    }
    return out;
  }

  /**
   * Wraps content wholly covered by a unit occurrence. An occurrence split
   * across structure (e.g. a body starting inside its header paragraph) gets
   * one label or control, in its first wrapper.
   */
  renderWholeSourceAnnotation(occurrence: AnnotationOccurrence, tag: "div" | "span", renderContents: () => string): string {
    const isFirstWrapper = !this.units.has(occurrence.id);
    this.units.add(occurrence.id);
    const renderUnwrappedContents = () => {
      // Descendant text is already covered by this wrapper; do not apply the
      // same occurrence again when rendering its contents.
      this.handled.add(occurrence.id);
      try {
        return renderContents();
      } finally {
        this.handled.delete(occurrence.id);
      }
    };
    if (occurrence.action === "highlight") {
      const label = isFirstWrapper ? '<span class="infrapad-annotation-label">Highlighted</span>' : "";
      return `<${tag} class="infrapad-annotation-unit infrapad-annotation-unit--highlight">${label}${renderUnwrappedContents()}</${tag}>`;
    }
    if (!this.revealed.has(occurrence.id)) {
      return isFirstWrapper ? `<${tag} class="infrapad-annotation-unit infrapad-annotation-unit--hidden">${toggle(occurrence, false)}</${tag}>` : "";
    }
    return `<${tag} class="infrapad-annotation-unit infrapad-annotation-unit--revealed">${isFirstWrapper ? toggle(occurrence, true) : ""}` +
      `<${tag} class="infrapad-annotation-revealed">${renderUnwrappedContents()}</${tag}></${tag}>`;
  }

  /** Renders leaf text split by the occurrences it intersects, or undefined if none. */
  renderAnnotatedLeaf(leaf: MarkdownLeaf): string | undefined {
    const active = this.occurrences.filter((o) =>
      !this.handled.has(o.id) && leaf.positions.some((p) => o.start <= p && p < o.end));
    if (active.length === 0) return undefined;
    const covering = (i: number) => active.filter((o) => o.start <= leaf.positions[i] && leaf.positions[i] < o.end);
    const same = (a: AnnotationOccurrence[], b: AnnotationOccurrence[]) =>
      a.length === b.length && a.every((o, k) => o === b[k]);
    let out = "";
    for (let i = 0; i < leaf.text.length;) {
      const set = covering(i);
      let j = i + 1;
      while (j < leaf.text.length && same(covering(j), set)) j++;
      out += this.run(escapeMarkdownHtml(leaf.text.slice(i, j), leaf.encode), set);
      i = j;
    }
    return out;
  }

  /** Nests inline unit wrappers from outermost to innermost, then renders text. */
  private renderInlineUnits(
    unitOccurrences: AnnotationOccurrence[],
    renderText: () => string,
    unitIndex = 0,
  ): string {
    const occurrence = unitOccurrences[unitIndex];
    if (!occurrence) return renderText();

    const renderRemainingUnits = () => this.renderInlineUnits(unitOccurrences, renderText, unitIndex + 1);
    if (this.handled.has(occurrence.id)) return renderRemainingUnits();
    // A collapsed hide wrapper does not call renderRemainingUnits.
    return this.renderWholeSourceAnnotation(occurrence, "span", renderRemainingUnits);
  }

  // Hidden runs collapse into one placeholder per occurrence and context;
  // revealed runs are de-emphasized after one control to hide them again.
  private run(html: string, set: AnnotationOccurrence[]): string {
    const hidden = set.find((o) => o.action === "hide" && !this.revealed.has(o.id));
    if (hidden) {
      return this.markRevealControlEmitted(hidden) ? `<span class="infrapad-annotation-hidden">${toggle(hidden, false)}</span>` : "";
    }
    if (set.length === 0) return html;
    let prefix = "";
    if (set.some((o) => o.action === "highlight")) {
      html = `<mark class="infrapad-annotation-mark">${html}</mark>`;
    }
    for (const o of set.filter((o) => o.action === "hide")) {
      if (this.markRevealControlEmitted(o)) prefix += toggle(o, true);
      html = `<span class="infrapad-annotation-revealed">${html}</span>`;
    }
    return prefix + html;
  }

  /**
   * Records a reveal control as emitted for this occurrence and inline context.
   * Returns true on the first call for that pair, false if already recorded.
   */
  private markRevealControlEmitted(occurrence: AnnotationOccurrence): boolean {
    const key = `${occurrence.id}@${this.context}`;
    if (this.emitted.has(key)) return false;
    this.emitted.add(key);
    return true;
  }
}

function toggle(o: AnnotationOccurrence, revealed: boolean): string {
  const label = revealed ? (o.kind === "text" ? "Hide text" : "Hide again") : o.label;
  return `<button type="button" class="infrapad-annotation-toggle" data-infrapad-reveal="${o.id}" ` +
    `aria-expanded="${revealed}">${label}</button>`;
}

// ---- marked integration ----
//
// Data flow from InfraPad records to HTML:
// 1. prepareBlockAnnotations reads record/member annotations and extracts
//    <infrapad-source> markers from presentation text before Markdown lexing.
//    It matches record-rooted paths and converts canonical UTF-8 byte ranges
//    to occurrences in the marker-free text's UTF-16 coordinates. The result
//    for each surface is AnnotatedSurface { plain, spans, occurrences }.
// 2. Normally marked.parse(markdown) both lexes Markdown into a token tree
//    and parses that tree into HTML. renderAnnotatedMarkdown separates those
//    steps: mapMarkdownPositions calls marked.lexer and recovers positions
//    that marked itself does not supply. Its extents map records each token's
//    visible bounds; its leaves map records input positions for each visible
//    character of text, escapes, and code. Both maps are keyed by token object,
//    so we pass that same token tree to AnnotatedParser without re-lexing it.
// 3. marked's Parser dispatches block tokens through parse() and inline tokens
//    through parseInline() to Renderer methods that produce HTML strings.
//    Container renderers call back into the parser for their children: e.g.
//    paragraph emits <p> around parseInline(children), and strong emits
//    <strong> around another parseInline(children). Parser's constructor sets
//    renderer.parser to this AnnotatedParser instance, so even inherited
//    renderer methods recurse through our overrides.
// 4. AnnotatedParser uses token extents to wrap runs covered by whole-unit
//    annotations. The inherited Renderer keeps Markdown containers intact;
//    AnnotatedRenderer overrides only text/escape and code output to split
//    visible characters by partial ranges. For example, highlighting 'down'
//    in '**down**' yields <strong><mark ...>down</mark></strong>, not a match
//    against rendered HTML. One token tree covers the entire card Markdown,
//    preserving list/group structure across source-marker boundaries.
// 5. Both subclasses share RenderState for enclosing annotations, emitted
//    controls, and the caller's revealed occurrence IDs. The resulting HTML
//    is still unsanitized: BlockPresentation sanitizes it before insertion
//    and owns reveal events and mapping-failure fallback. Plain-text fields
//    bypass marked via renderAnnotatedText, reusing RenderState's wrappers
//    and range rendering without interpreting their values as Markdown.

class AnnotatedParser extends Parser {
  constructor(private state: RenderState, options: ConstructorParameters<typeof Parser>[0]) {
    super(options);
  }

  override parse(tokens: Token[], top = true): string {
    // groups either delegates an ordinary run to marked or wraps a covered
    // run and re-enters here. renderWholeSourceAnnotation() marks that
    // occurrence as handled while rendering its children, so recursion can
    // apply nested units without repeating the enclosing wrapper. A collapsed
    // hide skips the children.
    // Keep marked's `top` flag: it controls paragraph wrapping inside lists.
    return this.state.groups(tokens, true, (run) => super.parse(run, top), (run) => this.parse(run, top));
  }

  override parseInline(tokens: Token[], renderer?: Parameters<Parser["parseInline"]>[1]): string {
    // A paragraph/heading/cell starts a control context; nested emphasis or
    // links stay in that context, avoiding a hide control for every leaf.
    if (this.state.inlineDepth === 0) this.state.context++;
    this.state.inlineDepth++;
    try {
      return this.state.groups(tokens, false, (run) => super.parseInline(run, renderer), (run) => this.parseInline(run, renderer));
    } finally {
      this.state.inlineDepth--;
    }
  }
}

/**
 * Changes leaf output only; inherited methods still render Markdown structure.
 * An absent leaf annotation returns undefined (not an empty string), allowing
 * marked's normal output. An empty string can mean intentionally hidden text.
 */
class AnnotatedRenderer extends Renderer {
  constructor(private state: RenderState) {
    super();
  }

  override text(token: Tokens.Text | Tokens.Escape): string {
    const leaf = this.state.mapping?.leaves.get(token);
    return (leaf && this.state.renderAnnotatedLeaf(leaf)) ?? super.text(token);
  }

  override codespan(token: Tokens.Codespan): string {
    const leaf = this.state.mapping?.leaves.get(token);
    const html = leaf && this.state.renderAnnotatedLeaf(leaf);
    return html === undefined ? super.codespan(token) : `<code>${html}</code>`;
  }

  override code(token: Tokens.Code): string {
    // Fenced/indented code does not pass through parseInline, so it starts
    // its own control context. Annotated leaf HTML is already escaped; keep
    // marked's code wrapper, language class, and trailing-newline convention
    // without escaping our host-generated annotation markup a second time.
    this.state.context++;
    const leaf = this.state.mapping?.leaves.get(token);
    const html = leaf && this.state.renderAnnotatedLeaf(leaf);
    if (html === undefined) return super.code(token);
    const lang = (token.lang || "").match(/^\S*/)?.[0];
    const open = lang ? `<pre><code class="language-${escapeMarkdownHtml(lang, false)}">` : "<pre><code>";
    return open + html + (token.text.endsWith("\n") ? "" : "\n") + "</code></pre>\n";
  }
}
