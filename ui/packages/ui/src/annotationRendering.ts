// Renders a planned surface (annotationPlan.ts) to unsanitized HTML for the
// current reveal state. Ordinary Markdown structure is rendered by marked;
// renderer extensions render the plan's custom tokens: annotation fragments
// (highlights, collapsed units, hidden-text placeholders, reveal controls),
// mapped text leaves (host spans carrying their leaf IDs), and code whose
// contents are planned tokens. Host elements carrying reserved metadata get a
// temporary authenticity attribute from the caller's MarkupProvenance; callers
// sanitize the result with that provenance and own reveal state.

import { marked, Marked, Parser } from "marked";
import type { RendererExtension, Token } from "marked";

import type {
  AnnotationFragmentToken,
  AnnotationOccurrence,
  BlockRenderPlan,
  HiddenListItemRun,
  MappedCodespanToken,
  MappedCodeToken,
  MappedTextToken,
  SurfacePlan,
} from "./annotationPlan.js";
import type { MarkupProvenance } from "./markupProvenance.js";
import { escapeMarkdownHtml } from "./markdownPositions.js";

interface RenderContext {
  plan: BlockRenderPlan;
  revealed: ReadonlySet<string>;
  provenance: MarkupProvenance;
}

/** Renders one planned surface; the result still needs sanitization. */
export function renderPlannedSurface(
  plan: BlockRenderPlan,
  surfacePlan: SurfacePlan,
  revealed: ReadonlySet<string>,
  provenance: MarkupProvenance,
): string {
  const surface = plan.surfaces.get(surfacePlan.surfaceId)!;
  if (!surfacePlan.tokens) return marked.parse(surface.plain, { async: false }) as string;
  // marked mutates tokens while rendering (e.g. loose task-list items);
  // render a copy so repeated renders of the plan stay identical.
  const tokens = structuredClone(surfacePlan.tokens);
  const { defaults } = new Marked({
    extensions: hostExtensions({ plan, revealed, provenance }),
    renderer: {
      listitem(item) {
        if (!("hiddenRun" in item)) return false; // Ordinary marked list item.
        const { occurrenceId, items } = (item as HiddenListItemRun).hiddenRun;
        const visible = revealed.has(occurrenceId) ? items : items.slice(0, 1);
        return visible.map((original) => this.listitem(original)).join("");
      },
    },
  });
  const parser = new Parser(defaults);
  return surface.format === "text" ? parser.parseInline(tokens) : parser.parse(tokens);
}

function hostExtensions(context: RenderContext): RendererExtension[] {
  const { plan, provenance } = context;
  return [
    {
      name: "infrapadText",
      renderer(token) {
        const { leafId } = token as unknown as MappedTextToken;
        const { text } = plan.textLeaves.get(leafId)!;
        return `<span data-infrapad-leaf-id="${leafId}"${provenance.authenticityAttribute()}>${escapeMarkdownHtml(text, true)}</span>`;
      },
    },
    {
      name: "infrapadAnnotation",
      renderer(token) {
        return renderFragment(this.parser, token as unknown as AnnotationFragmentToken, context);
      },
    },
    {
      name: "infrapadCodespan",
      renderer(token) {
        return `<code>${this.parser.parseInline((token as unknown as MappedCodespanToken).tokens)}</code>`;
      },
    },
    {
      // marked's code markup, with planned contents instead of escaped text.
      name: "infrapadCode",
      renderer(token) {
        const code = token as unknown as MappedCodeToken;
        const lang = code.lang.match(/^\S*/)?.[0];
        const open = lang ? `<pre><code class="language-${escapeMarkdownHtml(lang, false)}">` : "<pre><code>";
        return open + this.parser.parseInline(code.tokens) + (code.appendNewline ? "\n" : "") + "</code></pre>\n";
      },
    },
  ];
}

/**
 * Whole units get a wrapper with a label or reveal control (in their first
 * wrapper only); partial text is marked, or collapsed into one placeholder
 * per inline context. Revealed evidence is de-emphasized after a control
 * to hide it again. Collapsed fragments do not render their children.
 *
 * Annotation menu triggers carry the occurrence ID
 * (`data-infrapad-annotation-menu`), resolved against the same plan: every
 * text highlight fragment (clicked; not focusable, since focusable text
 * breaks starting a selection on it in Chromium), a keyboard trigger
 * before the first highlight fragment per inline context (visually hidden
 * until focused), whole-unit highlight labels, and a separate trigger next
 * to each hide's reveal control.
 */
function renderFragment(parser: Parser, token: AnnotationFragmentToken, { plan, revealed, provenance }: RenderContext): string {
  const occurrence = plan.occurrences.get(token.occurrenceId)!;
  const h = () => provenance.authenticityAttribute();
  const children = (tokens: Token[]) => (token.shape === "block" ? parser.parse(tokens, token.top) : parser.parseInline(tokens));
  const isRevealed = revealed.has(occurrence.id);
  const control = (expanded: boolean) => (token.control ? toggle(occurrence, expanded, h()) + menuTrigger(occurrence, h()) : "");
  const menu = `data-infrapad-annotation-menu="${occurrence.id}"`;
  if (token.shape === "text") {
    if (occurrence.action === "highlight") {
      const trigger = token.control
        ? `<button type="button" class="infrapad-annotation-menu-trigger infrapad-annotation-menu-trigger--text" ${menu} ` +
          `aria-haspopup="dialog" aria-label="Highlight annotation options"${h()}></button>`
        : "";
      return `${trigger}<mark class="infrapad-annotation-mark" ${menu}${h()}>${children(token.tokens)}</mark>`;
    }
    if (!isRevealed) return token.control ? `<span class="infrapad-annotation-hidden"${h()}>${control(false)}</span>` : "";
    return control(true) + `<span class="infrapad-annotation-revealed"${h()}>${children(token.tokens)}</span>`;
  }
  const tag = token.shape === "block" ? "div" : "span";
  if (occurrence.action === "highlight") {
    const label = token.control
      ? `<button type="button" class="infrapad-annotation-label" ${menu} aria-haspopup="dialog"${h()}>Highlighted</button>`
      : "";
    return `<${tag} class="infrapad-annotation-unit infrapad-annotation-unit--highlight"${h()}>${label}${children(token.tokens)}</${tag}>`;
  }
  if (!isRevealed) {
    return token.control ? `<${tag} class="infrapad-annotation-unit infrapad-annotation-unit--hidden"${h()}>${control(false)}</${tag}>` : "";
  }
  return `<${tag} class="infrapad-annotation-unit infrapad-annotation-unit--revealed"${h()}>${control(true)}` +
    `<${tag} class="infrapad-annotation-revealed"${h()}>${children(token.tokens)}</${tag}></${tag}>`;
}

/** Opens the annotation menu of a hidden occurrence, next to its reveal control. */
function menuTrigger(o: AnnotationOccurrence, hostAttribute: string): string {
  return `<button type="button" class="infrapad-annotation-menu-trigger" data-infrapad-annotation-menu="${o.id}" ` +
    `aria-haspopup="dialog" aria-label="Hide annotation options"${hostAttribute}>⋯</button>`;
}

function toggle(o: AnnotationOccurrence, revealed: boolean, hostAttribute: string): string {
  const label = revealed ? (o.kind === "text" ? "Hide text" : "Hide again") : o.label;
  return `<button type="button" class="infrapad-annotation-toggle" data-infrapad-reveal="${o.id}" ` +
    `aria-expanded="${revealed}"${hostAttribute}>${label}</button>`;
}
