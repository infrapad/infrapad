// Annotation authoring in the document view: whole-block header actions, a
// contextual selection toolbar, a block-accessible annotation list with
// segment and logical removal, a contextual annotation menu opened from
// displayed annotations (same removal scopes), and save feedback. The document page owns
// the document state; useAnnotationAuthoring coordinates selections across
// the blocks' presentations (each resolved against its own render plan) and
// serializes annotation writes. Rendering changes only after the server
// returns the transaction-captured document; failures keep the document
// visible and are never retried automatically.

import {
  Alert,
  AlertActionCloseButton,
  AlertActionLink,
  AlertGroup,
  Button,
  Label,
  List,
  ListItem,
  Spinner,
} from "@patternfly/react-core";
import { createContext, useCallback, useContext, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import type { ReactNode, RefObject } from "react";
import { createPortal } from "react-dom";

import { blockSegments, newAnnotationId, prepareAnnotationAction, segmentPath } from "./annotationActions.js";
import type { AnnotationPatch, StoredSegment } from "./annotationActions.js";
import type { BlockRenderPlan } from "./annotationPlan.js";
import { resolveDocumentSelection } from "./annotationSelection.js";
import type { AnnotationTarget, BlockSelectionContext, ResolvedSelection } from "./annotationSelection.js";
import { InfrapadApiError } from "./api.js";
import type { AnnotationMutationResponse, InfrapadAnnotation, InfrapadBlock, InfrapadDocument } from "./api.js";
import { useInfrapadClient } from "./infrapadClient.js";
import { flattenSourceSpans, parseSourceMarkup, SourceMarkupError, utf8OffsetToIndex } from "./sourceMarkup.js";

type Action = InfrapadAnnotation["action"];

interface Feedback {
  variant: "info" | "warning" | "danger";
  title: string;
  /** Offer refreshing the document (conflicts, uncertain outcomes). */
  refresh?: boolean;
}

/** A browser selection waiting for an action. */
interface PendingSelection {
  resolved: ResolvedSelection;
  /** Selected DOM range (positions the toolbar). */
  range: Range;
}

interface AnnotationAuthoring {
  document: InfrapadDocument;
  saving: boolean;
  pending?: PendingSelection;
  registerBlock(blockNumber: number, context: BlockSelectionContext | undefined): void;
  applyAction(targets: AnnotationTarget[], action: Action, skipped: boolean): void;
  applyToSelection(action: Action): void;
  /** Resolves to whether the removal was saved. */
  removeSegment(segment: StoredSegment): Promise<boolean>;
  /** Resolves to whether the removal was saved. */
  removeLogical(annotationId: string): Promise<boolean>;
}

const AnnotationAuthoringContext = createContext<AnnotationAuthoring | null>(null);
// Stable block registration, separate so registering does not re-render
// blocks whenever authoring state changes.
const BlockRegistryContext = createContext<AnnotationAuthoring["registerBlock"] | null>(null);

const SKIPPED_WARNING = "Some selected content could not be annotated and was skipped.";

/**
 * Document-level authoring state for the document page. `refresh` reloads
 * the document without hiding it.
 */
export function useAnnotationAuthoring(
  docId: string,
  document: InfrapadDocument | null,
  setDocument: (document: InfrapadDocument) => void,
  refresh: () => Promise<void>,
) {
  const client = useInfrapadClient();
  const contexts = useRef(new Map<number, BlockSelectionContext>());
  const [saving, setSaving] = useState(false);
  const savingRef = useRef(false);
  const [feedback, setFeedback] = useState<Feedback[]>([]);
  const [pending, setPending] = useState<PendingSelection>();

  const registerBlock = useCallback((blockNumber: number, context: BlockSelectionContext | undefined) => {
    if (context) contexts.current.set(blockNumber, context);
    else contexts.current.delete(blockNumber);
  }, []);

  // A pending selection belongs to the plans that produced it; a new
  // document replaces them.
  useEffect(() => setPending(undefined), [document]);

  useEffect(() => {
    if (!document) return;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const update = () => {
      const selection = window.getSelection();
      if (!selection || selection.rangeCount === 0 || selection.isCollapsed) {
        setPending(undefined);
        return;
      }
      const range = selection.getRangeAt(0).cloneRange();
      const ordered = (document.blocks ?? []).flatMap((b) => contexts.current.get(b.blockNumber) ?? []);
      const resolved = resolveDocumentSelection(range, ordered);
      if (!resolved) {
        setPending(undefined);
        return;
      }
      setPending({ resolved, range });
    };
    const onChange = () => {
      clearTimeout(timer);
      timer = setTimeout(update, 120);
    };
    window.document.addEventListener("selectionchange", onChange);
    return () => {
      clearTimeout(timer);
      window.document.removeEventListener("selectionchange", onChange);
    };
  }, [document]);

  // Serialized write; the returned document replaces the current one.
  const write = useCallback(async (request: () => Promise<AnnotationMutationResponse>, after: Feedback[] = []): Promise<boolean> => {
    if (savingRef.current) return false;
    savingRef.current = true;
    setSaving(true);
    setFeedback([]);
    try {
      const { document: updated } = await request();
      setDocument(updated);
      window.getSelection()?.removeAllRanges();
      setFeedback(after);
      return true;
    } catch (err) {
      setFeedback([...after, saveFailure(err)]);
      return false;
    } finally {
      savingRef.current = false;
      setSaving(false);
    }
  }, [setDocument]);

  const applyAction = useCallback((targets: AnnotationTarget[], action: Action, skipped: boolean) => {
    if (!document || savingRef.current) return;
    const warnings: Feedback[] = skipped ? [{ variant: "warning", title: SKIPPED_WARNING }] : [];
    if (targets.length === 0) {
      setFeedback([{ variant: "warning", title: "Nothing in the selection can be annotated. No changes were saved." }]);
      return;
    }
    const patch: AnnotationPatch = prepareAnnotationAction(document.blocks ?? [], targets, action, newAnnotationId());
    if (patch.removals.length === 0 && patch.additions.length === 0) {
      setFeedback([...warnings, { variant: "info", title: action === "highlight" ? "Already highlighted." : "Already hidden." }]);
      return;
    }
    void write(() => client.applyAnnotationPatch(docId, patch), warnings);
  }, [client, docId, document, write]);

  const applyToSelection = useCallback((action: Action) => {
    if (!pending) return;
    // Resolved against plans that are no longer rendered: never reinterpret.
    const stale = [...pending.resolved.plans].some(([n, plan]) => contexts.current.get(n)?.plan !== plan);
    if (stale) {
      setPending(undefined);
      setFeedback([{ variant: "warning", title: "The document changed. Select the content again." }]);
      return;
    }
    applyAction(pending.resolved.targets, action, pending.resolved.skipped);
  }, [applyAction, pending]);

  const removeSegment = useCallback((segment: StoredSegment) =>
    write(() => client.removeAnnotation(docId, segment)), [client, docId, write]);

  const removeLogical = useCallback((annotationId: string) =>
    write(() => client.removeLogicalAnnotation(docId, annotationId)), [client, docId, write]);

  const authoring = useMemo<AnnotationAuthoring | null>(() => document && {
    document, saving, pending, registerBlock, applyAction, applyToSelection, removeSegment, removeLogical,
  }, [document, saving, pending, registerBlock, applyAction, applyToSelection, removeSegment, removeLogical]);

  const onRefresh = useCallback(async () => {
    setFeedback([]);
    window.getSelection()?.removeAllRanges();
    await refresh();
  }, [refresh]);

  const feedbackAlerts = (
    <AnnotationFeedback
      feedback={feedback}
      saving={saving}
      onClose={(i) => setFeedback((current) => current.filter((_, n) => n !== i))}
      onRefresh={onRefresh}
    />
  );
  return { authoring, feedbackAlerts };
}

function saveFailure(err: unknown): Feedback {
  if (err instanceof InfrapadApiError) {
    if (err.status === 409) {
      return {
        variant: "danger",
        title: `Annotations were not saved: the document changed (${err.message}). Refresh and select the content again.`,
        refresh: true,
      };
    }
    return { variant: "danger", title: `Annotations were not saved: ${err.message}` };
  }
  // The request may have reached the server; the outcome is unknown.
  return {
    variant: "danger",
    title: `Saving annotations failed (${err instanceof Error ? err.message : String(err)}). The change may or may not have been applied; refresh to see the current document.`,
    refresh: true,
  };
}

export function AnnotationAuthoringProvider({ value, children }: { value: AnnotationAuthoring | null; children: ReactNode }) {
  return (
    <BlockRegistryContext.Provider value={value?.registerBlock ?? null}>
      <AnnotationAuthoringContext.Provider value={value}>{children}</AnnotationAuthoringContext.Provider>
    </BlockRegistryContext.Provider>
  );
}

function useAuthoring(): AnnotationAuthoring | null {
  return useContext(AnnotationAuthoringContext);
}

/** Registers a block body and the plan its presentation was rendered from. */
export function useBlockSelectionContext(blockNumber: number, root: RefObject<HTMLDivElement | null>, plan: BlockRenderPlan | undefined) {
  const register = useContext(BlockRegistryContext);
  useLayoutEffect(() => {
    if (!register || !root.current) return;
    register(blockNumber, { blockNumber, root: root.current, plan });
    return () => register(blockNumber, undefined);
  }, [register, blockNumber, root, plan]);
}

/** Persistent save feedback; errors stay until dismissed or the next write. */
function AnnotationFeedback({ feedback, saving, onClose, onRefresh }: {
  feedback: Feedback[];
  saving: boolean;
  onClose: (index: number) => void;
  onRefresh: () => void;
}) {
  return (
    <AlertGroup isToast isLiveRegion className="infrapad-annotation-feedback">
      {saving && <Alert variant="info" isInline title="Saving annotations…" customIcon={<Spinner size="md" />} />}
      {feedback.map((f, i) => (
        <Alert
          key={i}
          variant={f.variant}
          title={f.title}
          actionClose={<AlertActionCloseButton onClose={() => onClose(i)} />}
          actionLinks={f.refresh ? <AlertActionLink onClick={onRefresh}>Refresh document</AlertActionLink> : undefined}
        />
      ))}
    </AlertGroup>
  );
}

/**
 * Contextual toolbar for the pending selection, floating next to it. It is
 * rendered into the document body (page containers may establish their own
 * fixed-position containing block) and receives focus on Tab while the
 * selection is pending.
 */
export function SelectionToolbar() {
  const authoring = useAuthoring();
  const pending = authoring?.pending;
  const [position, setPosition] = useState<{ top: number; left: number }>();
  const toolbar = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!pending) return;
    // Clicked text focuses the page's main container, so sequential focus
    // navigation would not lead from the selection to the toolbar.
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== "Tab" || event.shiftKey || event.altKey || event.ctrlKey || event.metaKey) return;
      if (toolbar.current?.contains(window.document.activeElement)) return;
      const first = toolbar.current?.querySelector<HTMLButtonElement>("button:not(:disabled)");
      if (!first) return;
      event.preventDefault();
      first.focus();
    };
    window.document.addEventListener("keydown", onKeyDown);
    return () => window.document.removeEventListener("keydown", onKeyDown);
  }, [pending]);
  useLayoutEffect(() => {
    if (!pending) return;
    const place = () => {
      const rects = pending.range.getClientRects();
      const rect = rects.length > 0 ? rects[rects.length - 1] : pending.range.getBoundingClientRect();
      setPosition({ top: rect.bottom + 6, left: Math.max(8, Math.min(rect.left, window.innerWidth - 220)) });
    };
    place();
    window.addEventListener("scroll", place, true);
    window.addEventListener("resize", place);
    return () => {
      window.removeEventListener("scroll", place, true);
      window.removeEventListener("resize", place);
    };
  }, [pending]);
  if (!authoring || !pending) return null;
  const { saving } = authoring;
  return createPortal(
    <div
      ref={toolbar}
      role="toolbar"
      aria-label="Annotate selection"
      className="infrapad-selection-toolbar"
      style={position}
      // Keep the browser selection while clicking.
      onMouseDown={(event) => event.preventDefault()}
    >
      <Button variant="secondary" size="sm" isDisabled={saving} onClick={() => authoring.applyToSelection("highlight")}>
        Highlight
      </Button>
      <Button variant="secondary" size="sm" isDisabled={saving} onClick={() => authoring.applyToSelection("hide")}>
        Hide
      </Button>
      {saving && <Spinner size="sm" aria-label="Saving annotations" />}
      {pending.resolved.skipped && (
        <span className="infrapad-selection-toolbar-note">Part of the selection cannot be annotated.</span>
      )}
    </div>,
    window.document.body,
  );
}

