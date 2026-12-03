import { createHash } from "node:crypto";
import { resolve } from "node:path";

import { expect, test, type APIRequestContext, type Locator, type Page } from "@playwright/test";

// Unlike the mocked journeys, this scenario seeds a real document through the
// annotation API of the running Go server (the one Vite proxies /v1 to) and
// renders the server's tagged presentation.
const apiBase = process.env.INFRAPAD_E2E_API_URL ?? "http://127.0.0.1:8088";

// Caret browsing (F7 in desktop Chrome) makes non-editable text
// keyboard-selectable for the keyboard capture scenario.
test.use({
  launchOptions: {
    executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH || undefined,
    args: ["--enable-caret-browsing"],
  },
});

const incidentText = "**Title**: API SLO Burn on `hcp-1`\n\n- Alert: API SLO Burn (critical)\n- Service: noisy-service (PUEB97F)";
const agentText = "Stale hypothesis: **dangling attachments** cause the burn.";
// Entities, escapes, code normalization, a loose task list (which marked
// mutates while rendering), and evidence imitating host metadata.
const evidenceText = [
  "Entities &copy; &amp; &#128512; &notit; and \\*escaped\\* text with `inline\ncode`.",
  "",
  "- [ ] open task",
  "",
  "- [x] done task",
  "",
  "  ```",
  "  code &amp; <tag>",
  "  ```",
  "",
  'Forged <span class="infrapad-annotation-mark" data-infrapad-leaf-id="t0" data-infrapad-authenticity="x">imitation</span> ' +
    '<button type="button" class="infrapad-annotation-toggle" data-infrapad-reveal="a0.0">fake control</button>.',
  "",
  "Noise to hide.",
].join("\n");

async function get<T>(request: APIRequestContext, path: string): Promise<T> {
  const response = await request.get(`${apiBase}/v1/${path}`);
  expect(response.ok(), await response.text()).toBe(true);
  return response.json();
}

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

  await login(page, `/ui/${document.name}`);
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

test("mapped text spans match their provenance in the DOM", async ({ page, request }) => {
  const { document } = await post<{ document: { name: string } }>(request, "documents", { title: "Annotated evidence" });
  await post(request, `${document.name}/blocks`, { block: { type: "PagerDuty/Incident", record: { content: { id: "Q2", url: "https://pd.example/incidents/Q2", text: incidentText } } } });
  await post(request, `${document.name}/blocks`, { block: { type: "AIAgent/Message", record: { content: { agent: "investigation-agent", text: evidenceText } } } });
  const annotate = (annotation: Record<string, unknown>) =>
    post(request, `${document.name}/blocks/2/annotations`, { annotation });
  await annotate({ id: "entities", action: "highlight", path: "/content/text", range: range(evidenceText, "&copy; &amp;") });
  await annotate({ id: "noise", action: "hide", path: "/content/text", range: range(evidenceText, "Noise") });

  await login(page, `/ui/${document.name}`);
  await expect(page.getByRole("heading", { name: "Annotated evidence" })).toBeVisible();
  const cards = page.locator(".infrapad-block-card");
  await expect(cards).toHaveCount(2);
  await expect(page.getByText("Some annotations could not be displayed.")).toHaveCount(0);
  const evidence = cards.nth(1);
  await expect(evidence.locator(".infrapad-annotation-mark")).toHaveText(["© &"]);

  // Every mapped span (annotated or not) matches its provenance record.
  const { blocks } = await get<{ blocks: unknown[] }>(request, `${document.name}/blocks`);
  const report = await provenanceReport(page, blocks);
  expect(report.problems).toEqual([]);
  expect(report.checked).toBeGreaterThan(20);
  expect(report.cardsWithSpans).toEqual([true, true]);
  for (const [rendered, spelled] of [["©", "&copy;"], ["&", "&amp;"], ["😀", "&#128512;"], ["¬it;", "&notit;"], ["*", "\\*"]]) {
    expect(report.indivisible).toContainEqual([rendered, spelled]);
  }
  expect(report.literal).toContain("inline code");
  expect(report.literal).toContain("code &amp; <tag>");
  await expect(page.locator("[data-infrapad-authenticity]")).toHaveCount(0);

  // Imitated host metadata is stripped; the evidence itself stays visible.
  await expect(evidence.locator("span", { hasText: "imitation" }).first()).not.toHaveAttribute("class", /infrapad/);
  await expect(evidence.locator("[data-infrapad-leaf-id]", { hasText: "imitation" })).toHaveCount(1);
  const fake = evidence.getByRole("button", { name: "fake control" });
  await expect(fake).not.toHaveAttribute("data-infrapad-reveal");
  await expect(fake).not.toHaveAttribute("class", /infrapad/);
  await expect(evidence.locator("[data-infrapad-reveal]")).toHaveCount(1);

  // Revealing and re-hiding re-renders the same markup (no accumulated
  // token mutations, e.g. duplicated task-list checkboxes).
  const markdown = evidence.locator(".infrapad-markdown-content");
  const initial = await markdown.innerHTML();
  await expect(evidence.locator("input[type=checkbox]")).toHaveCount(2);
  await evidence.getByRole("button", { name: "Hidden text" }).click();
  await expect(evidence.locator(".infrapad-annotation-revealed")).toHaveText("Noise");
  expect((await provenanceReport(page, blocks)).problems).toEqual([]);
  await evidence.getByRole("button", { name: "Hide text" }).click();
  await expect(evidence.getByRole("button", { name: "Hidden text" })).toBeVisible();
  expect(await markdown.innerHTML()).toBe(initial);
});

