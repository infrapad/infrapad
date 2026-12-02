// Host source mappings in presentation text. Presenters wrap mapped record
// content in <infrapad-source path="…" [atomic-annotation]
// [fingerprint="sha256:…"]> elements (server/pkg/content/annotation_markup.go);
// canonical-text mappings carry the server-provided fingerprint of the
// complete source string, which clients copy unchanged (never recompute).
// This module mirrors the backend content.ParseSourceMarkup contract and
// additionally records where every
// span lies in the marker-free text, so rendering (and later browser
// selection capture) can convert between displayed positions and canonical
// source coordinates (UTF-8 byte offsets into the source string).

const SOURCE_ELEMENT = "infrapad-source";
const SOURCE_OPEN_PREFIX = `<${SOURCE_ELEMENT} `;
const SOURCE_CLOSE = `</${SOURCE_ELEMENT}>`;
const SOURCE_OPEN_RE = new RegExp(`^<${SOURCE_ELEMENT} path="([^"]*)"( atomic-annotation)?( fingerprint="([^"]*)")?>`);

/** One extracted source mapping element. */
export interface SourceSpan {
  /** Record-rooted key-aware path, e.g. `/items/@key/content/body`. */
  path: string;
  /** The whole unit must be annotated (no ranges or descendant targets). */
  atomic: boolean;
  /**
   * Server-provided fingerprint of the complete canonical text, as emitted
   * by the backend's canonical-text markers; absent on structural and
   * atomic mappings. Treated as opaque and copied unchanged into authored
   * ranges; the backend independently recomputes and validates it.
   */
  fingerprint?: string;
  /**
   * Canonical source text: the span's marker-free text without enclosing
   * list indentation. Leaf non-atomic spans equal the exact source string;
   * outer spans may include presentation decorations.
   */
  text: string;
  /** Half-open UTF-16 range of the span in the marker-free text. */
  start: number;
  end: number;
  /** Nested mappings, positioned in the same marker-free text. */
  children: SourceSpan[];
  /**
   * For each canonical UTF-16 index (0…text.length), its offset from
   * `start` in the marker-free text (list indentation is skipped).
   */
  canonicalOffsets: number[];
}

/** Malformed source markup; consumers fall back to unmapped rendering. */
export class SourceMarkupError extends Error {}

/**
 * Extracts source mappings before any Markdown parsing, returning top-level
 * spans and the marker-free text with its original list layout intact.
 */
export function parseSourceMarkup(markup: string): { spans: SourceSpan[]; plain: string } {
  const { spans, out } = parseSpans(markup, 0, false);
  return { spans, plain: out };
}

/** All spans in document order, outer spans before their children. */
export function flattenSourceSpans(spans: SourceSpan[]): SourceSpan[] {
  return spans.flatMap((span) => [span, ...flattenSourceSpans(span.children)]);
}

/** Marker-free position of a canonical UTF-16 index of the span. */
export function canonicalToPlain(span: SourceSpan, index: number): number {
  return span.start + span.canonicalOffsets[index];
}

/**
 * Converts a UTF-8 byte offset into a UTF-16 index of `text`, or undefined
 * when it is out of bounds or not on a character boundary.
 */
export function utf8OffsetToIndex(text: string, offset: number): number | undefined {
  if (!Number.isInteger(offset) || offset < 0) return undefined;
  let bytes = 0;
  let index = 0;
  while (bytes < offset && index < text.length) {
    const code = text.codePointAt(index)!;
    bytes += code < 0x80 ? 1 : code < 0x800 ? 2 : code < 0x10000 ? 3 : 4;
    index += code > 0xffff ? 2 : 1;
  }
  return bytes === offset ? index : undefined;
}

/** Converts a UTF-16 index of `text` into a UTF-8 byte offset. */
export function indexToUtf8Offset(text: string, index: number): number {
  return new TextEncoder().encode(text.slice(0, index)).length;
}

interface ParsedSpans {
  spans: SourceSpan[];
  out: string;
  next: number;
}

// Mirrors content.parseSpans; positions are relative to the returned text and
// shifted when a nested result is embedded into its parent.
function parseSpans(markup: string, pos: number, nested: boolean): ParsedSpans {
  const spans: SourceSpan[] = [];
  let out = "";
  while (pos < markup.length) {
    let open = markup.indexOf(SOURCE_OPEN_PREFIX, pos);
    const end = markup.indexOf(SOURCE_CLOSE, pos);
    if (end >= 0 && (open < 0 || end < open)) {
      if (!nested) throw new SourceMarkupError(`unexpected ${SOURCE_CLOSE}`);
      out += markup.slice(pos, end);
      return { spans, out, next: end + SOURCE_CLOSE.length };
    }
    if (open < 0) break;
    const match = SOURCE_OPEN_RE.exec(markup.slice(open));
    if (!match) throw new SourceMarkupError(`malformed <${SOURCE_ELEMENT}> element`);
    const inner = parseSpans(markup, open + match[0].length, true);
    let prefix = markup.slice(pos, open);
    let text = inner.out;
    const indent = sourceIndent(markup, open);
    if (indent !== "") {
      // Wrapping before list indentation makes marker-only edge lines
      // non-empty. Remove their added indentation, not source whitespace.
      if ((text === "" || text.startsWith("\n")) && prefix.endsWith(indent)) {
        prefix = prefix.slice(0, prefix.length - indent.length);
      }
      if (text.endsWith("\n" + indent)) {
        text = text.slice(0, text.length - indent.length);
      }
    }
    out += prefix;
    const start = out.length;
    out += text;
    const { canonical, offsets } = canonicalSource(text, indent);
    const children = inner.spans;
    for (const child of children) shiftSpan(child, start);
    spans.push({
      path: unescapeAttribute(match[1]),
      atomic: match[2] !== undefined,
      ...(match[4] !== undefined ? { fingerprint: unescapeAttribute(match[4]) } : {}),
      text: canonical,
      start,
      end: start + text.length,
      children,
      canonicalOffsets: offsets,
    });
    pos = inner.next;
  }
  if (nested) throw new SourceMarkupError(`unterminated <${SOURCE_ELEMENT}>`);
  out += markup.slice(pos);
  return { spans, out, next: markup.length };
}

// Removes enclosing list indentation after each newline, recording where
// every canonical character lies in the presented text.
function canonicalSource(text: string, indent: string): { canonical: string; offsets: number[] } {
  let canonical = "";
  const offsets: number[] = [];
  for (let i = 0; i < text.length; i++) {
    canonical += text[i];
    offsets.push(i);
    if (indent !== "" && text[i] === "\n" && text.startsWith(indent, i + 1)) {
      i += indent.length;
    }
  }
  offsets.push(text.length);
  return { canonical, offsets };
}

function sourceIndent(markup: string, open: number): string {
  const prefix = markup.slice(markup.lastIndexOf("\n", open - 1) + 1, open);
  return /^[ \t]*$/.test(prefix) ? prefix : "";
}

function shiftSpan(span: SourceSpan, by: number) {
  span.start += by;
  span.end += by;
  for (const child of span.children) shiftSpan(child, by);
}

function unescapeAttribute(value: string): string {
  return value.replace(/&(amp|lt|gt|quot|#39|#34);/g, (_, entity: string) =>
    ({ amp: "&", lt: "<", gt: ">", quot: '"', "#39": "'", "#34": '"' })[entity]!,
  );
}