/** Whole-block Highlight/Hide header actions and the annotations toggle. */
export function BlockAnnotationActions({ block, showList, onToggleList }: {
  block: InfrapadBlock;
  showList: boolean;
  onToggleList: () => void;
}) {
  const authoring = useAuthoring();
  if (!authoring) return null;
  const count = new Set(blockSegments(block).map((s) => s.annotation.id)).size;
  const whole = (action: Action) => authoring.applyAction([{ blockNumber: block.blockNumber, path: "" }], action, false);
  return (
    <span className="infrapad-block-annotation-actions">
      <Button variant="link" isInline size="sm" isDisabled={authoring.saving} onClick={() => whole("highlight")}>
        Highlight block
      </Button>
      {" · "}
      <Button variant="link" isInline size="sm" isDisabled={authoring.saving} onClick={() => whole("hide")}>
        Hide block
      </Button>
      {" · "}
      <Button variant="link" isInline size="sm" className="infrapad-block-annotations-toggle" aria-expanded={showList} onClick={onToggleList}>
        Annotations ({count}){showList ? " ▾" : " ▸"}
      </Button>
    </span>
  );
}

/** Logical annotations touching this block, including all their live segments. */
export function BlockAnnotationsList({ block }: { block: InfrapadBlock }) {
  const authoring = useAuthoring();
  const describe = useSegmentDescriptions(authoring?.document);
  if (!authoring) return null;
  const ids = new Set(blockSegments(block).map((s) => s.annotation.id));
  if (ids.size === 0) return <p className="infrapad-annotations-empty">This block has no annotations.</p>;
  const groups = new Map([...ids].map((id) => [id, logicalAnnotationSegments(authoring.document, id)]));
  const renderSegment = (segment: StoredSegment, showAction: boolean) => (
    <div className="infrapad-annotations-row">
      <div>
        {showAction && <AnnotationActionLabel action={segment.annotation.action} />}
        <span className="infrapad-annotations-target">{describe(segment)}</span>
        {segment.blockNumber !== block.blockNumber && (
          <span className="infrapad-annotations-scope"> (outside current block)</span>
        )}
      </div>
      <Button variant="link" isInline size="sm" isDisabled={authoring.saving} onClick={() => authoring.removeSegment(segment)}>
        Remove
      </Button>
    </div>
  );
  return (
    <List isPlain isBordered className="infrapad-annotations-list">
      {[...groups].map(([id, segments]) => {
        return (
          <ListItem key={id} className="infrapad-annotations-item">
            {segments.length === 1 ? renderSegment(segments[0], true) : (
              <>
                <div className="infrapad-annotations-row">
                  <div>
                    <AnnotationActionLabel action={segments[0].annotation.action} />
                    <span className="infrapad-annotations-scope">{segmentsSummary(segments, "in")}</span>
                  </div>
                  <Button variant="link" isInline size="sm" isDisabled={authoring.saving} onClick={() => authoring.removeLogical(id)}>
                    Remove
                  </Button>
                </div>
                <List isPlain className="infrapad-annotations-segments">
                  {segments.map((segment, i) => (
                    <ListItem key={i}>{renderSegment(segment, false)}</ListItem>
                  ))}
                </List>
              </>
            )}
          </ListItem>
        );
      })}
    </List>
  );
}

