// Source positions for the shared marked-based Markdown pipeline. marked does
// not report token offsets, so they are recovered from the token tree: each
// container's children are lexed from the container's text, block children
// are located in that text in order, inline children are consecutive, and
// list/blockquote/code text is aligned back to its raw lines (removing list
// indentation and quote markers). Every leaf token (text, escaped character,
// code span, code block) records the text it produces in the DOM and the
// input interval spelling each part of it: an entity or escape maps to its
// complete source spelling. Markdown syntax and link destinations produce
// no mapped text. Unexpected token shapes fail instead of guessing.

import { marked } from "marked";
import type { Token, Tokens, TokensList } from "marked";

/**
 * Correspondence between part of a rendered text and the Markdown input.
 * All offsets are half-open UTF-16 positions. Equal-length intervals
 * correspond character by character; other intervals (an entity, an escape,
 * a normalized line break) are indivisible.
 */
export interface TextMapping {
  renderedStart: number;
  renderedEnd: number;
  markdownStart: number;
  markdownEnd: number;
}

/** Text a leaf token produces in the DOM and where it comes from. */
export interface MarkdownLeaf {
  /** Decoded DOM text (code spans: newlines already folded to spaces). */
  text: string;
  /** Input intervals covering `text`, in rendered order. */
  mappings: TextMapping[];
}

/** First and last input positions of a token's mapped text. */
export interface MarkdownExtent {
  /** -1 when the token produces no mapped text. */
  min: number;
  max: number;
}

/** Half-open UTF-16 interval of the Markdown input. */
export interface MarkdownInterval {
  start: number;
  end: number;
}

export interface MarkdownMapping {
  /** Tokens lexed with the shared marked options. */
  tokens: TokensList;
  leaves: WeakMap<Token, MarkdownLeaf>;
  extents: WeakMap<Token, MarkdownExtent>;
  /**
   * Input spelling content rendered without provenance (raw HTML with
   * text, images), in input order. Selections cannot cover it.
   */
  opaque: MarkdownInterval[];
}

/** The Markdown could not be mapped; render it without positions. */
export class MarkdownMappingError extends Error {}

/** Lexes Markdown and maps its tokens to positions in `markdown`. */
export function mapMarkdownPositions(markdown: string): MarkdownMapping {
  const { text, input } = normalizeMarkdownInput(markdown);
  const tokens = marked.lexer(text);
  const mapper = new PositionMapper(input);
  mapper.blocks(tokens, text, identitySpelling(text.length));
  return { tokens, leaves: mapper.leaves, extents: mapper.extents, opaque: mapper.opaque };
}

/** Mapping of a plain-text value, where every character is literal. */
export function plainTextLeaf(text: string): MarkdownLeaf {
  return {
    text,
    mappings: text ? [{ renderedStart: 0, renderedEnd: text.length, markdownStart: 0, markdownEnd: text.length }] : [],
  };
}

/** Input positions covered by a leaf's mapped text. */
export function leafExtent(leaf: MarkdownLeaf): MarkdownExtent {
  if (leaf.mappings.length === 0) return { min: NO_EXTENT, max: NO_EXTENT };
  return {
    min: Math.min(...leaf.mappings.map((m) => m.markdownStart)),
    max: Math.max(...leaf.mappings.map((m) => m.markdownEnd)) - 1,
  };
}