test("selections capture across blocks and annotations are managed per segment or logically", async ({ page, request }) => {
  const { document } = await post<{ document: { name: string } }>(request, "documents", { title: "Captured handover" });
  await post(request, `${document.name}/blocks`, { block: { type: "AIAgent/Message", record: { content: { agent: "a", text: "Alpha bravo **charlie** delta." } } } });
  await post(request, `${document.name}/blocks`, { block: { type: "Core/Markdown", record: { content: { text: "Collapsed notes" } } } });
  await post(request, `${document.name}/blocks`, { block: { type: "AIAgent/Message", record: { content: { agent: "b", text: "Echo foxtrot golf." } } } });
  await post(request, `${document.name}/blocks/2/annotations`, { annotation: { id: "old-hide", action: "hide" } });

  await login(page, `/ui/${document.name}`);
  const cards = page.locator(".infrapad-block-card");
  await expect(cards).toHaveCount(3);
  await expect(cards.nth(1).getByRole("button", { name: "Hidden block" })).toBeVisible();

  // Mouse selection from the middle of block 1, over the collapsed block 2,
  // into block 3: one logical annotation with a segment per block.
  await dragSelect(page, await textPoint(cards.nth(0), "bravo", "start"), await textPoint(cards.nth(2), "foxtrot", "end"));
  const toolbar = page.getByRole("toolbar", { name: "Annotate selection" });
  await toolbar.getByRole("button", { name: "Highlight" }).click();
  await expect(cards.nth(1)).toHaveClass(/infrapad-block-card--highlighted/);
  await expect(cards.nth(0).locator(".infrapad-annotation-mark")).toHaveText(["bravo ", "charlie", " delta."]);
  await expect(cards.nth(2).locator(".infrapad-annotation-mark")).toHaveText(["Echo foxtrot"]);
  await expect(cards.nth(1)).toContainText("Collapsed notes");
  await expect(page.locator(".infrapad-annotation-feedback .pf-v6-c-alert")).toHaveCount(0);
  const { blocks } = await get<{ blocks: Array<{ record: { annotations?: Array<{ id: string; action: string; path?: string }> } }> }>(request, `${document.name}/blocks`);
  const stored = blocks.map((b) => b.record.annotations ?? []);
  expect(stored.map((a) => a.length)).toEqual([1, 1, 1]);
  const id = stored[0][0].id;
  expect(stored.flat().every((a) => a.id === id && a.action === "highlight")).toBe(true);
  expect(stored[1][0].path).toBeUndefined();

  // Another segment with the same ID in block 1 must not duplicate its group.
  await post(request, `${document.name}/blocks/1/annotations`, { annotation: {
    id, action: "highlight", path: "/content/text", range: range("Alpha bravo **charlie** delta.", "Alpha"),
  } });
  await page.reload();

  await cards.nth(1).getByRole("button", { name: /^Annotations \(1\)/ }).click();
  const middleList = cards.nth(1).locator(".infrapad-annotations-list");
  await expect(middleList.locator(":scope > li")).toHaveCount(1);
  await expect(middleList).toContainText("4 segments in 3 blocks");
  const middleSegments = middleList.locator(".infrapad-annotations-segments > li");
  await expect(middleSegments).toHaveCount(4);
  await expect(middleSegments.filter({ hasText: "outside current block" })).toHaveCount(3);

  // External descriptions use their own block's sources. Their Remove link
  // removes only that segment, even from another block's management list.
  const external = middleSegments.filter({ hasText: "Text: “Echo foxtrot”" });
  await expect(external).toContainText("outside current block");
  await external.getByRole("button", { name: "Remove", exact: true }).click();
  await expect(cards.nth(2).locator(".infrapad-annotation-mark")).toHaveCount(0);
  await expect(middleList).toContainText("3 segments in 2 blocks");

  // Local segment removal affects only block 2; the group no longer touches it.
  await middleSegments.filter({ hasText: "Entire block" }).getByRole("button", { name: "Remove", exact: true }).click();
  await expect(cards.nth(1)).not.toHaveClass(/infrapad-block-card--highlighted/);
  await expect(cards.nth(1).getByText("This block has no annotations.")).toBeVisible();
  await expect(cards.nth(0).locator(".infrapad-annotation-mark")).toHaveCount(4);

  // The group-level Remove deletes all remaining segments, not just one.
  await cards.nth(0).getByRole("button", { name: /^Annotations \(1\)/ }).click();
  const firstList = cards.nth(0).locator(".infrapad-annotations-list");
  await expect(firstList.locator(":scope > li")).toHaveCount(1);
  await expect(firstList.locator(".infrapad-annotations-segments > li")).toHaveCount(2);
  await expect(firstList).toContainText("Text: “bravo **charlie** delta.”");
  await expect(firstList).toContainText("2 segments in 1 block");
  await expect(firstList.getByText("outside current block", { exact: false })).toHaveCount(0);
  await firstList.getByRole("button", { name: "Remove", exact: true }).first().click();
  await expect(page.locator(".infrapad-annotation-mark")).toHaveCount(0);
  await expect(cards.nth(0).getByText("This block has no annotations.")).toBeVisible();

  // Whole-block header action on a block without presentation.
  await cards.nth(1).getByRole("button", { name: "Hide block" }).click();
  await expect(cards.nth(1).getByRole("button", { name: "Hidden block" })).toBeVisible();
  // A single-segment annotation needs no scope choice or scope label.
  await expect(middleList.locator(".infrapad-annotations-segments")).toHaveCount(0);
  await expect(middleList.locator(".infrapad-annotations-scope")).toHaveCount(0);
  await middleList.getByRole("button", { name: "Remove", exact: true }).click();
  await expect(cards.nth(1)).toContainText("Collapsed notes");
  await expect(cards.nth(1).getByText("This block has no annotations.")).toBeVisible();
});

