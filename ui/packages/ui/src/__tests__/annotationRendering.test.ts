import { marked } from "marked";
import { describe, expect, it } from "vitest";

import { planBlockAnnotations, type BlockRenderPlan, type SurfacePlan } from "../annotationPlan.js";
import { renderPlannedSurface } from "../annotationRendering.js";
import type { InfrapadAnnotation, InfrapadBlockRecord, InfrapadPresentation } from "../api.js";
import { MarkupProvenance } from "../markupProvenance.js";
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
    blockNumber: 1,
    record: {
      ...record,
      items: ["m1", "m2", "m3"].map((key) => ({ key, timestamp: "", content: {}, annotations: annotations[key] })),
    },
    presentation: { cards: [{ markdown: conversation }] },
  };
}

function textBlock(markdown: string, annotations: InfrapadAnnotation[] = []) {
  return { blockNumber: 1, record: { content: {}, annotations }, presentation: { cards: [{ markdown: src("/content/text", markdown) }] } };
}

function plan(block: { blockNumber?: number; record: InfrapadBlockRecord; presentation: InfrapadPresentation }): BlockRenderPlan {
  const prepared = planBlockAnnotations({ blockNumber: 1, ...block });
  expect(prepared.failed).toBe(false);
  return prepared;
}

function render(prepared: BlockRenderPlan, revealed: Iterable<string> = [], surface?: SurfacePlan): string {
  return renderPlannedSurface(prepared, surface ?? prepared.cards![0].markdown, new Set(revealed), new MarkupProvenance());
}

// Host markup as the reader sees it: no authenticity tokens, mapped text
// spans unwrapped.
function visible(html: string): string {
  return html.replace(/ data-infrapad-authenticity="[^"]*"/g, "").replace(/<span data-infrapad-leaf-id="[^"]*">([^<]*)<\/span>/g, "$1");
}

// Every mapped span of the HTML with its text.
function mappedSpans(html: string): Array<{ id: string; html: string }> {
  return [...html.matchAll(/<span data-infrapad-leaf-id="([^"]*)" data-infrapad-authenticity="[^"]*">([^<]*)<\/span>/g)]
    .map(([, id, text]) => ({ id, html: text }));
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

  it("renders unannotated Markdown like the shared pipeline, with provenance for its text", () => {
    const prepared = plan(conversationBlock({}));
    const plain = prepared.surfaces.get("c0.markdown")!.plain;
    const html = render(prepared);
    expect(visible(html)).toBe(marked.parse(plain, { async: false }));
    expect(html).not.toContain("infrapad-source");

    const spans = mappedSpans(html);
    expect(spans.map((span) => span.id)).toEqual([...prepared.textLeaves.keys()]);
    for (const { id, html: spanHtml } of spans) {
      const leaf = prepared.textLeaves.get(id)!;
      expect(spanHtml).toBe(leaf.text.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;"));
      for (const m of leaf.mappings) {
        expect(leaf.text.slice(m.renderedStart, m.renderedEnd)).toBe(plain.slice(m.markdownStart, m.markdownEnd));
      }
    }
    // Syntax and link destinations have no provenance.
    const texts = [...prepared.textLeaves.values()].map((leaf) => leaf.text);
    expect(texts).toContain("Alice");
    expect(texts.join("")).not.toContain("**");
    expect(texts.join("")).not.toContain("https://e.com/d");
  });

  it("maps escapes, code normalization, and line breaks to their complete spelling", () => {
    const markdown = "a \\*b\\* `x\ny`\r\nc\n\n- item\n\n  ```\n  code\n    more\n  ```\n";
    const prepared = plan(textBlock(markdown));
    const leaves = [...prepared.textLeaves.values()];
    const spelled = (text: string) => leaves.flatMap((leaf) => leaf.mappings
      .filter((m) => leaf.text.slice(m.renderedStart, m.renderedEnd) === text)
      .map((m) => markdown.slice(m.markdownStart, m.markdownEnd)));
    expect(spelled("*")).toEqual(["\\*", "\\*"]);
    expect(spelled("\n")).toContain("\r\n");
    // Code span newline folded to a space; code block without its indentation.
    const codespan = leaves.find((leaf) => leaf.text === "x y")!;
    expect(codespan.mappings).toEqual([{ renderedStart: 0, renderedEnd: 3, markdownStart: markdown.indexOf("x\ny"), markdownEnd: markdown.indexOf("x\ny") + 3 }]);
    const code = leaves.find((leaf) => leaf.text === "code\n  more")!;
    expect(code.mappings.map((m) => markdown.slice(m.markdownStart, m.markdownEnd))).toEqual(["code\n", "  more"]);
  });

  it("renders a plan repeatedly with identical output", () => {
    const markdown = "- [ ] open\n\n- [x] done\n";
    const prepared = plan(textBlock(markdown, [{ id: "h", action: "hide", path: "/content/text", range: range(markdown, 6, 10) }]));
    const [occurrence] = prepared.occurrences.keys();
    const first = visible(render(prepared));
    render(prepared, [occurrence]);
    expect(visible(render(prepared))).toBe(first);
    expect(first.match(/type="checkbox"/g)).toHaveLength(2);
  });
});