/** HTML escaping identical to marked's renderer. */
export function escapeMarkdownHtml(html: string, encode: boolean): string {
  const pattern = encode ? /[&<>"']/g : /[<>"']|&(?!(#\d{1,7}|#[Xx][a-fA-F0-9]{1,6}|\w+);)/g;
  return html.replace(pattern, (ch) => HTML_ESCAPES[ch]);
}

const HTML_ESCAPES: Record<string, string> = { "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" };

/** Character references marked's text escaping passes through to the DOM. */
const CHARACTER_REFERENCE = /&(#\d{1,7}|#[Xx][a-fA-F0-9]{1,6}|\w+);/y;

/**
 * Elements whose content the HTML parser keeps as text (or drops), so
 * host markup inside them would not become DOM structure.
 */
const RAW_TEXT_ELEMENT = /<(textarea|title|style|script|xmp|iframe|noembed|noframes|noscript|plaintext)[\s/>]/i;

const NO_EXTENT = -1;

/** Lexed-text interval spelling one character of a derived text. */
interface Spelling {
  start: number;
  end: number;
}

/** One indivisible part of a leaf's rendered text, in lexed positions. */
interface LeafPart {
  text: string;
  start: number;
  end: number;
}

// marked normalizes line endings before lexing; doing it here keeps
// positions in the lexed text mappable to the input (CRLF spells one "\n").
function normalizeMarkdownInput(markdown: string): { text: string; input: Spelling[] } {
  let text = "";
  const input: Spelling[] = [];
  for (let i = 0; i < markdown.length; i++) {
    const crlf = markdown[i] === "\r" && markdown[i + 1] === "\n";
    text += markdown[i] === "\r" ? "\n" : markdown[i];
    input.push({ start: i, end: crlf ? i + 2 : i + 1 });
    if (crlf) i++;
  }
  return { text, input };
}

/** Spelling of every character of an untransformed text, plus its end. */
function identitySpelling(length: number): Spelling[] {
  return Array.from({ length: length + 1 }, (_, i) => ({ start: i, end: Math.min(i + 1, length) }));
}

function fail(message: string): never {
  throw new MarkdownMappingError(message);
}

/**
 * Maps token trees. A `map` argument gives, for every character of the text
 * the tokens were lexed from (plus one entry for its end), the lexed-input
 * interval spelling it.
 */
class PositionMapper {
  leaves = new WeakMap<Token, MarkdownLeaf>();
  extents = new WeakMap<Token, MarkdownExtent>();
  opaque: MarkdownInterval[] = [];

  constructor(private input: Spelling[]) {}

  /** Maps block tokens lexed from `text`. */
  blocks(tokens: Token[], text: string, map: Spelling[]): MarkdownExtent {
    let cursor = 0;
    const extents: MarkdownExtent[] = [];
    const locate = (part: string) => {
      const at = text.indexOf(part, cursor);
      if (at < 0) fail(`cannot locate ${JSON.stringify(part.slice(0, 40))}`);
      return at;
    };
    for (const token of tokens) {
      let extent: MarkdownExtent;
      switch (token.type) {
        case "space":
          continue;
        case "paragraph":
        case "text": {
          const t = token as Tokens.Paragraph | Tokens.Text;
          const at = locate(t.text);
          extent = t.tokens ? this.inlines(t.tokens, t.text, map, at) : this.textLeaf(token, t.text, map, at);
          cursor = at + t.text.length;
          break;
        }
        case "heading": {
          const t = token as Tokens.Heading;
          const at = locate(t.raw);
          const offset = t.raw.indexOf(t.text);
          if (offset < 0) fail("heading text not found");
          extent = this.inlines(t.tokens, t.text, map, at + offset);
          cursor = at + t.raw.length;
          break;
        }
        case "code": {
          const t = token as Tokens.Code;
          const at = locate(t.raw);
          extent = this.codeBlock(t, map, at);
          cursor = at + t.raw.length;
          break;
        }
        case "blockquote": {
          const t = token as Tokens.Blockquote;
          const at = locate(t.raw);
          extent = this.blocks(t.tokens, t.text, alignLines(t.text, t.raw, map, at));
          cursor = at + t.raw.length;
          break;
        }
        case "list": {
          const t = token as Tokens.List;
          const at = locate(t.raw);
          let itemCursor = at;
          const items: MarkdownExtent[] = [];
          for (const item of t.items) {
            const itemAt = text.indexOf(item.raw, itemCursor);
            if (itemAt < 0) fail("cannot locate list item");
            const itemExtent = this.blocks(item.tokens, item.text, alignLines(item.text, item.raw, map, itemAt));
            this.extents.set(item, itemExtent);
            items.push(itemExtent);
            itemCursor = itemAt + item.raw.length;
          }
          extent = merge(items);
          cursor = at + t.raw.length;
          break;
        }
        case "table": {
          const t = token as Tokens.Table;
          const at = locate(t.raw);
          let cellCursor = at;
          const cells: MarkdownExtent[] = [];
          for (const cell of [...t.header, ...t.rows.flat()]) {
            const cellAt = text.indexOf(cell.text, cellCursor);
            if (cellAt < 0 || cellAt >= at + t.raw.length) fail("cannot locate table cell");
            const cellExtent = this.inlines(cell.tokens, cell.text, map, cellAt);
            cells.push(cellExtent);
            cellCursor = cellAt + cell.text.length;
          }
          extent = merge(cells);
          cursor = at + t.raw.length;
          break;
        }
        case "html": {
          if (RAW_TEXT_ELEMENT.test(token.raw)) fail("raw-text HTML element");
          const at = locate(token.raw);
          if (htmlHasText(token.raw)) this.markOpaque(map, at, token.raw.length);
          cursor = at + token.raw.length;
          extent = { min: NO_EXTENT, max: NO_EXTENT };
          break;
        }
        case "hr": {
          cursor = locate(token.raw) + token.raw.length;
          extent = { min: NO_EXTENT, max: NO_EXTENT };
          break;
        }
        default:
          fail(`unsupported block token ${token.type}`);
      }
      this.extents.set(token, extent);
      extents.push(extent);
    }
    return merge(extents);
  }

  /** Maps consecutive inline tokens lexed from `text` starting at `at`. */
  inlines(tokens: Token[], text: string, map: Spelling[], at: number): MarkdownExtent {
    if (tokens.map((token) => token.raw).join("") !== text) fail("inline tokens do not cover their text");
    let pos = at;
    const extents: MarkdownExtent[] = [];
    for (const token of tokens) {
      let extent: MarkdownExtent;
      switch (token.type) {
        case "text":
          if (escapeMarkdownHtml(token.raw, false) !== (token as Tokens.Text).text) fail("unexpected text escaping");
          extent = this.textLeaf(token, token.raw, map, pos);
          break;
        case "escape": {
          const ch = token.raw.slice(1);
          if (escapeMarkdownHtml(ch, true) !== (token as Tokens.Escape).text) fail("unexpected escape token");
          extent = this.leaf(token, [{ text: ch, start: map[pos].start, end: map[pos + 1].end }]);
          break;
        }
        case "codespan":
          extent = this.codeSpan(token as Tokens.Codespan, map, pos);
          break;
        case "strong":
        case "em":
        case "del":
        case "link": {
          const t = token as Tokens.Strong | Tokens.Em | Tokens.Del | Tokens.Link;
          const spelling = token.type === "link" ? linkLabelSpelling(t.raw, t.text) : delimitedSpelling(t.raw, t.text);
          if (!spelling) fail(`cannot locate ${token.type} text`);
          const derived = spelling.map(({ start, end }) => ({ start: map[pos + start].start, end: map[pos + end - 1].end }));
          extent = this.inlines(t.tokens, t.text, derived, 0);
          break;
        }
        case "html":
          if (RAW_TEXT_ELEMENT.test(token.raw)) fail("raw-text HTML element");
          if (htmlHasText(token.raw)) this.markOpaque(map, pos, token.raw.length);
          extent = { min: NO_EXTENT, max: NO_EXTENT };
          break;
        case "image":
          this.markOpaque(map, pos, token.raw.length);
          extent = { min: NO_EXTENT, max: NO_EXTENT };
          break;
        case "br":
          extent = { min: NO_EXTENT, max: NO_EXTENT };
          break;
        default:
          fail(`unsupported inline token ${token.type}`);
      }
      this.extents.set(token, extent);
      extents.push(extent);
      pos += token.raw.length;
    }
    return merge(extents);
  }

  // Records `length` characters of the lexed text at `at` as opaque input.
  private markOpaque(map: Spelling[], at: number, length: number) {
    if (length === 0) return;
    this.opaque.push({
      start: this.input[map[at].start].start,
      end: this.input[map[at + length - 1].end - 1].end,
    });
  }

  // Text keeps character references, which the DOM decodes.
  private textLeaf(token: Token, raw: string, map: Spelling[], at: number): MarkdownExtent {
    const parts: LeafPart[] = [];
    for (let i = 0; i < raw.length;) {
      CHARACTER_REFERENCE.lastIndex = i;
      const reference = CHARACTER_REFERENCE.exec(raw)?.[0];
      const length = reference?.length ?? 1;
      parts.push({
        text: reference ? decodeCharacterReference(reference) : raw[i],
        start: map[at + i].start,
        end: map[at + i + length - 1].end,
      });
      i += length;
    }
    return this.leaf(token, parts);
  }

  private codeSpan(token: Tokens.Codespan, map: Spelling[], at: number): MarkdownExtent {
    const fence = /^`+/.exec(token.raw)![0].length;
    let start = fence;
    let end = token.raw.length - fence;
    let inner = token.raw.slice(start, end).replace(/\n/g, " ");
    if (/[^ ]/.test(inner) && inner.startsWith(" ") && inner.endsWith(" ")) {
      start++;
      end--;
      inner = inner.slice(1, -1);
    }
    if (escapeMarkdownHtml(inner, true) !== token.text) fail("unexpected code span text");
    return this.leaf(token, literalParts(inner, map.slice(at + start, at + end)));
  }

  private codeBlock(token: Tokens.Code, map: Spelling[], at: number): MarkdownExtent {
    const fenced = token.codeBlockStyle !== "indented";
    const body = fenced ? token.raw.indexOf("\n") + 1 : 0;
    if (fenced && body === 0) {
      if (token.text !== "") fail("unexpected fenced code");
      return this.leaf(token, []);
    }
    const aligned = alignLines(token.text, token.raw.slice(body), map, at + body);
    return this.leaf(token, literalParts(token.text, aligned));
  }

  // Converts lexed positions to input positions and merges contiguous
  // character-by-character parts into single mappings.
  private leaf(token: Token, parts: LeafPart[]): MarkdownExtent {
    let text = "";
    const mappings: TextMapping[] = [];
    for (const part of parts) {
      const markdownStart = this.input[part.start].start;
      const markdownEnd = this.input[part.end - 1].end;
      const renderedStart = text.length;
      text += part.text;
      const last = mappings[mappings.length - 1];
      const literal = part.text.length === markdownEnd - markdownStart;
      if (literal && last && last.markdownEnd === markdownStart && isLiteral(last)) {
        last.renderedEnd = text.length;
        last.markdownEnd = markdownEnd;
      } else {
        mappings.push({ renderedStart, renderedEnd: text.length, markdownStart, markdownEnd });
      }
    }
    const leaf = { text, mappings };
    this.leaves.set(token, leaf);
    return leafExtent(leaf);
  }
}

function isLiteral(mapping: TextMapping): boolean {
  return mapping.renderedEnd - mapping.renderedStart === mapping.markdownEnd - mapping.markdownStart;
}

/** Parts of a text whose characters each render one spelled character. */
function literalParts(text: string, spelling: Spelling[]): LeafPart[] {
  return text.split("").map((ch, i) => ({ text: ch, start: spelling[i].start, end: spelling[i].end }));
}

let referenceDecoder: HTMLTemplateElement | undefined;
const decodedReferences = new Map<string, string>();

/**
 * Decodes a character reference exactly as the browser's HTML parser does
 * in text content (unknown names stay literal). Without a DOM the decoded
 * text is unknown, so the Markdown is treated as unmappable.
 */
function decodeCharacterReference(reference: string): string {
  let decoded = decodedReferences.get(reference);
  if (decoded === undefined) {
    if (typeof document === "undefined") fail("character references need a DOM to decode");
    referenceDecoder ??= document.createElement("template");
    referenceDecoder.innerHTML = reference;
    decoded = referenceDecoder.content.textContent ?? "";
    decodedReferences.set(reference, decoded);
  }
  return decoded;
}

/**
 * Spelling of emphasis/strikethrough text inside its symmetric delimiters,
 * as offsets into `raw` (plus the end).
 */
function delimitedSpelling(raw: string, text: string): Spelling[] | undefined {
  const offset = (raw.length - text.length) / 2;
  if (raw.slice(offset, offset + text.length) !== text) return undefined;
  return Array.from({ length: text.length + 1 }, (_, i) => ({ start: offset + i, end: offset + i + 1 }));
}

/**
 * Spelling of a link label inside its raw link (`[label](…)`, `<url>`, or
 * a bare URL), as offsets into `raw` (plus the end). marked removes
 * backslashes escaping brackets in labels; they belong to the spelling.
 */
function linkLabelSpelling(raw: string, text: string): Spelling[] | undefined {
  let k = raw.startsWith("[") || raw.startsWith("<") ? 1 : 0;
  const spelling: Spelling[] = [];
  for (const ch of text.split("")) {
    const start = k;
    if (raw[k] === "\\" && raw[k + 1] === ch && (ch === "[" || ch === "]")) k++;
    if (raw[k] !== ch) return undefined;
    spelling.push({ start, end: ++k });
  }
  spelling.push({ start: k, end: k + 1 });
  return spelling;
}

/**
 * Maps `text` (derived from `raw` by removing line prefixes such as list
 * indentation or quote markers) to spellings: each text line must be a
 * suffix of the corresponding raw line.
 */
function alignLines(text: string, raw: string, map: Spelling[], at: number): Spelling[] {
  const textLines = text.split("\n");
  const rawLines = raw.split("\n");
  if (textLines.length > rawLines.length) fail("derived text has extra lines");
  const result: Spelling[] = [];
  let rawStart = 0;
  for (let i = 0; i < textLines.length; i++) {
    const line = textLines[i];
    const rawLine = rawLines[i];
    if (!rawLine.endsWith(line)) fail("derived line is not a suffix of its raw line");
    const offset = at + rawStart + rawLine.length - line.length;
    for (let j = 0; j < line.length; j++) result.push(map[offset + j]);
    // The newline (or the end of the last line).
    result.push(map[at + rawStart + rawLine.length]);
    rawStart += rawLine.length + 1;
  }
  return result;
}

/** Raw HTML producing visible text (not only tags or comments). */
function htmlHasText(raw: string): boolean {
  return /\S/.test(raw.replace(/<!--[\s\S]*?-->/g, "").replace(/<[^>]*>/g, ""));
}

function merge(extents: MarkdownExtent[]): MarkdownExtent {
  const visible = extents.filter((extent) => extent.min !== NO_EXTENT);
  return {
    min: visible.length ? Math.min(...visible.map((e) => e.min)) : NO_EXTENT,
    max: visible.length ? Math.max(...visible.map((e) => e.max)) : NO_EXTENT,
  };
}
