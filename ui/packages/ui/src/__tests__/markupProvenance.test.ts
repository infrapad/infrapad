import { describe, expect, it } from "vitest";

import { MarkupProvenance } from "../markupProvenance.js";

describe("markup provenance", () => {
  it("shares a reusable authenticity token within a fragment, but not across instances", () => {
    const provenance = new MarkupProvenance();
    const attribute = provenance.authenticityAttribute();
    const token = attribute.match(/^ data-infrapad-authenticity="([a-f0-9]{32})"$/)?.[1];
    expect(token).toBeDefined();
    expect(provenance.authenticityAttribute()).toBe(attribute);
    expect(provenance.checkAuthenticity(token!)).toBe(true);
    expect(provenance.checkAuthenticity(token!)).toBe(true);
    expect(provenance.checkAuthenticity(null)).toBe(false);
    expect(provenance.checkAuthenticity("forged")).toBe(false);
    expect(new MarkupProvenance().checkAuthenticity(token!)).toBe(false);
  });
});