/** A contextual annotation menu request from a displayed annotation. */
export interface AnnotationMenuRequest {
  action: Action;
  /**
   * Exact stored segments behind the trigger: one, or each member of a
   * grouped hidden run (all sharing one logical ID).
   */
  segments: StoredSegment[];
  /** Positions the menu. */
  trigger: HTMLElement;
  /** Receives focus when the menu is dismissed (the trigger's tab stop). */
  focusTarget: HTMLElement;
}

/** Host annotation menu trigger found at a click or key event target. */
export interface AnnotationMenuTrigger {
  /** Occurrence ID, local to the block's render plan. */
  occurrenceId: string;
  trigger: HTMLElement;
  focusTarget: HTMLElement;
}

const INTERACTIVE_SELECTOR = "a, button, input, select, textarea, label, summary, [contenteditable]";

/**
 * Finds the host-generated annotation menu trigger at `target` within a block
 * `root`. Only sanitizer-verified host markup keeps the
 * data-infrapad-annotation-menu attribute; the innermost trigger wins.
 * Clicked highlighted text yields nothing inside links or embedded controls,
 * or while a selection is being made, so navigation and selection keep their
 * normal behavior.
 */
export function findAnnotationMenuTrigger(target: EventTarget | null, root: HTMLElement): AnnotationMenuTrigger | undefined {
  if (!(target instanceof Element)) return undefined;
  const trigger = target.closest<HTMLElement>("[data-infrapad-annotation-menu]");
  const occurrenceId = trigger?.dataset.infrapadAnnotationMenu;
  if (!trigger || occurrenceId === undefined || !root.contains(trigger)) return undefined;
  if (trigger.tagName !== "MARK") return { occurrenceId, trigger, focusTarget: trigger };
  const interactive = target.closest(INTERACTIVE_SELECTOR);
  if (interactive && root.contains(interactive)) return undefined;
  const selection = window.getSelection();
  if (selection && !selection.isCollapsed) return undefined;
  // The occurrence's keyboard trigger (formatting fragments share it).
  const focusTarget = root.querySelector<HTMLElement>(
    `button[data-infrapad-annotation-menu="${CSS.escape(occurrenceId)}"]`,
  ) ?? trigger;
  return { occurrenceId, trigger, focusTarget };
}

