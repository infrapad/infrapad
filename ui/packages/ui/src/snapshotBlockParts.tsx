// Parts shared by stored query snapshot blocks (Prometheus/TimeSeriesChart,
// Loki/Logs): the always-visible query expression and the optional Markdown
// description.

import { useMemo } from "react";

import type { BlockRenderPlan } from "./annotationPlan.js";
import { renderSurfaceHtml, SafeMarkdown, useLocalReveal } from "./Presentation.js";

/** The query expression as selectable, whitespace-preserving code. */
export function QueryExpression({ expression }: { expression: string }) {
  return (
    <pre className="infrapad-snapshot-expression" aria-label="Query expression">
      <code>{expression}</code>
    </pre>
  );
}

/**
 * The optional Markdown description (`content.text`); nothing when empty.
 * When the block's presentation plan exposes the description (server-side
 * `Present` mapping it to /content/text), it renders through the shared
 * annotation machinery — mapped text spans, highlights, and occurrence-local
 * reversible hides — from the same plan used for selection capture. Plain
 * sanitized Markdown otherwise.
 */
export function SnapshotDescription({ text, plan }: { text?: string; plan?: BlockRenderPlan }) {
  const card = plan?.cards?.[0];
  const { revealed, containerProps } = useLocalReveal();
  const html = useMemo(
    () => (card ? renderSurfaceHtml(plan!, card.markdown, revealed) : undefined),
    [plan, card, revealed],
  );
  if (html !== undefined) {
    if (!html) return null;
    return (
      <div className="infrapad-snapshot-description" {...containerProps}>
        <div className="infrapad-markdown-content" dangerouslySetInnerHTML={{ __html: html }} />
      </div>
    );
  }
  if (!text?.trim()) return null;
  return (
    <div className="infrapad-snapshot-description">
      <SafeMarkdown text={text} />
    </div>
  );
}
