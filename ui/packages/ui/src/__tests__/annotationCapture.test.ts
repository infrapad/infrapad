import { createHash } from "node:crypto";

import { describe, expect, it } from "vitest";

import { prepareAnnotationAction } from "../annotationActions.js";
import { planBlockAnnotations, type BlockRenderPlan } from "../annotationPlan.js";
import {
  projectBlockSelection,
  promoteBlockSelection,
  type BlockRangeCapture,
  type LeafSelection,
} from "../annotationSelection.js";
import type { InfrapadAnnotation, InfrapadBlockRecord } from "../api.js";
import { flattenSourceSpans } from "../sourceMarkup.js";

/** Complete-source fingerprint as the server emits it; the UI copies it unchanged. */
const fingerprintOf = (text: string) => "sha256:" + createHash("sha256").update(text).digest("hex");

const src = (path: string, text: string, atomic = false, fingerprint?: string) =>
  `<infrapad-source path="${path}"${atomic ? " atomic-annotation" : ""}${fingerprint ? ` fingerprint="${fingerprint}"` : ""}>${text}</infrapad-source>`;

// Slack-like grouped presentation: author/timestamp decorations inside the
// member mapping, mapped bodies, and atomic attachment links.
function member(key: string, author: string, body: string, attachments: string[] = []) {
  let out = `- **${author}** · 03:05  \n`;
  const parts = [src(`/items/@${key}/content/body`, body, false, fingerprintOf(body))];
  if (attachments.length) {
    parts.push(attachments.map((link) => "- " + src(`/items/@${key}/content/attachments/@url:a`, link, true)).join("\n"));
  }
  for (const line of parts.join("\n\n").split("\n")) out += (line ? "  " + line : "") + "\n";
  return src(`/items/@${key}`, out);
}

const bodies = {
  m1: "Is it **down**? čau \\* 😀 end",
  m2: "Checking.",
  m3: "Confirmed <b>bold</b> ![img](https://e.com/i.png) tail.",
};

function conversation(annotations: Record<string, InfrapadAnnotation[]> = {}) {
  return {
    blockNumber: 7,
    record: { items: (["m1", "m2", "m3"] as const).map((key) => ({ key, timestamp: "", content: {}, annotations: annotations[key] })) },
    presentation: {
      cards: [{ markdown: member("m1", "Alice", bodies.m1) + member("m2", "Bob", bodies.m2, ["https://e.com/x", "https://e.com/x"]) + member("m3", "Bob", bodies.m3) }],
    },
  };
}

const plan = planBlockAnnotations(conversation());
const surface = plan.surfaces.get("c0.markdown")!;
const span = (path: string) => flattenSourceSpans(surface.spans).find((s) => s.path === path)!;

/** Leaf selections covering marker-free positions [start, end) of the surface. */
function select(p: BlockRenderPlan, start: number, end: number, rendered?: Set<string>): BlockRangeCapture {
  const leaves: LeafSelection[] = [];
  for (const [leafId, leaf] of p.textLeaves) {
    if (rendered && !rendered.has(leafId)) continue;
    let from = Infinity;
    let to = -Infinity;
    for (const m of leaf.mappings) {
      const s = Math.max(start, m.markdownStart);
      const e = Math.min(end, m.markdownEnd);
      if (s >= e) continue;
      const literal = m.renderedEnd - m.renderedStart === m.markdownEnd - m.markdownStart;
      from = Math.min(from, literal ? m.renderedStart + s - m.markdownStart : m.renderedStart);
      to = Math.max(to, literal ? m.renderedStart + e - m.markdownStart : m.renderedEnd);
    }
    if (from < to) leaves.push({ leafId, start: from, end: to });
  }
  return { enclosed: false, leaves, rendered: rendered ?? new Set(p.textLeaves.keys()), unmapped: false };
}

function resolve(start: number, end: number, rendered?: Set<string>, p = plan) {
  const capture = select(p, start, end, rendered);
  return promoteBlockSelection(7, p, capture, projectBlockSelection(p, capture));
}

/** Marker-free range of `needle` inside the span at `path`. */
function at(path: string, needle: string, length = needle.length) {
  const s = span(path);
  const start = s.start + s.text.indexOf(needle);
  return [start, start + length] as const;
}

