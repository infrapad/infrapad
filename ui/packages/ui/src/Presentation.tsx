// Host-owned declarative presentation primitives: fixed cards (title →
// Markdown → labeled fields → labeled links) and the shared sanitized
// Markdown renderer used for both card Markdown and fallback block bodies.
// Card Markdown and field values carry host source mappings, rendered with
// their annotations (annotationRendering.ts).
// Components accept presentation/Markdown data only, never
// integration-specific content schemas.

import {
  Alert,
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  List,
  ListItem,
  Title,
} from "@patternfly/react-core";
import DOMPurify from "dompurify";
import type { DOMPurify as DOMPurifyInstance } from "dompurify";
import { marked } from "marked";
import { useCallback, useLayoutEffect, useMemo, useRef, useState } from "react";
import type { MouseEvent } from "react";

import { prepareBlockAnnotations, renderAnnotatedMarkdown, renderAnnotatedText } from "./annotationRendering.js";
import type { InfrapadBlock, InfrapadCard } from "./api.js";
import { MarkdownMappingError } from "./markdownPositions.js";

/**
 * Renders a block through the host presentation path: nonempty
 * server-provided cards with their source annotations, otherwise the
 * server-rendered Markdown body. Annotations that cannot be rendered safely
 * fall back to the Markdown body with a warning. Whole-block effects are
 * applied by the block frame, not here.
 */
export function BlockPresentation({ block }: { block: Pick<InfrapadBlock, "presentation" | "markdown" | "record"> }) {
  const blockAnnotations = useMemo(() => prepareBlockAnnotations(block), [block.record, block.presentation]);
  const { revealed, containerProps } = useLocalReveal();
  const renderedCards = useMemo(() => {
    if (!blockAnnotations.cards) return undefined;
    try {
      return blockAnnotations.cards.map((annotatedCard): RenderedCard => ({
        card: annotatedCard.card,
        markdown: annotatedCard.card.markdown ? sanitizeHtml(renderAnnotatedMarkdown(annotatedCard.markdown, revealed)) : "",
        fields: annotatedCard.fields.map((field) =>
          field.occurrences.length > 0 ? { html: sanitizeHtml(renderAnnotatedText(field, revealed)) } : { text: field.plain }),
      }));
    } catch (err) {
      if (err instanceof MarkdownMappingError) return null;
      throw err;
    }
  }, [blockAnnotations, revealed]);
  const annotationRenderingFailed = blockAnnotations.failed || renderedCards === null;
  return (
    <div {...containerProps}>
      {annotationRenderingFailed && <AnnotationsWarning />}
      {renderedCards && renderedCards.length > 0
        ? <PresentationCards cards={renderedCards} />
        : <SafeMarkdown text={block.markdown ?? ""} />}
    </div>
  );
}

/** Shown when some annotations of a block cannot be rendered safely. */
export function AnnotationsWarning() {
  return (
    <Alert
      variant="warning"
      isInline
      isPlain
      title="Some annotations could not be displayed."
      className="infrapad-annotations-warning"
    />
  );
}

/**
 * Temporary, occurrence-local reveal state for host-generated controls
 * (`data-infrapad-reveal`). Never persisted or shared; it does not change
 * the shared hide annotations.
 */
export function useLocalReveal() {
  const [revealed, setRevealed] = useState<ReadonlySet<string>>(() => new Set());
  const container = useRef<HTMLDivElement>(null);
  const focus = useRef<string | undefined>(undefined);
  useLayoutEffect(() => {
    // Rendered HTML is replaced on toggle; keep focus on the same control.
    if (focus.current === undefined) return;
    container.current?.querySelector<HTMLElement>(`[data-infrapad-reveal="${CSS.escape(focus.current)}"]`)?.focus();
    focus.current = undefined;
  }, [revealed]);
  const onClick = useCallback((event: MouseEvent<HTMLDivElement>) => {
    const control = (event.target as Element).closest<HTMLElement>("[data-infrapad-reveal]");
    const id = control?.dataset.infrapadReveal;
    if (!control || id === undefined || !event.currentTarget.contains(control)) return;
    event.preventDefault();
    focus.current = id;
    setRevealed((current) => {
      const next = new Set(current);
      if (!next.delete(id)) next.add(id);
      return next;
    });
  }, []);
  return { revealed, containerProps: { ref: container, onClick } };
}