test("consecutive hidden members share a local reveal control and count as one annotation", async ({ page, request }) => {
  const { document } = await post<{ document: { name: string } }>(request, "documents", { title: "Grouped hidden evidence" });
  await post(request, `${document.name}/blocks`, {
    block: { type: "Slack/Thread", record: { content: { url: "https://slack.example/archives/C1/p1792922400000000" } } },
  });
  const messages = Array.from({ length: 10 }, (_, i) => ({
    ts: `${1792922400 + i * 60}.000000`, user: `U${i}`, user_name: `Author ${i}`, text: `Evidence ${i}`,
  }));
  const { document: generated } = await post<{ document: { blocks: Array<{ blockNumber: number; type: string }> } }>(
    request, `${document.name}/blocks/1:submitPayload`, { payload: { messages } },
  );
  const conversation = generated.blocks.find((b) => b.type === "Slack/Conversation")!;
  await post(request, `${document.name}/annotations:patch`, {
    additions: messages.map((m, i) => ({
      blockNumber: conversation.blockNumber,
      memberKey: `slack-message:${m.ts}`,
      annotation: i === 1
        ? { id: "highlight", action: "highlight", path: "/content/body", range: range(m.text, "Evidence") }
        : { id: i === 0 ? "first-hide" : "hidden-run", action: "hide" },
    })),
  });
  await login(page, `/ui/${document.name}`);
  const card = page.locator(".infrapad-block-card").filter({ has: page.getByText("Slack/Conversation", { exact: true }) });
  const markdown = card.locator(".infrapad-markdown-content");
  await expect(card.getByRole("button", { name: /^Annotations \(3\)/ })).toBeVisible();
  await expect(markdown.locator("li")).toHaveCount(3);
  await expect(markdown.getByRole("button", { name: "Hidden item", exact: true })).toHaveCount(1);
  await markdown.getByRole("button", { name: "Hidden items (8)", exact: true }).click();
  await expect(markdown.locator("li")).toHaveCount(10);
  await expect(markdown.getByRole("button", { name: "Hide again", exact: true })).toBeFocused();
  for (let i = 1; i < 10; i++) await expect(markdown).toContainText(`Evidence ${i}`);
  await expect(markdown).not.toContainText("Evidence 0"); // Separate annotation stays hidden.
  await markdown.getByRole("button", { name: "Hide again", exact: true }).click();
  await expect(markdown.locator("li")).toHaveCount(3);
  await expect(markdown.getByRole("button", { name: "Hidden items (8)", exact: true })).toBeFocused();
  await card.getByRole("button", { name: /^Annotations \(3\)/ }).click();
  const list = card.locator(".infrapad-annotations-list");
  await expect(list.locator(":scope > li")).toHaveCount(3);
  await expect(list.locator(".infrapad-annotations-segments > li")).toHaveCount(8);
  await expect(list).toContainText("8 segments in 1 block");
});

test("keyboard capture, skipped content, non-optimistic saves, and rejected saves", async ({ page, request }) => {
  const { document } = await post<{ document: { name: string } }>(request, "documents", { title: "Capture feedback" });
  const evidence = "Before words.\n\n<div>opaque words</div>\n\nAfter words.";
  await post(request, `${document.name}/blocks`, { block: { type: "AIAgent/Message", record: { content: { agent: "a", text: evidence } } } });
  await post(request, `${document.name}/blocks`, { block: { type: "AIAgent/Message", record: { content: { agent: "b", text: "Stale target text." } } } });

  await login(page, `/ui/${document.name}`);
  const cards = page.locator(".infrapad-block-card");
  await expect(cards).toHaveCount(2);

  // Saves are not optimistic: nothing changes until the server responds.
  let release!: () => void;
  const released = new Promise<void>((resolve) => (release = resolve));
  await page.route("**/annotations:patch", async (route) => {
    await released;
    await route.continue();
  });
  await dragSelect(page, await textPoint(cards.nth(0), "Before", "start"), await textPoint(cards.nth(0), "After words.", "end"));
  const toolbar = page.getByRole("toolbar", { name: "Annotate selection" });
  await expect(toolbar).toContainText("Part of the selection cannot be annotated.");
  await toolbar.getByRole("button", { name: "Hide" }).click();
  await expect(page.getByText("Saving annotations…")).toBeVisible();
  await expect(cards.nth(0)).toContainText("Before words.");
  await expect(cards.nth(0).getByRole("button", { name: "Hide block" })).toBeDisabled();
  release();
  // The opaque HTML is skipped (not bridged) and the warning stays.
  await expect(cards.nth(0).getByRole("button", { name: "Hidden text" })).toHaveCount(2);
  await expect(cards.nth(0)).toContainText("opaque words");
  await expect(page.getByText("Some selected content could not be annotated and was skipped.")).toBeVisible();
  await page.unroute("**/annotations:patch");

  // The content changes behind the view: the stale save is rejected and
  // the visible document stays unchanged until refreshed.
  await request.put(`${apiBase}/v1/${document.name}/blocks/2`, {
    data: { block: { type: "AIAgent/Message", record: { content: { agent: "b", text: "Fresh target text." } } } },
  });
  await keyboardSelect(page, cards.nth(1), "target");
  await expect(toolbar).toBeVisible();
  await page.keyboard.press("Tab");
  await expect(toolbar.getByRole("button", { name: "Highlight" })).toBeFocused();
  await page.keyboard.press("Enter");
  const failure = page.locator(".infrapad-annotation-feedback .pf-v6-c-alert.pf-m-danger");
  await expect(failure).toContainText("the document changed");
  await expect(cards.nth(1)).toContainText("Stale target text.");
  await expect(cards.nth(1).locator(".infrapad-annotation-mark")).toHaveCount(0);
  await failure.getByRole("button", { name: "Refresh document" }).click();
  await expect(cards.nth(1)).toContainText("Fresh target text.");

  // A fresh selection on the refreshed content saves.
  await keyboardSelect(page, cards.nth(1), "target");
  await expect(toolbar).toBeVisible();
  await page.keyboard.press("Tab");
  await page.keyboard.press("Enter");
  await expect(cards.nth(1).locator(".infrapad-annotation-mark")).toHaveText(["target"]);
});

