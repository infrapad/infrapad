import { Link, useParams } from "react-router-dom";
import {
  Alert,
  Breadcrumb,
  BreadcrumbItem,
  Bullseye,
  Button,
  Card,
  CardBody,
  CardHeader,
  Content,
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  EmptyState,
  EmptyStateBody,
  EmptyStateFooter,
  Label,
  PageSection,
  Spinner,
  Title,
} from "@patternfly/react-core";
import { memo, useCallback, useEffect, useRef, useState } from "react";
import type { ReactNode } from "react";

import AlertsTimelineChart from "./AlertsTimelineChart.js";
import { blockContent, blockTimestamp } from "./api.js";
import type { InfrapadBlock, InfrapadDocument } from "./api.js";
import { useInfrapadClient } from "./infrapadClient.js";
import BlockRevisionsPanel, { formatDate } from "./BlockRevisionsPanel.js";
import {
  AnnotationAuthoringProvider,
  BlockAnnotationActions,
  BlockAnnotationsList,
  SelectionToolbar,
  useAnnotationAuthoring,
  useBlockSelectionContext,
} from "./AnnotationAuthoring.js";
import { recordAnnotations } from "./annotationPlan.js";
import type { BlockRenderPlan } from "./annotationPlan.js";
import {
  AnnotationsWarning,
  BlockPresentation,
  useBlockRenderPlan,
} from "./Presentation.js";
import type { AlertsMatcherContent } from "./alertsData.js";
import LokiLogs from "./LokiLogs.js";
import type { LokiLogsContent } from "./lokiLogsData.js";
import TimeSeriesChart from "./TimeSeriesChart.js";
import type { TimeSeriesChartContent } from "./timeSeriesChartData.js";

// ---- Helpers ----

function statusColor(
  status: string,
): "blue" | "green" | "grey" | "orange" | "red" {
  switch (status) {
    case "active":
      return "green";
    case "archived":
      return "grey";
    case "published":
      return "green";
    case "progressing":
      return "blue";
    case "deleted":
      return "red";
    default:
      return "blue";
  }
}

function blockTypeLabel(type: string): string {
  switch (type) {
    case "Core/Markdown":
      return "Markdown";
    case "Prometheus/AlertsMatcher":
      return "Alert Matcher";
    case "Prometheus/TimeSeriesChart":
      return "Time Series Chart";
    case "Loki/Logs":
      return "Logs";
    default:
      return type;
  }
}

// ---- Block renderers ----

/** Format a stored query bound with second precision. */
function formatQueryBound(iso: string): string {
  return new Date(iso).toLocaleString(undefined, {
    year: "numeric",
    month: "short",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
  });
}

/** Render an alerts_matcher block as structured data + stored timeline chart. */
function AlertsMatcherBlockContent({
  content,
}: {
  content: AlertsMatcherContent;
}) {
  const { labels_matchers: matchers, since, until } = content;
  const queryResults = content.query_results ?? undefined;
  // "0001-01-01T00:00:00Z" is the Go zero time — treat as "ongoing"
  const isOngoing = !until || until.startsWith("0001-01-01");

  return (
    <>
      <DescriptionList isHorizontal isCompact>
        {matchers && matchers.length > 0 && (
          <DescriptionListGroup>
            <DescriptionListTerm>Matchers</DescriptionListTerm>
            <DescriptionListDescription>
              <div className="infrapad-alert-matchers">
                {matchers.map((m, i) => {
                  const parts = Object.entries(m)
                    .map(
                      ([k, v]) => `${k}=${Array.isArray(v) ? v.join(",") : v}`,
                    )
                    .join(", ");
                  return (
                    <Label
                      key={i}
                      color="blue"
                      isCompact
                      className="pf-v6-u-mr-xs pf-v6-u-mb-xs"
                    >
                      {parts}
                    </Label>
                  );
                })}
              </div>
            </DescriptionListDescription>
          </DescriptionListGroup>
        )}
        <DescriptionListGroup>
          <DescriptionListTerm>Since</DescriptionListTerm>
          <DescriptionListDescription>
            {since ? formatDate(since) : "—"}
          </DescriptionListDescription>
        </DescriptionListGroup>
        <DescriptionListGroup>
          <DescriptionListTerm>Until</DescriptionListTerm>
          <DescriptionListDescription>
            {isOngoing ? (
              <Label color="orange" isCompact>
                Ongoing
              </Label>
            ) : (
              formatDate(until)
            )}
          </DescriptionListDescription>
        </DescriptionListGroup>
        {queryResults && (
          <>
            <DescriptionListGroup>
              <DescriptionListTerm>Snapshot window</DescriptionListTerm>
              <DescriptionListDescription className="infrapad-alerts-query-window">
                <time dateTime={queryResults.start}>
                  {formatQueryBound(queryResults.start)}
                </time>
                {" – "}
                <time dateTime={queryResults.end}>
                  {formatQueryBound(queryResults.end)}
                </time>
              </DescriptionListDescription>
            </DescriptionListGroup>
            <DescriptionListGroup>
              <DescriptionListTerm>Step</DescriptionListTerm>
              <DescriptionListDescription className="infrapad-alerts-query-step">
                {queryResults.step_seconds}s
              </DescriptionListDescription>
            </DescriptionListGroup>
          </>
        )}
      </DescriptionList>

      {/* Stored alerts timeline; never queries Prometheus. */}
      <AlertsTimelineChart queryResults={queryResults} />
    </>
  );
}