/** The stored whole-block segment, read directly from the block envelope. */
export function wholeBlockSegment(block: Pick<InfrapadBlock, "blockNumber" | "record">): StoredSegment | undefined {
  return blockSegments(block).find((s) => s.memberKey === "" && !s.annotation.path);
}

/**
 * Contextual menu for a displayed annotation, floating next to its trigger.
 * Offers exact removal of each stored segment behind the trigger and, when
 * the logical annotation has several live segments, document-wide logical
 * removal. Choices submit immediately through the serialized authoring
 * writes; they are unavailable while saving. Escape (restoring focus) and
 * outside clicks dismiss it. The owner closes it when the plan or document
 * that produced the request changes, including after a successful removal.
 */
export function AnnotationMenu({ request, onClose }: {
  request: AnnotationMenuRequest;
  onClose: (restoreFocus: boolean) => void;
}) {
  const authoring = useAuthoring();
  const describe = useSegmentDescriptions(authoring?.document);
  const menu = useRef<HTMLDivElement>(null);
  const [position, setPosition] = useState<{ top: number; left: number }>();
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;

  useLayoutEffect(() => {
    const place = () => {
      const rect = request.trigger.getBoundingClientRect();
      const height = menu.current?.offsetHeight ?? 0;
      const width = menu.current?.offsetWidth ?? 0;
      const below = rect.bottom + 6;
      const top = below + height > window.innerHeight && rect.top - height - 6 > 0 ? rect.top - height - 6 : below;
      setPosition({ top, left: Math.max(8, Math.min(rect.left, window.innerWidth - width - 8)) });
    };
    place();
    window.addEventListener("scroll", place, true);
    window.addEventListener("resize", place);
    return () => {
      window.removeEventListener("scroll", place, true);
      window.removeEventListener("resize", place);
    };
  }, [request]);

  useEffect(() => {
    menu.current?.querySelector<HTMLElement>("button")?.focus({ preventScroll: true });
    const onPointerDown = (event: PointerEvent) => {
      const target = event.target as Node;
      // The trigger itself toggles the menu through its owner.
      if (menu.current?.contains(target) || request.trigger.contains(target)) return;
      onCloseRef.current(false);
    };
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Escape") {
        event.preventDefault();
        onCloseRef.current(true);
      } else if (event.key === "Tab" && menu.current?.contains(window.document.activeElement)) {
        // Keep keyboard focus cycling within the menu.
        const buttons = [...menu.current.querySelectorAll<HTMLElement>("button")];
        const edge = event.shiftKey ? buttons[0] : buttons[buttons.length - 1];
        if (window.document.activeElement === edge) {
          event.preventDefault();
          (event.shiftKey ? buttons[buttons.length - 1] : buttons[0]).focus();
        }
      }
    };
    // A selection made elsewhere (e.g. double-clicking highlighted text)
    // dismisses the menu instead of competing with the selection toolbar.
    const onSelectionChange = () => {
      const selection = window.getSelection();
      if (selection && !selection.isCollapsed && !menu.current?.contains(selection.anchorNode)) onCloseRef.current(false);
    };
    window.document.addEventListener("pointerdown", onPointerDown, true);
    window.document.addEventListener("keydown", onKeyDown);
    window.document.addEventListener("selectionchange", onSelectionChange);
    return () => {
      window.document.removeEventListener("pointerdown", onPointerDown, true);
      window.document.removeEventListener("keydown", onKeyDown);
      window.document.removeEventListener("selectionchange", onSelectionChange);
    };
  }, [request]);

  if (!authoring) return null;
  const { saving } = authoring;
  const annotationId = request.segments[0].annotation.id;
  const logical = logicalAnnotationSegments(authoring.document, annotationId);
  // A successful save replaces the document, which closes the menu (and
  // restores focus) through its owner; a failed one keeps it open.
  const remove = (save: () => Promise<boolean>) => {
    if (!saving) void save();
  };
  const run = request.segments.length > 1;
  return createPortal(
    <div
      ref={menu}
      role="dialog"
      aria-label={request.action === "highlight" ? "Highlight annotation" : "Hide annotation"}
      className="infrapad-annotation-menu"
      // Off-screen until measured, still focusable.
      style={position ?? { top: -10000, left: -10000 }}
    >
      <List isPlain className="infrapad-annotation-menu-segments">
        {request.segments.map((segment, i) => (
          <ListItem key={i}>
            <div className="infrapad-annotations-row">
              <div>
                {i === 0 && <AnnotationActionLabel action={request.action} />}
                <span className="infrapad-annotations-target">{describe(segment)}</span>
              </div>
              {run && (
                <Button variant="link" isInline size="sm" isAriaDisabled={saving} onClick={() => remove(() => authoring.removeSegment(segment))}>
                  Remove
                </Button>
              )}
            </div>
          </ListItem>
        ))}
      </List>
      <div className="infrapad-annotation-menu-actions">
        {!run && (
          <Button variant="secondary" size="sm" isAriaDisabled={saving} onClick={() => remove(() => authoring.removeSegment(request.segments[0]))}>
            {logical.length === 1 ? "Remove" : "Remove this segment"}
          </Button>
        )}
        {logical.length > 1 && (
          <Button variant="secondary" isDanger size="sm" isAriaDisabled={saving} onClick={() => remove(() => authoring.removeLogical(annotationId))}>
            Remove entire annotation ({segmentsSummary(logical, "across")})
          </Button>
        )}
        {saving && <Spinner size="sm" aria-label="Saving annotations" />}
      </div>
    </div>,
    window.document.body,
  );
}