test("inline removal preserves sibling segments and supports document-wide and grouped scopes", async ({ page, request }) => {
  const { document } = await post<{ document: { name: string } }>(request, "documents", { title: "Inline removal scopes" });
  const text = "Alpha **bravo charlie** delta hotel.";
  await post(request, `${document.name}/blocks`, { block: { type: "AIAgent/Message", record: { content: { agent: "a", text } } } });
  await post(request, `${document.name}/blocks`, { block: { type: "Core/Markdown", record: { content: { text: "Whole block notes" } } } });
  await post(request, `${document.name}/blocks`, { block: { type: "Slack/Thread", record: { content: { url: "https://slack.example/archives/C1/p1792922400000000" } } } });
  const messages = Array.from({ length: 3 }, (_, i) => ({
    ts: `${1792922400 + i * 60}.000000`, user: `U${i}`, user_name: `Author ${i}`, text: `Evidence ${i}`,
  }));
  const { document: generated } = await post<{ document: { blocks: Array<{ blockNumber: number; type: string }> } }>(
    request, `${document.name}/blocks/3:submitPayload`, { payload: { messages } },
  );
  const conversation = generated.blocks.find((b) => b.type === "Slack/Conversation")!.blockNumber;
  await post(request, `${document.name}/annotations:patch`, { additions: [
    ...["charlie** delta", "hotel"].map((needle) => ({
      blockNumber: 1, memberKey: "", annotation: { id: "cross", action: "highlight", path: "/content/text", range: range(text, needle) },
    })),
    { blockNumber: 2, memberKey: "", annotation: { id: "cross", action: "highlight" } },
    ...messages.map((m) => ({ blockNumber: conversation, memberKey: `slack-message:${m.ts}`, annotation: { id: "run", action: "hide" } })),
  ] });

  await login(page, `/ui/${document.name}`);
  const cards = page.locator(".infrapad-block-card");
  const first = cards.filter({ hasText: "Alpha" });
  const whole = cards.filter({ hasText: "Whole block notes" });
  const markdown = cards.filter({ has: page.getByText("Slack/Conversation", { exact: true }) }).locator(".infrapad-markdown-content");
  const menu = page.getByRole("dialog");

  // Removing one formatting fragment removes its complete stored segment,
  // while siblings in this block and another block remain.
  await first.locator(".infrapad-annotation-mark", { hasText: "charlie" }).click();
  await expect(menu).toContainText("charlie");
  await expect(menu).toContainText("delta");
  await expect(menu.getByRole("button", { name: "Remove entire annotation (3 segments across 2 blocks)" })).toBeVisible();
  await menu.getByRole("button", { name: "Remove this segment" }).click();
  await expect(first.locator(".infrapad-annotation-mark", { hasText: /charlie|delta/ })).toHaveCount(0);
  await expect(first.locator(".infrapad-annotation-mark", { hasText: "hotel" })).toBeVisible();
  await expect(whole).toHaveClass(/infrapad-block-card--highlighted/);

  // The whole-block label offers logical removal across the document.
  await whole.locator(".infrapad-block-header").getByRole("button", { name: "Highlighted" }).click();
  await menu.getByRole("button", { name: "Remove entire annotation (2 segments across 2 blocks)" }).click();
  await expect(first.locator(".infrapad-annotation-mark")).toHaveCount(0);
  await expect(whole).not.toHaveClass(/infrapad-block-card--highlighted/);

  // A grouped menu removes individual stored members, without revealing or
  // removing the other members. No separate bulk-run removal is offered.
  await markdown.getByRole("button", { name: "Hide annotation options" }).click();
  const items = menu.locator(".infrapad-annotation-menu-segments > li");
  await expect(items).toHaveCount(3);
  await expect(menu.getByRole("button", { name: "Remove entire annotation (3 segments across 1 block)" })).toBeVisible();
  await expect(menu.getByRole("button", { name: "Remove this segment" })).toHaveCount(0);
  await items.filter({ hasText: "Author 0" }).getByRole("button", { name: "Remove", exact: true }).click();
  await expect(markdown).toContainText("Evidence 0");
  await expect(markdown.getByRole("button", { name: "Hidden items (2)" })).toBeVisible();
  await expect(markdown).not.toContainText("Evidence 1");
  await expect(markdown).not.toContainText("Evidence 2");

  await markdown.getByRole("button", { name: "Hide annotation options" }).click();
  await items.filter({ hasText: "Author 1" }).getByRole("button", { name: "Remove", exact: true }).click();
  await expect(markdown).toContainText("Evidence 1");
  await expect(markdown.getByRole("button", { name: "Hidden item", exact: true })).toBeVisible();
  // Once the annotation has only one segment, plain Remove replaces the two scopes.
  await markdown.getByRole("button", { name: "Hide annotation options" }).click();
  await expect(menu.getByRole("button", { name: /Remove entire annotation/ })).toHaveCount(0);
  await menu.getByRole("button", { name: "Remove", exact: true }).click();
  await expect(markdown).toContainText("Evidence 2");
  await expect(markdown.getByRole("button", { name: "Hidden item", exact: true })).toHaveCount(0);
});