/** A specialized (non-presentation) rendering of a block. */
interface SpecializedBlock {
  content: ReactNode;
  /**
   * Plan the content renders its annotatable text from; registered for
   * selection capture. Absent when the content has no annotatable text.
   */
  capturePlan?: BlockRenderPlan;
}

/**
 * Renders a block with its own specialized viewer instead of the host
 * presentation, returning undefined when there is none (or when unsafe
 * annotations require the standard Markdown fallback). It is the only
 * place deciding which block types get a specialized viewer and how they
 * participate in annotation capture.
 */
function renderSpecializedBlock(
  block: InfrapadBlock,
  plan: BlockRenderPlan,
): SpecializedBlock | undefined {
  if (block.type === "Prometheus/AlertsMatcher") {
    const content = blockContent(block) as unknown as AlertsMatcherContent;
    return {
      // No presenter: live source annotations cannot exist; warn about
      // legacy ones instead of silently dropping them.
      content: (
        <>
          {recordAnnotations(block.record).sources.length > 0 && (
            <AnnotationsWarning />
          )}
          <AlertsMatcherBlockContent content={content} />
        </>
      ),
    };
  }
  if (block.type === "Prometheus/TimeSeriesChart" || block.type === "Loki/Logs") {
    // The description renders through the presentation plan, from the same
    // plan capture resolves selections against. Unsafe annotation rendering
    // replaces the specialized viewer with the standard Markdown fallback.
    if (plan.failed) return undefined;
    if (block.type === "Prometheus/TimeSeriesChart") {
      const content = blockContent(block) as unknown as TimeSeriesChartContent;
      return { content: <TimeSeriesChart content={content} plan={plan} />, capturePlan: plan };
    }
    const content = blockContent(block) as unknown as LokiLogsContent;
    return { content: <LokiLogs content={content} plan={plan} />, capturePlan: plan };
  }
  return undefined;
}

/**
 * Whole-block hide: the body collapses behind a local reveal control while
 * the header stays visible. Revealing is temporary and never changes the
 * shared annotation.
 */
function HiddenBlockBody({ children }: { children: ReactNode }) {
  const [revealed, setRevealed] = useState(false);
  const toggle = (
    <button
      type="button"
      className="infrapad-annotation-toggle"
      aria-expanded={revealed}
      onClick={() => setRevealed((prev) => !prev)}
    >
      {revealed ? "Hide again" : "Hidden block"}
    </button>
  );
  if (!revealed) {
    return (
      <div className="infrapad-annotation-unit infrapad-annotation-unit--hidden">
        {toggle}
      </div>
    );
  }
  return (
    <div className="infrapad-annotation-unit infrapad-annotation-unit--revealed">
      {toggle}
      <div className="infrapad-annotation-revealed">{children}</div>
    </div>
  );
}

const BlockCard = memo(function BlockCard({
  block,
  docId,
}: {
  block: InfrapadBlock;
  docId: string;
}) {
  const [showRevisions, setShowRevisions] = useState(false);
  const [showAnnotations, setShowAnnotations] = useState(false);
  const timestamp = blockTimestamp(block);
  const blockAnnotationEffect = recordAnnotations(block.record).block?.action;
  const presentationPlan = useBlockRenderPlan(block);
  const specialized = renderSpecializedBlock(block, presentationPlan);
  const body = useRef<HTMLDivElement>(null);
  // Register provenance for the presentation actually rendered below.
  useBlockSelectionContext(
    block.blockNumber,
    body,
    specialized ? specialized.capturePlan : presentationPlan,
  );
  const content = specialized ? (
    specialized.content
  ) : (
    <BlockPresentation block={block} plan={presentationPlan} />
  );

  return (
    <Card
      isCompact
      className={
        "infrapad-block-card" +
        (blockAnnotationEffect === "highlight"
          ? " infrapad-block-card--highlighted"
          : "")
      }
    >
      <CardHeader
        className="infrapad-block-header"
        actions={{
          actions: (
            <span className="infrapad-block-meta">
              <BlockAnnotationActions
                block={block}
                showList={showAnnotations}
                onToggleList={() => setShowAnnotations((prev) => !prev)}
              />
              {" · "}
              <Button
                variant="link"
                isInline
                size="sm"
                className="infrapad-rev-toggle"
                onClick={() => setShowRevisions((prev) => !prev)}
              >
                rev {block.revisionNumber}
                {showRevisions ? " ▾" : " ▸"}
              </Button>
              {timestamp && (
                <>
                  {" "}
                  ·{" "}
                  <time dateTime={timestamp} title="Event time">
                    {formatDate(timestamp)}
                  </time>
                </>
              )}
              {block.authorId && <> · {block.authorId}</>}
            </span>
          ),
          hasNoOffset: true,
        }}
      >
        <div className="infrapad-block-header-left">
          <Label color="purple" isCompact>
            {blockTypeLabel(block.type)}
          </Label>
          {blockAnnotationEffect === "highlight" && (
            <span className="infrapad-annotation-label">Highlighted</span>
          )}
        </div>
      </CardHeader>
      {showAnnotations && (
        <CardBody className="infrapad-annotations-panel">
          <Title headingLevel="h4" size="md" className="pf-v6-u-mb-sm">
            Annotations
          </Title>
          <BlockAnnotationsList block={block} />
        </CardBody>
      )}
      <CardBody>
        <div ref={body} className="infrapad-block-body">
          {blockAnnotationEffect === "hide" ? (
            <HiddenBlockBody>{content}</HiddenBlockBody>
          ) : (
            content
          )}
        </div>
      </CardBody>
      {showRevisions && (
        <CardBody className="infrapad-revisions-panel">
          <Title headingLevel="h4" size="md" className="pf-v6-u-mb-sm">
            Revision History
          </Title>
          <BlockRevisionsPanel docId={docId} blockNumber={block.blockNumber} />
        </CardBody>
      )}
    </Card>
  );
});

