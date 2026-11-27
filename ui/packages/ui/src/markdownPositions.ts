// Source positions for the shared marked-based Markdown pipeline. marked does
// not report token offsets, so they are recovered from the token tree: each
// container's children are lexed from the container's text, block children
// are located in that text in order, inline children are consecutive, and
// list/blockquote/code text is aligned back to its raw lines (removing list
// indentation and quote markers). Every visible character of a leaf token
// (text, escaped character, code span, code block) records its position in
// the Markdown input. Markdown syntax and link destinations have no visible
// positions. Unexpected token shapes fail instead of guessing positions.

import { marked } from "marked";
import type { Token, Tokens, TokensList } from "marked";

/** Visible text of a leaf token with the input position of each character. */
export interface MarkdownLeaf {
  /** Unescaped visible text (code spans: newlines already folded to spaces). */
  text: string;
  /** Input UTF-16 position of every `text` character. */
  positions: number[];
  /** HTML-escape every `&` (code) rather than preserving entities (text). */
  encode: boolean;
}

/** Input positions covered by a token. */
export interface MarkdownExtent {
  /** Input position where the token starts. */
  start: number;
  /** First and last visible character positions; -1 without visible text. */
  min: number;
  max: number;
}

export interface MarkdownMapping {
  /** Tokens to render with marked's parser (lexed with the shared options). */
  tokens: TokensList;
  leaves: WeakMap<object, MarkdownLeaf>;
  extents: WeakMap<object, MarkdownExtent>;
}

/** The Markdown could not be mapped; render it without positions. */
export class MarkdownMappingError extends Error {}

/** Lexes Markdown and maps its tokens to positions in `markdown`. */
export function mapMarkdownPositions(markdown: string): MarkdownMapping {
  const { text, positions } = normalizeMarkdownInput(markdown);
  const tokens = marked.lexer(text);
  const mapper = new PositionMapper(positions);
  mapper.blocks(tokens, text, identityPositions(text.length));
  return { tokens, leaves: mapper.leaves, extents: mapper.extents };
}