function AnnotationActionLabel({ action }: { action: Action }) {
  return (
    <>
      <Label isCompact color={action === "highlight" ? "yellow" : "grey"}>
        {action === "highlight" ? "Highlight" : "Hide"}
      </Label>{" "}
    </>
  );
}

/** Every live segment of a logical annotation across the loaded document. */
function logicalAnnotationSegments(document: InfrapadDocument, annotationId: string): StoredSegment[] {
  return (document.blocks ?? []).flatMap(blockSegments).filter((s) => s.annotation.id === annotationId);
}

/** Document-wide counts, e.g. "4 segments in 3 blocks". */
function segmentsSummary(segments: StoredSegment[], preposition: string): string {
  const blockCount = new Set(segments.map((s) => s.blockNumber)).size;
  return `${segments.length} segments ${preposition} ${blockCount} ${blockCount === 1 ? "block" : "blocks"}`;
}

/** Readable segment descriptions, using each segment's own block's sources. */
function useSegmentDescriptions(document: InfrapadDocument | undefined): (segment: StoredSegment) => string {
  const sourcesByBlock = useMemo(() => new Map(
    (document?.blocks ?? []).map((b) => [b.blockNumber, presentedSources(b)]),
  ), [document?.blocks]);
  return useCallback(
    (segment: StoredSegment) => describeSegment(segment, sourcesByBlock.get(segment.blockNumber) ?? new Map()),
    [sourcesByBlock],
  );
}