// ---- Page ----

export default function InfrapadDocDetailPage() {
  const client = useInfrapadClient();
  const { docId } = useParams<{ docId: string }>();
  const [document, setDocument] = useState<InfrapadDocument | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  const fetchDocument = useCallback(async () => {
    if (!docId) return;
    setLoading(true);
    setError(null);
    try {
      const resp = await client.getDocument(docId);
      if (!resp.document) throw new Error("Document not found");
      setDocument(resp.document);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to fetch document");
    } finally {
      setLoading(false);
    }
  }, [docId, client]);

  useEffect(() => {
    fetchDocument();
  }, [fetchDocument]);

  // Reloads the document while keeping the current one visible.
  const refreshDocument = useCallback(async () => {
    if (!docId) return;
    try {
      const resp = await client.getDocument(docId);
      if (resp.document) setDocument(resp.document);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to fetch document");
    }
  }, [docId, client]);

  const { authoring, feedbackAlerts } = useAnnotationAuthoring(
    docId ?? "",
    document,
    setDocument,
    refreshDocument,
  );

  if (loading) {
    return (
      <Bullseye>
        <Spinner />
      </Bullseye>
    );
  }

  if (!document) {
    return (
      <PageSection>
        <EmptyState titleText={error ?? "Document not found"} headingLevel="h1">
          <EmptyStateBody>
            The requested document could not be loaded.
          </EmptyStateBody>
          <EmptyStateFooter>
            <Link to=".." relative="path">
              Back to Documents
            </Link>
            <Button variant="link" onClick={fetchDocument}>
              Retry
            </Button>
          </EmptyStateFooter>
        </EmptyState>
      </PageSection>
    );
  }

  const blocks = document.blocks ?? [];

  return (
    <PageSection>
      <Breadcrumb className="pf-v6-u-mb-md">
        <BreadcrumbItem
          render={({ className, ariaCurrent }) => (
            <Link
              to=".."
              relative="path"
              className={className}
              aria-current={ariaCurrent}
            >
              Documents
            </Link>
          )}
        />
        <BreadcrumbItem isActive>{document.title}</BreadcrumbItem>
      </Breadcrumb>

      <div className="infrapad-doc-header">
        <Title headingLevel="h1">{document.title}</Title>
        <div className="infrapad-doc-meta pf-v6-u-mt-sm">
          <Label color={statusColor(document.status)} isCompact>
            {document.status}
          </Label>
          {document.namespace && (
            <Label color="blue" isCompact>
              {document.namespace}
            </Label>
          )}
          <Content component="small">
            Created {formatDate(document.createdAt)}
          </Content>
        </div>
      </div>

      {error && (
        <Alert
          variant="warning"
          title={error}
          isInline
          className="pf-v6-u-mb-md"
          actionClose={
            <Button variant="plain" onClick={fetchDocument}>
              Retry
            </Button>
          }
        />
      )}

      <div className="infrapad-blocks-list">
        {blocks.length === 0 ? (
          <EmptyState titleText="No blocks" headingLevel="h3">
            <EmptyStateBody>
              This document has no content blocks yet.
            </EmptyStateBody>
          </EmptyState>
        ) : (
          <AnnotationAuthoringProvider value={authoring}>
            {blocks.map((block) => (
              <BlockCard key={block.blockNumber} block={block} docId={docId!} />
            ))}
            <SelectionToolbar />
          </AnnotationAuthoringProvider>
        )}
      </div>
      {feedbackAlerts}
    </PageSection>
  );
}