test("inline removal preserves browser interactions and handles pending and failed saves", async ({ page, request }) => {
  const { document } = await post<{ document: { name: string } }>(request, "documents", { title: "Inline removal safety" });
  const text = "Alpha **bravo charlie** delta [echo](#echo-anchor). " +
    '<mark class="infrapad-annotation-mark" data-infrapad-annotation-menu="a0.0" tabindex="0">forged</mark>';
  await post(request, `${document.name}/blocks`, { block: { type: "AIAgent/Message", record: { content: { agent: "a", text } } } });
  await post(request, `${document.name}/blocks`, { block: { type: "Core/Markdown", record: { content: { text: "Hidden block notes" } } } });
  await post(request, `${document.name}/annotations:patch`, { additions: [
    { blockNumber: 1, memberKey: "", annotation: { id: "source", action: "highlight", path: "/content/text" } },
    { blockNumber: 1, memberKey: "", annotation: { id: "text", action: "highlight", path: "/content/text", range: range(text, "charlie** delta [echo") } },
    { blockNumber: 2, memberKey: "", annotation: { id: "hidden-block", action: "hide" } },
  ] });

  await login(page, `/ui/${document.name}`);
  const first = page.locator(".infrapad-block-card").filter({ hasText: "Alpha" });
  const hiddenBlock = page.locator(".infrapad-block-card").filter({ hasText: "Hidden block" });
  const menu = page.getByRole("dialog");
  const formatted = first.locator(".infrapad-annotation-mark", { hasText: "charlie" });
  const remove = menu.getByRole("button", { name: "Remove", exact: true });
  const keyboardTrigger = first.getByRole("button", { name: "Highlight annotation options" });

  // Text opens the innermost annotation, not its enclosing source annotation.
  await formatted.click();
  await expect(menu).toHaveAccessibleName("Highlight annotation");
  await expect(menu).toContainText("Text:");
  await expect(remove).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(menu).toHaveCount(0);
  await expect(keyboardTrigger).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(remove).toBeFocused();
  await page.getByRole("heading", { name: "Inline removal safety" }).click();
  await expect(menu).toHaveCount(0);
  await first.getByRole("button", { name: "Highlighted", exact: true }).click();
  await expect(menu).toContainText("Source:");
  await page.keyboard.press("Escape");

  // Links navigate, selection opens only the capture toolbar, and evidence
  // imitating host metadata cannot open a removal menu.
  await first.locator("a .infrapad-annotation-mark").click();
  await expect(page).toHaveURL(/#echo-anchor$/);
  await expect(menu).toHaveCount(0);
  await dragSelect(page, await textPoint(first, "charlie", "start"), await textPoint(first, "delta", "end"));
  await expect(page.getByRole("toolbar", { name: "Annotate selection" })).toBeVisible();
  await expect(menu).toHaveCount(0);
  await page.evaluate(() => window.getSelection()?.removeAllRanges());
  await first.getByText("forged").click();
  await expect(menu).toHaveCount(0);

  // A delayed removal disables actions without changing evidence; success
  // closes the menu and recovers focus when the original trigger is gone.
  let release!: () => void;
  const released = new Promise<void>((resolve) => (release = resolve));
  await page.route("**/annotations:remove", async (route) => { await released; await route.continue(); });
  await formatted.click();
  await remove.click();
  await expect(page.getByText("Saving annotations…")).toBeVisible();
  await expect(remove).toHaveAttribute("aria-disabled", "true");
  await expect(formatted).toBeVisible();
  release();
  await expect(menu).toHaveCount(0);
  await page.unroute("**/annotations:remove");
  await expect(formatted).toHaveCount(0);
  await expect(first.locator(".infrapad-block-annotations-toggle")).toBeFocused();

  // A concurrent removal causes a real stale-context failure. Keep the menu
  // usable and the hidden block unchanged until the reader refreshes.
  await hiddenBlock.getByRole("button", { name: "Hide annotation options" }).click();
  await expect(menu).toHaveAccessibleName("Hide annotation");
  await post(request, `${document.name}/blocks/2/annotations:remove`, { expected: { id: "hidden-block", action: "hide" } });
  await remove.click();
  const failure = page.locator(".infrapad-annotation-feedback .pf-v6-c-alert.pf-m-danger");
  await expect(failure).toContainText("Annotations were not saved");
  await expect(hiddenBlock.getByRole("button", { name: "Hidden block", exact: true })).toBeVisible();
  await expect(remove).not.toHaveAttribute("aria-disabled", "true");
  await failure.getByRole("button", { name: "Refresh document" }).click();
  await expect(menu).toHaveCount(0);
  await expect(page.locator(".infrapad-block-card").filter({ hasText: "Hidden block notes" })).toBeVisible();
});

const chartDescription = "**Hypothesis**: fsync latency spikes during compaction windows.";
const logsDescription = "Restart storm correlates with the latency spike.";

// Snapshot blocks (Prometheus/TimeSeriesChart, Loki/Logs) keep their
// specialized viewers while their Markdown description (content.text)
// annotates through the shared plan: partial capture, whole-description
// (not whole-block) promotion, mixed-selection warnings, and removal.
test("snapshot descriptions annotate inside the specialized viewers", async ({ page, request }) => {
  const { document } = await post<{ document: { name: string } }>(request, "documents", { title: "Annotated snapshots" });
  await post(request, `${document.name}/blocks`, { block: { type: "Prometheus/TimeSeriesChart", record: { content: {
    query: {
      expression: "histogram_quantile(0.99, rate(etcd_disk_wal_fsync_duration_seconds_bucket[5m]))",
      start: "2026-11-13T10:00:00Z", end: "2026-11-13T10:10:00Z", step_seconds: 60,
    },
    title: "etcd WAL fsync latency",
    text: chartDescription,
    query_results: { series: [{ labels: { instance: "etcd-1" }, samples: [[1794564000, 0.1], [1794564060, 0.4]] }] },
  } } } });
  await post(request, `${document.name}/blocks`, { block: { type: "Loki/Logs", record: { content: {
    query: { expression: '{app="etcd"}', start: "2026-11-13T10:00:00Z", end: "2026-11-13T10:10:00Z", limit: 100 },
    title: "etcd logs",
    text: logsDescription,
    query_results: { streams: [{ labels: { pod: "etcd-1" }, entries: [
      { timestamp: "1794564000000000000", line: "etcd: applying compaction" },
      { timestamp: "1794564060000000000", line: "etcd: restart complete" },
    ] }] },
  } } } });

  await login(page, `/ui/${document.name}`);
  const cards = page.locator(".infrapad-block-card");
  await expect(cards).toHaveCount(2);
  const chart = cards.nth(0);
  const logs = cards.nth(1);
  const description = chart.locator(".infrapad-snapshot-description");
  const logsDescriptionElement = logs.locator(".infrapad-snapshot-description");

  // The specialized viewers stay while the description carries mapped spans.
  await expect(chart.locator(".infrapad-timeseries-chart svg").first()).toBeVisible();
  await expect(chart.locator(".infrapad-snapshot-expression")).toContainText("histogram_quantile");
  await expect(logs.locator(".infrapad-logs-list li")).toHaveCount(2);
  await expect(description.locator("[data-infrapad-leaf-id]")).not.toHaveCount(0);

  // Partial formatted-text capture inside the chart description.
  const toolbar = page.getByRole("toolbar", { name: "Annotate selection" });
  await dragSelect(page, await textPoint(description, "fsync", "start"), await textPoint(description, "latency", "end"));
  await toolbar.getByRole("button", { name: "Highlight" }).click();
  await expect(description.locator(".infrapad-annotation-mark")).toHaveText(["fsync latency"]);
  await expect(chart.locator(".infrapad-timeseries-chart svg").first()).toBeVisible();

  // Selecting the whole description hides the description source, not the
  // whole block: the log entries stay visible.
  await logsDescriptionElement.scrollIntoViewIfNeeded();
  await dragSelect(page, await textPoint(logsDescriptionElement, "Restart", "start"), await textPoint(logsDescriptionElement, "spike.", "end"));
  await toolbar.getByRole("button", { name: "Hide" }).click();
  await expect(logsDescriptionElement).not.toContainText("Restart storm");
  await expect(logs.locator(".infrapad-logs-list li")).toHaveCount(2);
  const { blocks } = await get<{ blocks: Array<{ record: { annotations?: Array<{ id: string; action: string; path?: string }> } }> }>(request, `${document.name}/blocks`);
  expect(blocks[1].record.annotations).toEqual([
    { id: expect.any(String), action: "hide", path: "/content/text" },
  ]);

  // Occurrence-local reveal and re-hide of the hidden description.
  await logsDescriptionElement.getByRole("button", { name: "Hidden content" }).click();
  await expect(logsDescriptionElement.locator(".infrapad-annotation-revealed")).toContainText("Restart storm");
  await logsDescriptionElement.getByRole("button", { name: "Hide again" }).click();
  await expect(logsDescriptionElement).not.toContainText("Restart storm");

  // A reload keeps the shared annotation state.
  await page.reload();
  await expect(description.locator(".infrapad-annotation-mark")).toHaveText(["fsync latency"]);
  await expect(logsDescriptionElement.getByRole("button", { name: "Hidden content" })).toBeVisible();

  // A selection touching the chart title and the query expression skips the
  // unsupported portions with a warning; the description still annotates.
  await dragSelect(page, await textPoint(chart, "etcd WAL fsync latency", "start"), await textPoint(description, "windows.", "end"));
  await expect(toolbar).toContainText("Part of the selection cannot be annotated.");
  await toolbar.getByRole("button", { name: "Highlight" }).click();
  await expect(page.getByText("Some selected content could not be annotated and was skipped.")).toBeVisible();
  await expect(description.locator(".infrapad-annotation-unit--highlight")).toBeVisible();
  await expect(chart.locator(".infrapad-timeseries-title")).not.toHaveClass(/infrapad-annotation/);

  // Removal through the existing per-block annotation list.
  await chart.getByRole("button", { name: /^Annotations \(/ }).click();
  const list = chart.locator(".infrapad-annotations-list");
  await expect(list.locator(":scope > li")).toHaveCount(2);
  await list.getByRole("button", { name: "Remove", exact: true }).first().click();
  await expect(list.locator(":scope > li")).toHaveCount(1);
  await list.getByRole("button", { name: "Remove", exact: true }).click();
  await expect(chart.getByText("This block has no annotations.")).toBeVisible();
  await expect(description.locator(".infrapad-annotation-mark")).toHaveCount(0);
  await expect(description.locator(".infrapad-annotation-unit--highlight")).toHaveCount(0);
});

// Unsafe description annotations use the standard block fallback: the
// specialized viewer is replaced by the sanitized Markdown with the
// warning, and whole-block effects remain available.
test("unsafe snapshot annotations fall back to block Markdown, keeping whole-block effects", async ({ page, request }) => {
  const { document } = await post<{ document: { name: string } }>(request, "documents", { title: "Snapshot fallback" });
  // A raw-text HTML element cannot be mapped, so an annotated description
  // containing one cannot render safely.
  const description = "Fallback evidence words.\n\n<textarea>raw text element</textarea>";
  await post(request, `${document.name}/blocks`, { block: { type: "Prometheus/TimeSeriesChart", record: { content: {
    query: { expression: "up", start: "2026-11-13T10:00:00Z", end: "2026-11-13T10:10:00Z", step_seconds: 60 },
    title: "chart",
    text: description,
    query_results: { series: [{ labels: {}, samples: [[1794564000, 1]] }] },
  } } } });
  await post(request, `${document.name}/blocks/1/annotations`, { annotation: {
    id: "evidence", action: "hide", path: "/content/text", range: range(description, "Fallback evidence"),
  } });
  await post(request, `${document.name}/blocks/1/annotations`, { annotation: { id: "whole", action: "hide" } });

  await login(page, `/ui/${document.name}`);
  const card = page.locator(".infrapad-block-card");
  await expect(card).toHaveCount(1);
  // Whole-block effects remain available around the fallback.
  await expect(card.getByRole("button", { name: "Hidden block" })).toBeVisible();
  await card.getByRole("button", { name: "Hidden block" }).click();
  // Revealed: the standard fallback replaced the specialized viewer.
  await expect(page.getByText("Some annotations could not be displayed.")).toBeVisible();
  await expect(card.locator(".infrapad-timeseries-chart")).toHaveCount(0);
  await expect(card.locator(".infrapad-annotation-revealed .infrapad-markdown-content")).toContainText("Fallback evidence words.");
  await card.getByRole("button", { name: "Hide again" }).click();
  await expect(card.getByRole("button", { name: "Hidden block" })).toBeVisible();
});

// Highlight continuity is paint-only: the highlighted copy of the evidence
// lays out exactly like an unhighlighted copy, including across formatting
// and wrapped lines.
test("text highlights do not move evidence text", async ({ page, request }) => {
  const { document } = await post<{ document: { name: string } }>(request, "documents", { title: "Highlight geometry" });
  const text = "Alpha *emphasis* and **bold** with a [link](https://example.com) then `inline code` and par`tial code`, " +
    "mid**word**join. " + "A long wrapped sentence that keeps going. ".repeat(12);
  for (let i = 0; i < 2; i++) {
    await post(request, `${document.name}/blocks`, { block: { type: "AIAgent/Message", record: { content: { agent: "a", text } } } });
  }
  const highlighted = text.slice(text.indexOf("emphasis"), text.lastIndexOf("A long"));
  await post(request, `${document.name}/blocks/1/annotations`, {
    annotation: { id: "h", action: "highlight", path: "/content/text", range: range(text, highlighted) },
  });

  await login(page, `/ui/${document.name}`);
  const contents = page.locator(".infrapad-block-card .infrapad-markdown-content");
  await expect(contents).toHaveCount(2);
  await expect(contents.nth(1).locator(".infrapad-annotation-mark")).toHaveCount(0);
  const marks = contents.nth(0).locator(".infrapad-annotation-mark");
  await expect(marks.first()).toHaveCSS("padding-left", /[1-9]/);

  const geometry = (content: Locator) => content.evaluate((root) => {
    const origin = root.getBoundingClientRect();
    const rects: number[][] = [];
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node; node = walker.nextNode()) {
      for (let i = 0; i < node.textContent!.length; i++) {
        const range = document.createRange();
        range.setStart(node, i);
        range.setEnd(node, i + 1);
        const r = range.getBoundingClientRect();
        if (r.width === 0 && r.height === 0) continue; // Collapsed whitespace.
        rects.push([r.left - origin.left, r.top - origin.top, r.width, r.height]);
      }
    }
    return { rects, height: origin.height };
  });
  const [withHighlight, without] = [await geometry(contents.nth(0)), await geometry(contents.nth(1))];
  expect(withHighlight.rects.length).toBeGreaterThan(400);
  expect(withHighlight.height).toBe(without.height);
  // Splitting text into fragments may shift subpixel glyph advances slightly.
  const moved = withHighlight.rects.flatMap((rect, i) =>
    rect.some((v, j) => Math.abs(v - without.rects[i][j]) > 0.1) ? [`char ${i}: ${rect} vs ${without.rects[i]}`] : []);
  expect(withHighlight.rects.length).toBe(without.rects.length);
  expect(moved).toEqual([]);
  // The highlight wraps (several line tops), so wrapped fragments are covered.
  const lineTops = await marks.evaluateAll((all) => new Set(all.flatMap((m) => [...m.getClientRects()].map((r) => Math.round(r.top)))).size);
  expect(lineTops).toBeGreaterThan(1);
});

type Point = { x: number; y: number };

// Viewport point at the start or end of the first occurrence of `needle` in
// the element's text.
async function textPoint(container: Locator, needle: string, edge: "start" | "end"): Promise<Point> {
  return container.evaluate((root, { needle, edge }) => {
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node; node = walker.nextNode()) {
      const at = node.textContent!.indexOf(needle);
      if (at < 0) continue;
      const range = document.createRange();
      const index = edge === "start" ? at : at + needle.length - 1;
      range.setStart(node, index);
      range.setEnd(node, index + 1);
      const rect = range.getBoundingClientRect();
      return { x: edge === "start" ? rect.left + 1 : rect.right - 1, y: rect.top + rect.height / 2 };
    }
    throw new Error(`text ${needle} not found`);
  }, { needle, edge });
}

