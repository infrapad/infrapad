// Host-owned declarative presentation primitives: fixed cards (title →
// Markdown → labeled fields → labeled links) and the shared sanitized
// Markdown renderer used for both card Markdown and fallback block bodies.
// Card Markdown and field values carry host source mappings; they are
// planned with their annotations (annotationPlan.ts) and rendered with
// mapped text spans (annotationRendering.ts).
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

import { planBlockAnnotations } from "./annotationPlan.js";
import type { BlockRenderPlan, CardPlan, SurfacePlan } from "./annotationPlan.js";
import { renderPlannedSurface } from "./annotationRendering.js";
import type { InfrapadBlock, InfrapadCard } from "./api.js";
import { enforceHostMetadata, MarkupProvenance } from "./markupProvenance.js";

/** Plans a block's presentation with its annotations (see annotationPlan.ts). */
export function useBlockRenderPlan(block: Pick<InfrapadBlock, "blockNumber" | "presentation" | "record">): BlockRenderPlan {
  return useMemo(() => planBlockAnnotations(block), [block.blockNumber, block.record, block.presentation]);
}

/**
 * Renders a block through the host presentation path: nonempty
 * server-provided cards with their source annotations (planned by
 * useBlockRenderPlan; selection capture resolves the DOM against the same
 * plan), otherwise the server-rendered Markdown body. Annotations that cannot be rendered safely
 * fall back to the Markdown body with a warning. Whole-block effects are
 * applied by the block frame, not here.
 */
export function BlockPresentation({ block, plan }: { block: Pick<InfrapadBlock, "markdown">; plan: BlockRenderPlan }) {
  const { revealed, containerProps } = useLocalReveal();
  // Rendered from `plan`: its provenance table describes the mapped text
  // spans (data-infrapad-leaf-id) of this HTML.
  const renderedCards = useMemo(
    () => plan.cards?.map((cardPlan) => renderCard(plan, cardPlan, revealed)),
    [plan, revealed],
  );
  return (
    <div {...containerProps}>
      {plan.failed && <AnnotationsWarning />}
      {renderedCards && renderedCards.length > 0
        ? <PresentationCards cards={renderedCards} />
        : <SafeMarkdown text={block.markdown ?? ""} />}
    </div>
  );
}

/** Sanitized HTML of one planned surface (card Markdown or field value). */
export function renderSurfaceHtml(plan: BlockRenderPlan, surface: SurfacePlan, revealed: ReadonlySet<string>): string {
  const provenance = new MarkupProvenance();
  return sanitizeHtml(renderPlannedSurface(plan, surface, revealed, provenance), provenance);
}

function renderCard(plan: BlockRenderPlan, cardPlan: CardPlan, revealed: ReadonlySet<string>): RenderedCard {
  return {
    card: cardPlan.card,
    markdown: cardPlan.card.markdown ? renderSurfaceHtml(plan, cardPlan.markdown, revealed) : "",
    fields: cardPlan.fields.map((field) => renderSurfaceHtml(plan, field, revealed)),
  };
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
  /** Sanitized Markdown HTML. */
  markdown: string;
  /** Sanitized field value HTML. */
  fields: string[];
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
        <Title headingLevel="h4" size="md" className="infrapad-presentation-card-title" data-infrapad-ui-only="">
          {card.title}
        </Title>
      )}
      {rendered.markdown && <SanitizedHtml className="infrapad-markdown-content" html={rendered.markdown} />}
      {rendered.fields.length > 0 && (
        <DescriptionList isHorizontal isCompact className="infrapad-presentation-fields">
          {rendered.fields.map((field, i) => (
            <DescriptionListGroup key={i}>
              <DescriptionListTerm data-infrapad-ui-only="">{card.fields?.[i]?.label}</DescriptionListTerm>
              <DescriptionListDescription>
                <SanitizedHtml html={field} inline />
              </DescriptionListDescription>
            </DescriptionListGroup>
          ))}
        </DescriptionList>
      )}
      {links.length > 0 && (
        <List isPlain className="infrapad-presentation-links" data-infrapad-ui-only="">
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
 * annotation markup passes through the same sanitizer; reserved host
 * metadata survives only on elements whose authenticity token matches `provenance`.
 */
function sanitizeHtml(html: string, provenance?: MarkupProvenance): string {
  sanitizingProvenance = provenance;
  try {
    return sanitizer().sanitize(html, {
      FORBID_TAGS: ["form"],
      FORBID_ATTR: ["action", "formaction", "target"],
    });
  } finally {
    sanitizingProvenance = undefined;
  }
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

// A dedicated DOMPurify instance keeps the hooks from affecting other
// sanitizer users.
let purifier: DOMPurifyInstance | undefined;
// Provenance of the HTML being sanitized (sanitization is synchronous).
let sanitizingProvenance: MarkupProvenance | undefined;

function sanitizer(): DOMPurifyInstance {
  if (!purifier) {
    purifier = DOMPurify(window);
    purifier.addHook("afterSanitizeAttributes", (node) => {
      enforceHostMetadata(node, sanitizingProvenance);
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