const bytes = (text: string, needle: string) => {
  const start = Buffer.byteLength(text.slice(0, text.indexOf(needle)));
  return { start, end: start + Buffer.byteLength(needle) };
};

describe("selection projection and promotion", () => {
  it("maps a partial selection across emphasis to one canonical UTF-8 range", () => {
    const [start] = at("/items/@m1/content/body", "it");
    const [, end] = at("/items/@m1/content/body", "čau");
    expect(resolve(start, end)).toEqual({
      targets: [{
        blockNumber: 7,
        path: "/items/@m1/content/body",
        range: { ...bytes(bodies.m1, "it **down**? čau"), fingerprint: fingerprintOf(bodies.m1) },
      }],
      skipped: false,
    });
  });

  it("copies the plan's supplied fingerprint into partial ranges unchanged", () => {
    const [start] = at("/items/@m2/content/body", "Check");
    const { targets } = resolve(start, start + "Check".length);
    expect(targets).toHaveLength(1);
    expect(targets[0].range).toMatchObject({ ...bytes(bodies.m2, "Check"), fingerprint: fingerprintOf(bodies.m2) });
  });

  it("maps indivisible escapes to their whole spelling and keeps surrogate pairs intact", () => {
    const body = span("/items/@m1/content/body");
    const star = body.start + body.text.indexOf("\\*") + 1; // the rendered "*" only
    expect(resolve(star, star + 1).targets[0].range).toMatchObject(bytes(bodies.m1, "\\*"));
    const emoji = body.start + body.text.indexOf("😀");
    expect(resolve(emoji + 1, emoji + 2).targets[0].range).toMatchObject(bytes(bodies.m1, "😀"));
  });

  it("promotes completely selected rendered sources and members to whole targets", () => {
    const body = span("/items/@m1/content/body");
    expect(resolve(body.start, body.end).targets).toEqual([{ blockNumber: 7, path: "/items/@m1/content/body" }]);
    const m2 = span("/items/@m2");
    expect(resolve(m2.start, m2.end)).toEqual({ targets: [{ blockNumber: 7, path: "/items/@m2" }], skipped: false });
  });

  it("does not treat collapsed evidence as complete coverage", () => {
    const body = span("/items/@m1/content/body");
    const [hiddenStart, hiddenEnd] = at("/items/@m1/content/body", "down");
    const rendered = new Set([...plan.textLeaves].filter(([, leaf]) =>
      !leaf.mappings.some((m) => m.markdownStart < hiddenEnd && hiddenStart < m.markdownEnd)).map(([id]) => id));
    const { targets } = resolve(body.start, body.end, rendered);
    expect(targets.map((t) => t.range && [t.range.start, t.range.end])).toEqual([
      [0, Buffer.byteLength("Is it ")],
      [Buffer.byteLength("Is it **down**"), Buffer.byteLength(bodies.m1)],
    ]);
  });

  it("does not promote sources containing content without provenance", () => {
    const body = span("/items/@m3/content/body");
    const { targets } = resolve(body.start, body.end);
    expect(targets.length).toBeGreaterThan(0);
    expect(targets.every((t) => t.range)).toBe(true);
  });

  it("targets a whole atomic unit when touched, once for duplicate keys", () => {
    const attachment = flattenSourceSpans(surface.spans).filter((s) => s.atomic);
    expect(attachment).toHaveLength(2);
    const { targets } = resolve(attachment[0].start + 2, attachment[1].start + 3);
    expect(targets).toEqual([{ blockNumber: 7, path: "/items/@m2/content/attachments/@url:a" }]);
  });

  it("reports unselected decorations of partially selected members as skipped", () => {
    const [, end] = at("/items/@m1/content/body", "Is");
    const result = resolve(span("/items/@m1").start, end);
    expect(result.skipped).toBe(true);
    expect(result.targets).toEqual([expect.objectContaining({ path: "/items/@m1/content/body" })]);
  });
});

const fp = "sha256:x";
const textSegment = (id: string, action: InfrapadAnnotation["action"], start: number, end: number): InfrapadAnnotation =>
  ({ id, action, path: "/content/body", range: { start, end, fingerprint: fp } });

