import { marked } from "marked";
import { describe, expect, it } from "vitest";

import {
  prepareBlockAnnotations,
  renderAnnotatedMarkdown,
  renderAnnotatedText,
  type AnnotatedSurface,
} from "../annotationRendering.js";
import type { InfrapadAnnotation, InfrapadBlockRecord } from "../api.js";
import { MarkdownMappingError } from "../markdownPositions.js";
import { canonicalToPlain, flattenSourceSpans, indexToUtf8Offset, parseSourceMarkup } from "../sourceMarkup.js";

// Mirrors the Slack/Conversation presenter: grouped consecutive authors,
// indented member lines, mapped bodies, and atomic attachment links.
const src = (path: string, text: string, atomic = false) =>
  `<infrapad-source path="${path}"${atomic ? " atomic-annotation" : ""}>${text}</infrapad-source>`;

function member(key: string, author: string | null, body: string, attachments: string[] = []) {
  let out = author === null ? "\n" : `- **${author}** · 2025-01-02 03:05:00 UTC  \n`;
  const parts = body ? [src(`/items/@${key}/content/body`, body)] : [];
  if (attachments.length) {
    parts.push(attachments.map((link) => "- " + src(`/items/@${key}/content/attachments/@url:a`, link, true)).join("\n"));
  }
  for (const line of parts.join("\n\n").split("\n")) out += (line ? "  " + line : "") + "\n";
  return src(`/items/@${key}`, out);
}

const bodies = {
  m1: "Is it **down**? čau `x` [down](https://e.com/d) down",
  m2: "Checking.\n\n```\ncode down\n```",
  m3: "Confirmed.",
};
const conversation =
  member("m1", "Alice", bodies.m1) +
  member("m2", null, bodies.m2, ["https://e.com/i", "https://e.com/i"]) +
  member("m3", "Bob", bodies.m3);

const range = (text: string, start: number, end: number) => ({
  start: indexToUtf8Offset(text, start),
  end: indexToUtf8Offset(text, end),
  fingerprint: "sha256:test",
});

function conversationBlock(annotations: Record<string, InfrapadAnnotation[]>, record: Partial<InfrapadBlockRecord> = {}) {
  return {
    record: {
      ...record,
      items: ["m1", "m2", "m3"].map((key) => ({ key, timestamp: "", content: {}, annotations: annotations[key] })),
    },
    presentation: { cards: [{ markdown: conversation }] },
  };
}

function surface(block: ReturnType<typeof conversationBlock>): AnnotatedSurface {
  const prepared = prepareBlockAnnotations(block);
  expect(prepared.failed).toBe(false);
  return prepared.cards![0].markdown;
}

describe("source mapping", () => {
  it("recovers canonical sources and positions from nested, indented markers", () => {
    const { spans, plain } = parseSourceMarkup(conversation);
    expect(plain).not.toContain("infrapad-source");
    const all = flattenSourceSpans(spans);
    expect(all.map((span) => span.path)).toEqual([
      "/items/@m1", "/items/@m1/content/body",
      "/items/@m2", "/items/@m2/content/body", "/items/@m2/content/attachments/@url:a", "/items/@m2/content/attachments/@url:a",
      "/items/@m3", "/items/@m3/content/body",
    ]);
    const body = all[3];
    expect(body.text).toBe(bodies.m2);
    expect(all[4].atomic).toBe(true);
    // Canonical offsets skip the list indentation added by the presenter.
    const code = bodies.m2.indexOf("code");
    expect(plain.slice(canonicalToPlain(body, code), canonicalToPlain(body, code) + 4)).toBe("code");
    expect(plain.slice(canonicalToPlain(body, code) - 2, canonicalToPlain(body, code))).toBe("  ");
  });

  it("renders unannotated Markdown exactly like the shared pipeline", () => {
    const prepared = surface(conversationBlock({}));
    const html = renderAnnotatedMarkdown(prepared, new Set());
    expect(html).toBe(marked.parse(parseSourceMarkup(conversation).plain, { async: false }));
    expect(html).not.toContain("infrapad-source");
  });
});