/** HTML escaping identical to marked's renderer. */
export function escapeMarkdownHtml(html: string, encode: boolean): string {
  const pattern = encode ? /[&<>"']/g : /[<>"']|&(?!(#\d{1,7}|#[Xx][a-fA-F0-9]{1,6}|\w+);)/g;
  return html.replace(pattern, (ch) => HTML_ESCAPES[ch]);
}

const HTML_ESCAPES: Record<string, string> = { "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" };

// marked normalizes line endings before lexing; doing it here keeps
// positions in the lexed text mappable to the input.
function normalizeMarkdownInput(markdown: string): { text: string; positions: number[] } {
  let text = "";
  const positions: number[] = [];
  for (let i = 0; i < markdown.length; i++) {
    if (markdown[i] === "\r" && markdown[i + 1] === "\n") continue;
    text += markdown[i] === "\r" ? "\n" : markdown[i];
    positions.push(i);
  }
  positions.push(markdown.length);
  return { text, positions };
}

function identityPositions(length: number): number[] {
  return Array.from({ length: length + 1 }, (_, i) => i);
}

function fail(message: string): never {
  throw new MarkdownMappingError(message);
}

const NO_EXTENT = -1;

class PositionMapper {
  leaves = new WeakMap<object, MarkdownLeaf>();
  extents = new WeakMap<object, MarkdownExtent>();

  constructor(private input: number[]) {}

  /**
   * Maps block tokens lexed from `text`; `map[i]` is the lexed-input
   * position of `text[i]` (length text.length + 1).
   */
  blocks(tokens: Token[], text: string, map: number[]): MarkdownExtent {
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
            itemExtent.start = this.input[map[itemAt]];
            this.extents.set(item, itemExtent);
            items.push(itemExtent);
            itemCursor = itemAt + item.raw.length;
          }
          extent = merge(this.input[map[at]], items);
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
            this.extents.set(cell, cellExtent);
            cells.push(cellExtent);
            cellCursor = cellAt + cell.text.length;
          }
          extent = merge(this.input[map[at]], cells);
          cursor = at + t.raw.length;
          break;
        }
        case "html":
        case "hr": {
          const at = locate(token.raw);
          extent = { start: this.input[map[at]], min: NO_EXTENT, max: NO_EXTENT };
          cursor = at + token.raw.length;
          break;
        }
        default:
          fail(`unsupported block token ${token.type}`);
      }
      this.extents.set(token, extent);
      extents.push(extent);
    }
    return merge(this.input[map[0]], extents);
  }

  /** Maps consecutive inline tokens lexed from `text` starting at `at`. */
  inlines(tokens: Token[], text: string, map: number[], at: number): MarkdownExtent {
    if (tokens.map((token) => token.raw).join("") !== text) fail("inline tokens do not cover their text");
    let pos = at;
    const extents: MarkdownExtent[] = [];
    for (const token of tokens) {
      let extent: MarkdownExtent;
      switch (token.type) {
        case "text":
          extent = this.textLeaf(token, token.raw, map, pos);
          if (escapeMarkdownHtml(token.raw, false) !== (token as Tokens.Text).text) fail("unexpected text escaping");
          break;
        case "escape": {
          const ch = token.raw.slice(1);
          if (escapeMarkdownHtml(ch, true) !== (token as Tokens.Escape).text) fail("unexpected escape token");
          extent = this.leaf(token, ch, [map[pos + 1]], true);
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
          const offsets = token.type === "link" ? linkLabelOffsets(t.raw, t.text) : delimitedOffsets(t.raw, t.text);
          if (!offsets) fail(`cannot locate ${token.type} text`);
          extent = this.inlines(t.tokens, t.text, offsets.map((offset) => map[pos + offset]), 0);
          extent.start = this.input[map[pos]];
          break;
        }
        case "br":
        case "html":
        case "image":
          extent = { start: this.input[map[pos]], min: NO_EXTENT, max: NO_EXTENT };
          break;
        default:
          fail(`unsupported inline token ${token.type}`);
      }
      this.extents.set(token, extent);
      extents.push(extent);
      pos += token.raw.length;
    }
    return merge(this.input[map[at]], extents);
  }

  private textLeaf(token: Token, text: string, map: number[], at: number): MarkdownExtent {
    return this.leaf(token, text, map.slice(at, at + text.length), false);
  }

  private codeSpan(token: Tokens.Codespan, map: number[], at: number): MarkdownExtent {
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
    return this.leaf(token, inner, map.slice(at + start, at + end), true);
  }

  private codeBlock(token: Tokens.Code, map: number[], at: number): MarkdownExtent {
    const fenced = token.codeBlockStyle !== "indented";
    const body = fenced ? token.raw.indexOf("\n") + 1 : 0;
    if (fenced && body === 0) {
      if (token.text !== "") fail("unexpected fenced code");
      return this.leaf(token, "", [], true);
    }
    const aligned = alignLines(token.text, token.raw.slice(body), map, at + body);
    return this.leaf(token, token.text, aligned.slice(0, token.text.length), true);
  }

  private leaf(token: Token, text: string, positions: number[], encode: boolean): MarkdownExtent {
    const input = positions.map((p) => this.input[p]);
    this.leaves.set(token, { text, positions: input, encode });
    return {
      start: input[0] ?? NO_EXTENT,
      min: input.length ? Math.min(...input) : NO_EXTENT,
      max: input.length ? Math.max(...input) : NO_EXTENT,
    };
  }
}

/** Offsets of emphasis/strikethrough text inside its symmetric delimiters. */
function delimitedOffsets(raw: string, text: string): number[] | undefined {
  const offset = (raw.length - text.length) / 2;
  if (raw.slice(offset, offset + text.length) !== text) return undefined;
  return Array.from({ length: text.length + 1 }, (_, i) => offset + i);
}

/**
 * Offsets of a link label inside its raw link: `[label](…)`, `<url>`, or a
 * bare URL. marked removes backslashes escaping brackets in labels.
 */
function linkLabelOffsets(raw: string, text: string): number[] | undefined {
  let k = raw.startsWith("[") || raw.startsWith("<") ? 1 : 0;
  const offsets: number[] = [];
  for (const ch of text.split("")) {
    if (raw[k] === "\\" && raw[k + 1] === ch && (ch === "[" || ch === "]")) k++;
    if (raw[k] !== ch) return undefined;
    offsets.push(k++);
  }
  offsets.push(k);
  return offsets;
}

/**
 * Maps `text` (derived from `raw` by removing line prefixes such as list
 * indentation or quote markers) to positions: each text line must be a
 * suffix of the corresponding raw line.
 */
function alignLines(text: string, raw: string, map: number[], at: number): number[] {
  const textLines = text.split("\n");
  const rawLines = raw.split("\n");
  if (textLines.length > rawLines.length) fail("derived text has extra lines");
  const result: number[] = [];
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

function merge(start: number, extents: MarkdownExtent[]): MarkdownExtent {
  const visible = extents.filter((extent) => extent.min !== NO_EXTENT);
  return {
    start,
    min: visible.length ? Math.min(...visible.map((e) => e.min)) : NO_EXTENT,
    max: visible.length ? Math.max(...visible.map((e) => e.max)) : NO_EXTENT,
  };
}