function blocks(m1: InfrapadAnnotation[], envelope: InfrapadAnnotation[] = [], other: InfrapadAnnotation[] = []) {
  const record = (annotations: InfrapadAnnotation[], items: InfrapadAnnotation[]): InfrapadBlockRecord =>
    ({ annotations, items: [{ key: "m1", timestamp: "", content: {}, annotations: items }, { key: "m2", timestamp: "", content: {} }] });
  return [
    { blockNumber: 1, record: record(envelope, m1) },
    { blockNumber: 2, record: record(other, []) },
  ];
}

const rangeTarget = (start: number, end: number) =>
  ({ blockNumber: 1, path: "/items/@m1/content/body", range: { start, end, fingerprint: fp } });

describe("action preparation", () => {
  it("is a no-op when same-action coverage exists", () => {
    const current = blocks([textSegment("h", "highlight", 0, 10)]);
    expect(prepareAnnotationAction(current, [rangeTarget(2, 5)], "highlight", "new")).toEqual({ removals: [], additions: [] });
    const hidden = blocks([], [{ id: "b", action: "hide" }]);
    expect(prepareAnnotationAction(hidden, [rangeTarget(2, 5), { blockNumber: 1, path: "/items/@m1" }], "hide", "new"))
      .toEqual({ removals: [], additions: [] });
  });

  it("adds only missing coverage under the fresh ID", () => {
    const current = blocks([textSegment("h", "highlight", 4, 8)]);
    expect(prepareAnnotationAction(current, [rangeTarget(2, 10)], "highlight", "new")).toEqual({
      removals: [],
      additions: [
        { blockNumber: 1, memberKey: "m1", annotation: textSegment("new", "highlight", 2, 4) },
        { blockNumber: 1, memberKey: "m1", annotation: textSegment("new", "highlight", 8, 10) },
      ],
    });
  });

  it("splits and trims opposite ranges, keeping their IDs", () => {
    const current = blocks([textSegment("h", "highlight", 0, 10), textSegment("g", "highlight", 12, 20)]);
    const patch = prepareAnnotationAction(current, [rangeTarget(3, 15)], "hide", "new");
    expect(patch.removals.map((s) => s.annotation)).toEqual([textSegment("h", "highlight", 0, 10), textSegment("g", "highlight", 12, 20)]);
    expect(patch.additions.map((s) => s.annotation)).toEqual([
      textSegment("h", "highlight", 0, 3),
      textSegment("g", "highlight", 15, 20),
      textSegment("new", "hide", 3, 15),
    ]);
  });

  it("removes only the enclosing opposite whole segment, not its logical siblings", () => {
    const current = blocks([], [{ id: "w", action: "hide" }], [{ id: "w", action: "hide" }]);
    const patch = prepareAnnotationAction(current, [rangeTarget(1, 2)], "highlight", "new");
    expect(patch.removals).toEqual([{ blockNumber: 1, memberKey: "", annotation: { id: "w", action: "hide" } }]);
    expect(patch.additions).toEqual([{ blockNumber: 1, memberKey: "m1", annotation: textSegment("new", "highlight", 1, 2) }]);
  });

  it("whole-unit actions replace opposite nested segments and keep same-action ones", () => {
    const current = blocks([textSegment("h", "highlight", 0, 3), textSegment("x", "hide", 5, 8), { id: "s", action: "hide", path: "/content/title" }]);
    const patch = prepareAnnotationAction(current, [{ blockNumber: 1, path: "/items/@m1" }, { blockNumber: 2, path: "" }], "hide", "new");
    expect(patch.removals.map((s) => s.annotation.id)).toEqual(["h"]);
    expect(patch.additions).toEqual([
      { blockNumber: 1, memberKey: "m1", annotation: { id: "new", action: "hide" } },
      { blockNumber: 2, memberKey: "", annotation: { id: "new", action: "hide" } },
    ]);
  });
});

it("keeps selection fingerprints bound to their originating plan", () => {
  // Fingerprints and coordinates come from the same plan; a selection is
  // never re-resolved against a newer one (see AnnotationAuthoring).
  const [start] = at("/items/@m1/content/body", "Is");
  const capture = select(plan, start, start + 2);
  const { targets } = promoteBlockSelection(7, plan, capture, projectBlockSelection(plan, capture));
  expect(planBlockAnnotations(conversation())).not.toBe(plan);
  expect(targets[0].range!.fingerprint).toBe(fingerprintOf(bodies.m1));
});
