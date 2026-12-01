// Input-side preparation of annotation actions. Applies a highlight/hide
// action to resolved targets (annotationSelection.ts) on top of the
// document's current stored segments and derives one coordinated patch of
// exact expected removals and additions:
//   - same-action coverage is preserved (with its logical IDs); only missing
//     coverage is added, all under one fresh logical ID;
//   - opposite partial ranges are trimmed or split, their surviving pieces
//     keeping their IDs;
//   - an enclosing opposite whole-target segment is removed when applying a
//     narrower action, and a whole-target action removes opposite segments
//     inside its unit (same-action nested segments stay).
// Only the conflicting segments themselves are removed, never every segment
// sharing their ID. The backend remains authoritative for validity.

import type { AnnotationSegmentRef, InfrapadAnnotation, InfrapadBlock } from "./api.js";
import type { AnnotationTarget } from "./annotationSelection.js";

/** One stored segment and its destination (carrying member, or "" for the block envelope). */
export type StoredSegment = AnnotationSegmentRef;

/** Coordinated patch: exact expected removals plus additions. */
export interface AnnotationPatch {
  removals: StoredSegment[];
  additions: StoredSegment[];
}

/** Segments stored on a block's envelopes, in storage order. */
export function blockSegments(block: Pick<InfrapadBlock, "blockNumber" | "record">): StoredSegment[] {
  const segments: StoredSegment[] = (block.record?.annotations ?? []).map((annotation) => ({
    blockNumber: block.blockNumber,
    memberKey: "",
    annotation,
  }));
  for (const item of block.record?.items ?? []) {
    for (const annotation of item.annotations ?? []) {
      segments.push({ blockNumber: block.blockNumber, memberKey: item.key, annotation });
    }
  }
  return segments;
}

/** Record-rooted target path of a stored segment ("" for the whole block). */
export function segmentPath(segment: StoredSegment): string {
  const local = segment.annotation.path ?? "";
  return segment.memberKey ? `/items/@${segment.memberKey}${local}` : local;
}

/**
 * Prepares the patch applying `action` to `targets` with `annotationId` as
 * the logical ID of new segments. An empty patch means the targets are
 * already covered.
 */
export function prepareAnnotationAction(
  blocks: Array<Pick<InfrapadBlock, "blockNumber" | "record">>,
  targets: AnnotationTarget[],
  action: InfrapadAnnotation["action"],
  annotationId: string,
): AnnotationPatch {
  const original = new Map(blocks.map((block) => [block.blockNumber, blockSegments(block)]));
  const working = new Map([...original].map(([n, segments]) => [n, [...segments]]));
  // Whole targets first, outermost first; then ranges.
  const order = (t: AnnotationTarget) => [t.range ? 1 : 0, t.path === "" ? 0 : t.path.split("/").length];
  const sorted = [...targets].sort((a, b) => order(a)[0] - order(b)[0] || order(a)[1] - order(b)[1]);
  for (const target of sorted) {
    const block = blocks.find((b) => b.blockNumber === target.blockNumber);
    const segments = working.get(target.blockNumber);
    if (!block || !segments) continue;
    working.set(target.blockNumber, applyTarget(block, segments, target, action, annotationId));
  }
  const patch: AnnotationPatch = { removals: [], additions: [] };
  for (const [blockNumber, before] of original) {
    const after = working.get(blockNumber)!;
    patch.removals.push(...difference(before, after));
    patch.additions.push(...difference(after, before));
  }
  return patch;
}

function applyTarget(
  block: Pick<InfrapadBlock, "blockNumber" | "record">,
  segments: StoredSegment[],
  target: AnnotationTarget,
  action: InfrapadAnnotation["action"],
  annotationId: string,
): StoredSegment[] {
  const whole = (s: StoredSegment) => !s.annotation.range;
  if (segments.some((s) => whole(s) && s.annotation.action === action && encloses(segmentPath(s), target.path))) {
    return segments;
  }
  // Opposite whole targets enclosing (or equal to) the target.
  let result = segments.filter((s) =>
    !(whole(s) && s.annotation.action !== action && encloses(segmentPath(s), target.path)));
  if (!target.range) {
    // Opposite segments inside the unit.
    result = result.filter((s) => !(s.annotation.action !== action && encloses(target.path, segmentPath(s))));
    return [...result, newSegment(block, target, { id: annotationId, action })];
  }
  const { start, end } = target.range;
  const onSource = (s: StoredSegment) => s.annotation.range && segmentPath(s) === target.path;
  const next: StoredSegment[] = [];
  for (const s of result) {
    const r = s.annotation.range;
    if (!onSource(s) || s.annotation.action === action || !r || r.end <= start || end <= r.start) {
      next.push(s);
      continue;
    }
    // Trim/split the opposite range, keeping its ID and fingerprint.
    if (r.start < start) next.push({ ...s, annotation: { ...s.annotation, range: { ...r, end: start } } });
    if (end < r.end) next.push({ ...s, annotation: { ...s.annotation, range: { ...r, start: end } } });
  }
  const covered = next
    .filter((s) => onSource(s) && s.annotation.action === action)
    .map((s) => s.annotation.range!)
    .sort((a, b) => a.start - b.start);
  let cursor = start;
  for (const r of [...covered, { start: end, end }]) {
    if (r.start > cursor) {
      next.push(newSegment(block, target, {
        id: annotationId,
        action,
        range: { start: cursor, end: Math.min(r.start, end), fingerprint: target.range.fingerprint },
      }));
    }
    cursor = Math.max(cursor, r.end);
    if (cursor >= end) break;
  }
  return next;
}

// Places a new segment on the envelope carrying `target.path`, with its
// envelope-relative path.
function newSegment(
  block: Pick<InfrapadBlock, "blockNumber" | "record">,
  target: AnnotationTarget,
  annotation: Omit<InfrapadAnnotation, "path">,
): StoredSegment {
  const member = block.record?.items ? /^\/items\/@([^/]+)(.*)$/.exec(target.path) : null;
  const path = member ? member[2] : target.path;
  return {
    blockNumber: block.blockNumber,
    memberKey: member ? member[1] : "",
    annotation: { id: annotation.id, action: annotation.action, ...(path ? { path } : {}), ...(annotation.range ? { range: annotation.range } : {}) },
  };
}

/** Whether `outer` is `inner` or one of its ancestors (by path segments). */
function encloses(outer: string, inner: string): boolean {
  return outer === "" || inner === outer || inner.startsWith(outer + "/");
}

/** Segments of `a` not matched one-to-one in `b`. */
function difference(a: StoredSegment[], b: StoredSegment[]): StoredSegment[] {
  const remaining = b.map(segmentKey);
  return a.filter((s) => {
    const i = remaining.indexOf(segmentKey(s));
    if (i < 0) return true;
    remaining.splice(i, 1);
    return false;
  });
}

function segmentKey(s: StoredSegment): string {
  const { id, action, path, range } = s.annotation;
  return JSON.stringify([s.blockNumber, s.memberKey, id, action, path ?? "", range ? [range.start, range.end, range.fingerprint] : null]);
}

/** Fresh logical annotation ID (a random UUID; valid as an identity key). */
export function newAnnotationId(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(16));
  bytes[6] = (bytes[6] & 0x0f) | 0x40;
  bytes[8] = (bytes[8] & 0x3f) | 0x80;
  const hex = Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join("");
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
}