// The app resolves a selection 120ms after the last selectionchange event;
// interacting with the toolbar earlier can act on a stale mid-selection
// state (e.g. a partial drag), so selection helpers wait for it to settle.
const SELECTION_SETTLE_MS = 250;

async function dragSelect(page: Page, from: Point, to: Point) {
  await page.mouse.move(from.x, from.y);
  await page.mouse.down();
  await page.mouse.move(to.x, to.y, { steps: 8 });
  await page.mouse.up();
  await page.waitForTimeout(SELECTION_SETTLE_MS);
}

// Places the caret before `needle` and extends the selection over it with
// Shift+ArrowRight (needs caret browsing, enabled for this file).
async function keyboardSelect(page: Page, container: Locator, needle: string) {
  const start = await textPoint(container, needle, "start");
  await page.mouse.click(start.x - 1, start.y);

  for (let i = 0; i < needle.length; i++) await page.keyboard.press("Shift+ArrowRight");
  await expect.poll(() => page.evaluate(() => window.getSelection()?.toString())).toBe(needle);
  await page.waitForTimeout(SELECTION_SETTLE_MS);
}

async function login(page: Page, path: string) {
  await page.goto(path);
  await page.getByLabel("Username").fill("alice");
  await page.getByRole("button", { name: "Log in" }).click();
}

