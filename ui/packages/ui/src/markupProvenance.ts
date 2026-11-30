// Provenance of host-generated annotation markup.
// Evidence HTML may imitate mapping/control attributes and annotation classes.
// The renderer gives host elements carrying reserved metadata a shared temporary
// authenticity token, freshly generated for each rendered/sanitized fragment.
// Sanitization checks the token, strips imitated metadata, and removes the
// temporary attribute before live DOM insertion. Host elements still pass
// through the sanitizer.

/** Temporary attribute carrying the fragment's markup authenticity token. */
const MARKUP_AUTHENTICITY_ATTRIBUTE = "data-infrapad-authenticity";
/** Mapping/control attributes (e.g. data-infrapad-leaf-id, data-infrapad-reveal). */
const RESERVED_ATTRIBUTE_PREFIX = "data-infrapad-";
const RESERVED_CLASS_PREFIX = "infrapad-annotation";

/** Markup provenance for one rendered/sanitized HTML fragment. */
export class MarkupProvenance {
  private readonly authenticityToken = randomHex(16);

  /** Temporary authenticity attribute (with a leading space) for a host element. */
  authenticityAttribute(): string {
    return ` ${MARKUP_AUTHENTICITY_ATTRIBUTE}="${this.authenticityToken}"`;
  }

  /** Checks the fragment's shared token without consuming it. */
  checkAuthenticity(token: string | null): boolean {
    return token === this.authenticityToken;
  }
}

/**
 * Removes an element's temporary authenticity attribute, and its reserved host
 * metadata unless the token matches `provenance`. Other content and formatting
 * are left to the sanitizer's ordinary policy.
 */
export function enforceHostMetadata(
  element: Element,
  provenance: MarkupProvenance | undefined,
): void {
  const token = element.getAttribute(MARKUP_AUTHENTICITY_ATTRIBUTE);
  element.removeAttribute(MARKUP_AUTHENTICITY_ATTRIBUTE);
  if (provenance?.checkAuthenticity(token)) return;
  for (const name of element.getAttributeNames()) {
    if (name.startsWith(RESERVED_ATTRIBUTE_PREFIX))
      element.removeAttribute(name);
  }
  for (const name of [...element.classList]) {
    if (name.startsWith(RESERVED_CLASS_PREFIX)) element.classList.remove(name);
  }
  if (element.getAttribute("class") === "") element.removeAttribute("class");
}

function randomHex(bytes: number): string {
  return Array.from(crypto.getRandomValues(new Uint8Array(bytes)), (b) =>
    b.toString(16).padStart(2, "0"),
  ).join("");
}