interface RenderedCard {
  card: InfrapadCard;
  /** Sanitized annotated Markdown HTML. */
  markdown: string;
  /** Plain text, or sanitized annotated HTML. */
  fields: Array<{ text: string } | { html: string }>;
}

/** Renders presentation cards in their supplied order. */
function PresentationCards({ cards }: { cards: RenderedCard[] }) {
  return (
    <div className="infrapad-presentation">
      {cards.map((card, i) => (
        <PresentationCard key={i} rendered={card} />
      ))}
    </div>
  );
}

/** One fixed-layout card; absent sections are omitted. */
function PresentationCard({ rendered }: { rendered: RenderedCard }) {
  const { card } = rendered;
  const links = card.links ?? [];
  return (
    <section className="infrapad-presentation-card">
      {card.title && (
        <Title headingLevel="h4" size="md" className="infrapad-presentation-card-title">
          {card.title}
        </Title>
      )}
      {rendered.markdown && <SanitizedHtml className="infrapad-markdown-content" html={rendered.markdown} />}
      {rendered.fields.length > 0 && (
        <DescriptionList isHorizontal isCompact className="infrapad-presentation-fields">
          {rendered.fields.map((field, i) => (
            <DescriptionListGroup key={i}>
              <DescriptionListTerm>{card.fields?.[i]?.label}</DescriptionListTerm>
              <DescriptionListDescription>
                {"html" in field ? <SanitizedHtml html={field.html} inline /> : field.text}
              </DescriptionListDescription>
            </DescriptionListGroup>
          ))}
        </DescriptionList>
      )}
      {links.length > 0 && (
        <List isPlain className="infrapad-presentation-links">
          {links.map((link, i) => (
            <ListItem key={i}>
              <SafeLink label={link.label} url={link.url} />
            </ListItem>
          ))}
        </List>
      )}
    </section>
  );
}

function SanitizedHtml({ html, className, inline }: { html: string; className?: string; inline?: boolean }) {
  const Tag = inline ? "span" : "div";
  return <Tag className={className} dangerouslySetInnerHTML={{ __html: html }} />;
}

/** Labeled link following the shared navigation policy. */
export function SafeLink({ label, url }: { label: string; url: string }) {
  const text = label || url;
  if (!isSafeHref(url)) {
    return <span className="infrapad-unsafe-link">{text}</span>;
  }
  return <a href={url}>{text}</a>;
}

/** Markdown rendered through the shared marked → DOMPurify pipeline. */
export function SafeMarkdown({ text }: { text: string }) {
  return (
    <div
      className="infrapad-markdown-content"
      dangerouslySetInnerHTML={{ __html: renderSafeMarkdown(text) }}
    />
  );
}

/** Converts Markdown to sanitized HTML with the shared link policy. */
export function renderSafeMarkdown(text: string): string {
  return sanitizeHtml(marked.parse(text, { async: false }) as string);
}

/**
 * Sanitizes rendered Markdown HTML with the shared link policy. Host
 * annotation wrappers and controls pass through the same sanitizer.
 */
function sanitizeHtml(html: string): string {
  return sanitizer().sanitize(html, {
    FORBID_TAGS: ["form"],
    FORBID_ATTR: ["action", "formaction", "target"],
  });
}

/**
 * Navigation policy shared by Markdown links and card links: only HTTP(S)
 * and relative destinations are allowed.
 */
export function isSafeHref(href: string): boolean {
  try {
    // Relative destinations resolve against an HTTP base; the URL parser
    // also normalizes whitespace/control-character scheme obfuscation.
    const url = new URL(href, "http://relative.invalid/");
    return url.protocol === "http:" || url.protocol === "https:";
  } catch {
    return false;
  }
}

// A dedicated DOMPurify instance keeps the link-policy hook from affecting
// other sanitizer users.
let purifier: DOMPurifyInstance | undefined;

function sanitizer(): DOMPurifyInstance {
  if (!purifier) {
    purifier = DOMPurify(window);
    purifier.addHook("afterSanitizeAttributes", (node) => {
      const tag = node.nodeName.toLowerCase();
      if (tag !== "a" && tag !== "area") return;
      for (const attr of ["href", "xlink:href"]) {
        const href = node.getAttribute(attr);
        if (href !== null && !isSafeHref(href)) {
          // Unsafe destinations stay visible as non-clickable text.
          node.removeAttribute(attr);
          node.setAttribute("class", "infrapad-unsafe-link");
        }
      }
    });
  }
  return purifier;
}