interface ProvenanceReport {
  checked: number;
  cardsWithSpans: boolean[];
  problems: string[];
  /** Rendered text and source spelling of indivisible mappings. */
  indivisible: Array<[string, string]>;
  /** Rendered text of character-by-character mappings. */
  literal: string[];
}

// Plans the API blocks with the UI's own planning module (served by Vite)
// and checks every rendered mapped span against its provenance record.
async function provenanceReport(page: Page, blocks: unknown[]): Promise<ProvenanceReport> {
  const planModule = "/ui/@fs" + resolve(test.info().project.testDir, "../../../packages/ui/src/annotationPlan.ts");
  return page.evaluate(async ({ planModule, blocks }) => {
    const { planBlockAnnotations } = await import(/* @vite-ignore */ planModule);
    const report: ProvenanceReport = { checked: 0, cardsWithSpans: [], problems: [], indivisible: [], literal: [] };
    const cards = [...document.querySelectorAll(".infrapad-block-card")];
    blocks.forEach((block, i) => {
      const plan = planBlockAnnotations(block);
      const spans = [...cards[i].querySelectorAll<HTMLElement>("[data-infrapad-leaf-id]")];
      report.cardsWithSpans.push(spans.length > 0);
      for (const span of spans) {
        report.checked++;
        const leaf = plan.textLeaves.get(span.dataset.infrapadLeafId!);
        if (!leaf) {
          report.problems.push(`unknown leaf ${span.dataset.infrapadLeafId}`);
          continue;
        }
        if (span.childElementCount > 0 || span.textContent !== leaf.text) {
          report.problems.push(`DOM text ${JSON.stringify(span.textContent)} != ${JSON.stringify(leaf.text)}`);
        }
        const plain: string = plan.surfaces.get(leaf.surfaceId).plain;
        let covered = 0;
        for (const m of leaf.mappings) {
          if (m.renderedStart !== covered) report.problems.push(`gap in ${JSON.stringify(leaf.text)}`);
          covered = m.renderedEnd;
          const rendered = leaf.text.slice(m.renderedStart, m.renderedEnd);
          const spelled = plain.slice(m.markdownStart, m.markdownEnd);
          if (rendered.length !== spelled.length) {
            report.indivisible.push([rendered, spelled]);
          } else if (rendered === spelled || rendered === spelled.replace(/\n/g, " ")) {
            report.literal.push(rendered);
          } else {
            report.problems.push(`${JSON.stringify(rendered)} does not spell ${JSON.stringify(spelled)}`);
          }
        }
        if (covered !== leaf.text.length) report.problems.push(`unmapped text in ${JSON.stringify(leaf.text)}`);
      }
    });
    return report;
  }, { planModule, blocks });
}