describe("annotation rendering", () => {
  it("highlights partial ranges by UTF-8 offsets without breaking formatting", () => {
    const text = bodies.m1;
    const second = text.indexOf("down", text.indexOf("down") + 1);
    const html = withoutMenus(visible(render(plan(conversationBlock({ m1: [
      // From inside the bold word across UTF-8, code and into the link label.
      { id: "h1", action: "highlight", path: "/content/body", range: range(text, text.indexOf("own"), second + 2) },
      // Repeated text: only the last occurrence.
      { id: "h2", action: "highlight", path: "/content/body", range: range(text, text.length - 4, text.length) },
    ] })))));
    expect(html).toContain(
      'Is it <strong>d<mark class="infrapad-annotation-mark">own</mark></strong><mark class="infrapad-annotation-mark">? čau </mark>' +
      '<code><mark class="infrapad-annotation-mark">x</mark></code><mark class="infrapad-annotation-mark"> </mark>' +
      '<a href="https://e.com/d"><mark class="infrapad-annotation-mark">do</mark>wn</a> <mark class="infrapad-annotation-mark">down</mark></p>',
    );
  });

  it("keeps annotation wrappers outside mapped text spans", () => {
    const text = bodies.m1;
    const prepared = plan(conversationBlock({ m1: [{ id: "h", action: "highlight", path: "/content/body", range: range(text, 0, 5) }] }));
    const html = render(prepared);
    const [mark] = mappedSpans(html.slice(html.indexOf("<mark")));
    expect(prepared.textLeaves.get(mark.id)!.text).toBe("Is it");
    expect(withoutMenus(html)).toMatch(/<mark class="infrapad-annotation-mark" data-infrapad-authenticity="[^"]*"><span data-infrapad-leaf-id=/);
  });

  it("collapses hidden units and text with occurrence-local reveal", () => {
    const text = bodies.m1;
    const prepared = plan(conversationBlock({
      m1: [{ id: "x", action: "hide", path: "/content/body", range: range(text, text.indexOf("*"), text.indexOf("č")) }],
      m2: [{ id: "y", action: "hide", path: "/content/attachments/@url:a" }],
      m3: [{ id: "z", action: "hide" }],
    }));
    const occurrences = [...prepared.occurrences.values()];
    const [textHide, firstAttachment, secondAttachment, memberHide] = occurrences;
    expect(occurrences.map((o) => o.kind)).toEqual(["text", "unit", "unit", "unit"]);

    const hidden = visible(render(prepared));
    // One inline placeholder replaces the range across bold text.
    expect(hidden).toContain(`Is it <strong><span class="infrapad-annotation-hidden">${toggle(textHide.id, "Hidden text")}</span></strong>čau`);
    expect(hidden.match(/Hidden content/g)).toHaveLength(2);
    expect(hidden).not.toContain("https://e.com/i");
    expect(hidden).toContain(`<li>${hiddenUnit(memberHide.id, "Hidden item")}</li>`);
    expect(hidden).not.toContain("Bob");
    expect(hidden).toContain("Checking.");

    // Revealing one duplicate-key attachment leaves the other hidden.
    const revealed = visible(render(prepared, [textHide.id, firstAttachment.id]));
    expect(revealed).toContain(
      `Is it <strong>${toggle(textHide.id, "Hide text", true)}<span class="infrapad-annotation-revealed">down</span></strong>` +
      '<span class="infrapad-annotation-revealed">? </span>čau',
    );
    expect(revealed).toContain(toggle(firstAttachment.id, "Hide again", true));
    expect(revealed.match(/https:\/\/e\.com\/i/g)).toHaveLength(2); // href + label of one link
    expect(revealed).toContain(toggle(secondAttachment.id, "Hidden content"));
  });

  it("combines consecutive hidden members of one annotation, preserving the revealed list", () => {
    const keys = ["m1", "m2", "m3", "m4", "m5"];
    const prepared = plan({
      record: { items: keys.map((key, i) => ({
        key, timestamp: "", content: {},
        annotations: [{ id: i < 2 ? key : "run", action: i === 1 ? "highlight" : "hide" }],
      })) },
      presentation: { cards: [{ markdown: keys.map((key) => member(key, key, `Evidence ${key}`)).join("") }] },
    });
    const hidden = visible(render(prepared));
    expect(hidden.match(/<li>/g)).toHaveLength(3); // Not five bullets with empty hidden items.
    expect(hidden.match(/Hidden item/g)).toHaveLength(2);
    expect(hidden).toContain("Hidden items (3)");
    expect(hidden).toContain("Evidence m2");
    expect(hidden).not.toContain("Evidence m3");
    const run = [...prepared.occurrences.values()].find((o) => o.itemCount === 3)!;
    const revealed = visible(render(prepared, [run.id]));
    expect(revealed.match(/<li>/g)).toHaveLength(5);
    for (const key of keys.slice(1)) expect(revealed).toContain(`Evidence ${key}`);
    expect(revealed).not.toContain("Evidence m1"); // Separate annotation stays collapsed.
    expect(revealed.match(/Hide again/g)).toHaveLength(1);
    expect(visible(render(prepared))).toBe(hidden);
  });

  it("combines same-author members but keeps nonconsecutive runs and distinct annotations independent", () => {
    const prepared = plan(conversationBlock({
      m1: [{ id: "run", action: "hide" }],
      m2: [{ id: "run", action: "hide" }],
      m3: [{ id: "other", action: "hide" }],
    }));
    const hidden = visible(render(prepared));
    expect(hidden).toContain("Hidden items (2)");
    const run = [...prepared.occurrences.values()].find((o) => o.itemCount === 2)!;
    const revealed = visible(render(prepared, [run.id]));
    expect(revealed).toContain("Alice");
    expect(revealed).toContain("Checking.");
    expect(revealed).not.toContain("Bob");
    expect(revealed).toContain("Hidden item");

    const separated = plan(conversationBlock({
      m1: [{ id: "same", action: "hide" }],
      m3: [{ id: "same", action: "hide" }],
    }));
    expect([...separated.occurrences.values()].every((o) => !o.itemCount)).toBe(true);
    expect(visible(render(separated))).toContain("Checking.");
  });

  it("associates every occurrence with its exact stored segments", () => {
    const text = bodies.m1;
    const highlight: InfrapadAnnotation = { id: "h", action: "highlight", path: "/content/body", range: range(text, text.indexOf("own"), text.indexOf("č")) };
    const attachment: InfrapadAnnotation = { id: "y", action: "hide", path: "/content/attachments/@url:a" };
    const prepared = plan({ ...conversationBlock({ m1: [highlight], m2: [attachment] }), blockNumber: 4 });
    const [highlighted, first, second] = [...prepared.occurrences.values()];
    // Formatting fragments of one stored segment share its occurrence and
    // one keyboard trigger per inline context.
    expect(highlighted.segments).toEqual([{ blockNumber: 4, memberKey: "m1", annotation: highlight }]);
    const html = render(prepared);
    const marks = [...html.matchAll(/<mark [^>]*>/g)].map(([m]) => m);
    expect(marks.length).toBeGreaterThan(1);
    expect(marks.every((m) => m.includes(`data-infrapad-annotation-menu="${highlighted.id}"`))).toBe(true);
    const triggers = [...html.matchAll(/<button [^>]*infrapad-annotation-menu-trigger--text[^>]*>/g)].map(([b]) => b);
    expect(triggers).toHaveLength(1);
    expect(triggers[0]).toContain(`data-infrapad-annotation-menu="${highlighted.id}"`);
    expect(html.indexOf(triggers[0])).toBeLessThan(html.indexOf(marks[0]));
    // Repeated rendering of one stored segment (duplicate atomic key): local
    // occurrences, the same exact segment.
    expect(first.id).not.toBe(second.id);
    expect(first.segments).toEqual([{ blockNumber: 4, memberKey: "m2", annotation: attachment }]);
    expect(second.segments).toEqual(first.segments);

    // A grouped hidden run keeps every constituent segment, in order.
    const run = plan(conversationBlock({
      m1: [{ id: "run", action: "hide" }],
      m2: [{ id: "run", action: "hide" }],
    }));
    const [grouped] = [...run.occurrences.values()];
    expect(grouped.itemCount).toBe(2);
    expect(grouped.segments.map((s) => s.memberKey)).toEqual(["m1", "m2"]);
    expect(render(run)).toContain(`data-infrapad-annotation-menu="${grouped.id}"`);
  });

  it("wraps mapped field values", () => {
    const prepared = plan({
      record: { content: {}, annotations: [{ id: "h", action: "highlight", path: "/content/id" }] },
      presentation: { cards: [{ fields: [{ label: "Incident", value: src("/content/id", "Q1") }, { label: "Other", value: "a <b>" }] }] },
    });
    const [highlighted, other] = prepared.cards![0].fields;
    expect(visible(render(prepared, [], highlighted))).toBe(
      '<span class="infrapad-annotation-unit infrapad-annotation-unit--highlight"><button type="button" class="infrapad-annotation-label" ' +
      `data-infrapad-annotation-menu="${[...prepared.occurrences.keys()][0]}" aria-haspopup="dialog">Highlighted</button>Q1</span>`,
    );
    // Unannotated plain text is literal and still mapped.
    const html = render(prepared, [], other);
    const [span] = mappedSpans(html);
    expect(visible(html)).toBe("a &lt;b&gt;");
    expect(prepared.textLeaves.get(span.id)).toEqual({
      surfaceId: "c0.f1",
      text: "a <b>",
      mappings: [{ renderedStart: 0, renderedEnd: 5, markdownStart: 0, markdownEnd: 5 }],
    });
  });

  it("reports annotations that cannot be rendered, keeping whole-block effects", () => {
    const blockEffect = [{ id: "b", action: "highlight" as const }];
    const failing: Record<string, InfrapadAnnotation[]>[] = [
      { m2: [{ id: "r", action: "hide", path: "/content/attachments/@url:a", range: { start: 0, end: 1, fingerprint: "" } }] },
      { m1: [{ id: "m", action: "hide", path: "/content/missing" }] },
      { m1: [{ id: "u", action: "hide", path: "/content/body", range: { start: 17, end: 18, fingerprint: "" } }] }, // inside "č"
    ];
    for (const annotations of failing) {
      const prepared = planBlockAnnotations(conversationBlock(annotations, { annotations: blockEffect }));
      expect(prepared).toMatchObject({ block: { annotationId: "b", action: "highlight" }, failed: true });
      expect(prepared.cards).toBeUndefined();
    }
    const malformed = planBlockAnnotations({ ...conversationBlock({ m1: [{ id: "h", action: "highlight" }] }), presentation: { cards: [{ markdown: "<infrapad-source>" }] } });
    expect(malformed.failed).toBe(true);
    // Without annotations, malformed markup silently uses the Markdown body.
    const unmarked = planBlockAnnotations({ blockNumber: 1, record: {}, presentation: { cards: [{ markdown: "</infrapad-source>" }] } });
    expect(unmarked.cards).toBeUndefined();
    expect(unmarked.failed).toBe(false);

    // Positions that cannot be recovered fail instead of guessing...
    const table = "| a \\| b |\n|---|\n| c |";
    const unmappable = planBlockAnnotations(textBlock(table, [{ id: "h", action: "highlight", path: "/content/text", range: range(table, 2, 3) }]));
    expect(unmappable.failed).toBe(true);
    expect(unmappable.cards).toBeUndefined();
    // ...and unannotated Markdown is rendered without provenance.
    const unmapped = plan(textBlock(table));
    expect(unmapped.cards![0].markdown.tokens).toBeUndefined();
    expect(unmapped.textLeaves.size).toBe(0);
    expect(render(unmapped)).toBe(marked.parse(table, { async: false }));
  });
});

// Reveal control with its adjacent annotation menu trigger.
function toggle(id: string, label: string, expanded = false) {
  return `<button type="button" class="infrapad-annotation-toggle" data-infrapad-reveal="${id}" aria-expanded="${expanded}">${label}</button>` +
    `<button type="button" class="infrapad-annotation-menu-trigger" data-infrapad-annotation-menu="${id}" aria-haspopup="dialog" aria-label="Hide annotation options">⋯</button>`;
}

// Highlight markup without its menu triggers and metadata.
function withoutMenus(html: string): string {
  return html
    .replace(/<button type="button" class="infrapad-annotation-menu-trigger infrapad-annotation-menu-trigger--text"[^>]*><\/button>/g, "")
    .replace(/ data-infrapad-annotation-menu="[^"]*"/g, "");
}

function hiddenUnit(id: string, label: string) {
  return `<div class="infrapad-annotation-unit infrapad-annotation-unit--hidden">${toggle(id, label)}</div>`;
}
