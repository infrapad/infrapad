import { createHash } from "node:crypto";

import { expect, test, type APIRequestContext } from "@playwright/test";

// Unlike the mocked journeys, this scenario seeds a real document through the
// annotation API of the running Go server (the one Vite proxies /v1 to) and
// renders the server's tagged presentation.
const apiBase = process.env.INFRAPAD_E2E_API_URL ?? "http://127.0.0.1:8088";

const incidentText = "**Title**: API SLO Burn on `hcp-1`\n\n- Alert: API SLO Burn (critical)\n- Service: noisy-service (PUEB97F)";
const agentText = "Stale hypothesis: **dangling attachments** cause the burn.";

async function post<T>(request: APIRequestContext, path: string, data: unknown): Promise<T> {
  const response = await request.post(`${apiBase}/v1/${path}`, { data });
  expect(response.ok(), await response.text()).toBe(true);
  return response.json();
}

// UTF-8 range of the `occurrence`-th match, with the source fingerprint.
function range(source: string, needle: string, occurrence = 0) {
  let index = -1;
  for (let i = 0; i <= occurrence; i++) index = source.indexOf(needle, index + 1);
  const start = Buffer.byteLength(source.slice(0, index));
  return {
    start,
    end: start + Buffer.byteLength(needle),
    fingerprint: "sha256:" + createHash("sha256").update(source).digest("hex"),
  };
}

test("annotations render highlights and locally revealable hidden evidence", async ({ page, request }) => {
  const { document } = await post<{ document: { name: string } }>(request, "documents", { title: "Annotated handover" });
  const blocks: Array<[string, Record<string, unknown>]> = [
    ["PagerDuty/Incident", { id: "Q1", url: "https://pd.example/incidents/Q1", text: incidentText }],
    ["AIAgent/Message", { agent: "investigation-agent", text: agentText }],
    ["Core/Markdown", { text: "Key **summary**" }],
    ["Core/Markdown", { text: "Noisy notes" }],
  ];
  for (const [type, content] of blocks) {
    await post(request, `${document.name}/blocks`, { block: { type, record: { content } } });
  }
  const annotate = (blockNumber: number, annotation: Record<string, unknown>) =>
    post(request, `${document.name}/blocks/${blockNumber}/annotations`, { annotation });
  // Only the second occurrence of the repeated phrase.
  await annotate(1, { id: "burn", action: "highlight", path: "/content/text", range: range(incidentText, "API SLO Burn", 1) });
  await annotate(1, { id: "noise", action: "hide", path: "/content/text", range: range(incidentText, "noisy-service (PUEB97F)") });
  await annotate(1, { id: "incident", action: "highlight", path: "/content/id" });
  await annotate(2, { id: "stale", action: "hide", path: "/content/text" });
  await annotate(3, { id: "summary", action: "highlight" });
  await annotate(4, { id: "notes", action: "hide" });

  await page.goto(`/ui/${document.name}`);
  await page.getByLabel("Username").fill("alice");
  await page.getByRole("button", { name: "Log in" }).click();
  await expect(page.getByRole("heading", { name: "Annotated handover" })).toBeVisible();
  const cards = page.locator(".infrapad-block-card");
  await expect(cards).toHaveCount(4);
  await expect(page.getByText("Some annotations could not be displayed.")).toHaveCount(0);
  await expect(page.locator("body")).not.toContainText("infrapad-source");

  // Text highlight: the occurrence inside the alert item, formatting intact.
  const incident = cards.nth(0);
  await expect(incident.locator(".infrapad-annotation-mark")).toHaveText(["API SLO Burn"]);
  await expect(incident.locator("li", { hasText: "Alert:" }).locator(".infrapad-annotation-mark")).toHaveCount(1);
  await expect(incident.locator(".infrapad-markdown-content code")).toHaveText("hcp-1");
  await expect(incident.locator(".infrapad-presentation-fields")).toContainText("HighlightedQ1");

  // Inline hidden range: placeholder, local reveal, and re-hide.
  const service = incident.locator("li", { hasText: "Service:" });
  await expect(service).not.toContainText("noisy-service");
  await service.getByRole("button", { name: "Hidden text" }).click();
  await expect(service.locator(".infrapad-annotation-revealed")).toHaveText("noisy-service (PUEB97F)");
  await expect(service.getByRole("button", { name: "Hide text" })).toBeFocused();
  await service.getByRole("button", { name: "Hide text" }).click();
  await expect(service).not.toContainText("noisy-service");

  // Collapsed whole source: content returns de-emphasized when revealed.
  const agent = cards.nth(1);
  await expect(agent).not.toContainText("dangling attachments");
  await agent.getByRole("button", { name: "Hidden content" }).click();
  await expect(agent.locator(".infrapad-annotation-revealed strong")).toHaveText("dangling attachments");
  await expect(agent.getByRole("button", { name: "Hide again" })).toHaveAttribute("aria-expanded", "true");

  // Whole blocks: accent + header label; hidden body keeps its header.
  await expect(cards.nth(2)).toHaveClass(/infrapad-block-card--highlighted/);
  await expect(cards.nth(2).locator(".infrapad-block-header")).toContainText("Highlighted");
  await expect(cards.nth(2).locator("strong")).toHaveText("summary");
  const notes = cards.nth(3);
  await expect(notes.locator(".infrapad-block-header")).toContainText("Markdown");
  await expect(notes).not.toContainText("Noisy notes");
  await notes.getByRole("button", { name: "Hidden block" }).click();
  await expect(notes.locator(".infrapad-annotation-revealed")).toHaveText("Noisy notes");

  // Revealing is local: a reload shows the shared hidden state again.
  await page.reload();
  await expect(cards.nth(3).getByRole("button", { name: "Hidden block" })).toBeVisible();
  await expect(cards.nth(1).getByRole("button", { name: "Hidden content" })).toBeVisible();
});