/** Canonical source text by record-rooted path, from the block's presentation. */
function presentedSources(block: Pick<InfrapadBlock, "presentation">): Map<string, string> {
  const sources = new Map<string, string>();
  for (const card of block.presentation?.cards ?? []) {
    for (const markup of [card.markdown ?? "", ...(card.fields ?? []).map((f) => f.value)]) {
      try {
        for (const span of flattenSourceSpans(parseSourceMarkup(markup).spans)) {
          if (!sources.has(span.path)) sources.set(span.path, span.text);
        }
      } catch (err) {
        if (!(err instanceof SourceMarkupError)) throw err;
      }
    }
  }
  return sources;
}

/** Readable target of a segment: its kind and the text it covers. */
function describeSegment(segment: StoredSegment, sources: Map<string, string>): string {
  const path = segmentPath(segment);
  if (path === "") return "Entire block";
  const text = sources.get(path);
  const range = segment.annotation.range;
  const kind = range ? "Text" : !segment.annotation.path ? "Item" : "Source";
  if (text === undefined) return `${kind} ${path}`;
  let excerpt = text;
  if (range) {
    const start = utf8OffsetToIndex(text, range.start);
    const end = utf8OffsetToIndex(text, range.end);
    if (start === undefined || end === undefined) return `${kind} ${path}`;
    excerpt = text.slice(start, end);
  }
  excerpt = excerpt.replace(/\s+/g, " ").trim();
  if (excerpt.length > 80) excerpt = excerpt.slice(0, 79) + "…";
  return `${kind}: “${excerpt}”`;
}