describe("annotation rendering", () => {
  it("highlights partial ranges by UTF-8 offsets without breaking formatting", () => {
    const text = bodies.m1;
    const second = text.indexOf("down", text.indexOf("down") + 1);
    const html = renderAnnotatedMarkdown(surface(conversationBlock({ m1: [
      // From inside the bold word across UTF-8, code and into the link label.
      { id: "h1", action: "highlight", path: "/content/body", range: range(text, text.indexOf("own"), second + 2) },
      // Repeated text: only the last occurrence.
      { id: "h2", action: "highlight", path: "/content/body", range: range(text, text.length - 4, text.length) },
    ] })), new Set());
    expect(html).toContain(
      'Is it <strong>d<mark class="infrapad-annotation-mark">own</mark></strong><mark class="infrapad-annotation-mark">? čau </mark>' +
      '<code><mark class="infrapad-annotation-mark">x</mark></code><mark class="infrapad-annotation-mark"> </mark>' +
      '<a href="https://e.com/d"><mark class="infrapad-annotation-mark">do</mark>wn</a> <mark class="infrapad-annotation-mark">down</mark></p>',
    );
  });

  it("collapses hidden units and text with occurrence-local reveal", () => {
    const text = bodies.m1;
    const block = conversationBlock({
      m1: [{ id: "x", action: "hide", path: "/content/body", range: range(text, text.indexOf("*"), text.indexOf("č")) }],
      m2: [{ id: "y", action: "hide", path: "/content/attachments/@url:a" }],
      m3: [{ id: "z", action: "hide" }],
    });
    const prepared = surface(block);
    const [textHide, firstAttachment, secondAttachment, memberHide] = prepared.occurrences;
    expect(prepared.occurrences.map((o) => o.kind)).toEqual(["text", "unit", "unit", "unit"]);

    const hidden = renderAnnotatedMarkdown(prepared, new Set());
    // One inline placeholder replaces the range across bold text.
    expect(hidden).toContain(`Is it <strong><span class="infrapad-annotation-hidden">${toggle(textHide.id, "Hidden text")}</span></strong>čau`);
    expect(hidden.match(/Hidden content/g)).toHaveLength(2);
    expect(hidden).not.toContain("https://e.com/i");
    expect(hidden).toContain(`<li>${hiddenUnit(memberHide.id, "Hidden item")}</li>`);
    expect(hidden).not.toContain("Bob");
    expect(hidden).toContain("Checking.");

    // Revealing one duplicate-key attachment leaves the other hidden.
    const revealed = renderAnnotatedMarkdown(prepared, new Set([textHide.id, firstAttachment.id]));
    expect(revealed).toContain(
      `Is it <strong>${toggle(textHide.id, "Hide text", true)}<span class="infrapad-annotation-revealed">down</span></strong>` +
      '<span class="infrapad-annotation-revealed">? </span>čau',
    );
    expect(revealed).toContain(toggle(firstAttachment.id, "Hide again", true));
    expect(revealed.match(/https:\/\/e\.com\/i/g)).toHaveLength(2); // href + label of one link
    expect(revealed).toContain(toggle(secondAttachment.id, "Hidden content"));
  });

  it("wraps mapped field values", () => {
    const field = parseSourceMarkup(src("/content/id", "Q1"));
    const html = renderAnnotatedText({
      ...field,
      spans: field.spans,
      occurrences: [{ id: "o", annotationId: "h", action: "highlight", kind: "unit", start: 0, end: 2, label: "" }],
    }, new Set());
    expect(html).toBe('<span class="infrapad-annotation-unit infrapad-annotation-unit--highlight"><span class="infrapad-annotation-label">Highlighted</span>Q1</span>');
  });

  it("reports annotations that cannot be rendered, keeping whole-block effects", () => {
    const blockEffect = [{ id: "b", action: "highlight" as const }];
    const failing: Record<string, InfrapadAnnotation[]>[] = [
      { m2: [{ id: "r", action: "hide", path: "/content/attachments/@url:a", range: { start: 0, end: 1, fingerprint: "" } }] },
      { m1: [{ id: "m", action: "hide", path: "/content/missing" }] },
      { m1: [{ id: "u", action: "hide", path: "/content/body", range: { start: 17, end: 18, fingerprint: "" } }] }, // inside "č"
    ];
    for (const annotations of failing) {
      const prepared = prepareBlockAnnotations(conversationBlock(annotations, { annotations: blockEffect }));
      expect(prepared).toEqual({ block: { annotationId: "b", action: "highlight" }, failed: true });
    }
    const malformed = prepareBlockAnnotations({ ...conversationBlock({ m1: [{ id: "h", action: "highlight" }] }), presentation: { cards: [{ markdown: "<infrapad-source>" }] } });
    expect(malformed.failed).toBe(true);
    // Without annotations, malformed markup silently uses the Markdown body.
    expect(prepareBlockAnnotations({ record: {}, presentation: { cards: [{ markdown: "</infrapad-source>" }] } })).toEqual({ failed: false });

    // Positions that cannot be recovered fail instead of guessing.
    const table = parseSourceMarkup(src("/content/text", "| a \\| b |\n|---|\n| c |"));
    expect(() => renderAnnotatedMarkdown({
      ...table,
      occurrences: [{ id: "o", annotationId: "h", action: "highlight", kind: "text", start: 2, end: 3, label: "" }],
    }, new Set())).toThrow(MarkdownMappingError);
  });
});

function toggle(id: string, label: string, expanded = false) {
  return `<button type="button" class="infrapad-annotation-toggle" data-infrapad-reveal="${id}" aria-expanded="${expanded}">${label}</button>`;
}

function hiddenUnit(id: string, label: string) {
  return `<div class="infrapad-annotation-unit infrapad-annotation-unit--hidden">${toggle(id, label)}</div>`;
}
