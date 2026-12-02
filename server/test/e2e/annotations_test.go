package e2e

// Annotation scenarios through the real HTTP gateway and gRPC transport:
// a coordinated atomic patch across blocks (annotation_patch), and
// description annotations on Prometheus/TimeSeriesChart and Loki/Logs
// (annotation_snapshot) — source exposure, target acceptance/rejection,
// and preservation across results-only refreshes.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	pb "github.com/infrapad/infrapad/proto/gen/go/infrapad/v1alpha1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
)

func TestAnnotationPatch(t *testing.T) {
	ctx := context.Background()
	conn, err := grpc.NewClient(grpcAddr(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	client := pb.NewInfrapadServiceClient(conn)

	docName := helperCreateDocument(t, client)
	text := "alpha beta gamma"
	fingerprint := func(s string) string {
		sum := sha256.Sum256([]byte(s))
		return "sha256:" + hex.EncodeToString(sum[:])
	}
	var numbers []int32
	for range 2 {
		resp, err := client.AddBlock(ctx, &pb.AddBlockRequest{Parent: docName, Block: &pb.Block{
			Type: "AIAgent/Message", Record: contentRecord(t, map[string]any{"agent": "bot", "text": text}),
		}})
		if err != nil {
			t.Fatalf("add block: %v", err)
		}
		numbers = append(numbers, resp.GetBlock().GetBlockNumber())
	}
	textRange := func(id, action string, start, end int, source string) map[string]any {
		return map[string]any{"id": id, "action": action, "path": "/content/text",
			"range": map[string]any{"start": start, "end": end, "fingerprint": fingerprint(source)}}
	}
	highlight := textRange("h", "highlight", 0, 10, text) // "alpha beta"
	_, err = client.CreateAnnotation(ctx, &pb.CreateAnnotationRequest{Parent: docName, BlockNumber: numbers[0], Annotation: &pb.Annotation{
		Id: "h", Action: "highlight", Path: "/content/text",
		Range: &pb.AnnotationRange{Start: 0, End: 10, Fingerprint: fingerprint(text)},
	}})
	if err != nil {
		t.Fatalf("create annotation: %v", err)
	}

	type patchResponse struct {
		Document struct {
			Blocks []struct {
				BlockNumber    int32          `json:"blockNumber"`
				RevisionNumber int32          `json:"revisionNumber"`
				Record         map[string]any `json:"record"`
			} `json:"blocks"`
		} `json:"document"`
	}
	annotations := func(resp patchResponse) map[int32]any {
		out := map[int32]any{}
		for _, blk := range resp.Document.Blocks {
			if blk.RevisionNumber != 1 {
				t.Errorf("block %d: annotation-only writes created revision %d", blk.BlockNumber, blk.RevisionNumber)
			}
			out[blk.BlockNumber] = blk.Record["annotations"]
		}
		return out
	}
	url := fmt.Sprintf("%s/v1/%s/annotations:patch", httpBaseURL(), docName)

	// Atomic replacement: valid only as a whole, since the hide range
	// overlaps the original highlight.
	trimmed := textRange("h", "highlight", 0, 5, text)
	hideRange := textRange("x", "hide", 6, 10, text)
	hideBlock := map[string]any{"id": "x", "action": "hide"}
	var resp patchResponse
	httpDo(t, http.MethodPost, url, map[string]any{
		"removals": []any{map[string]any{"blockNumber": numbers[0], "expected": highlight}},
		"additions": []any{
			map[string]any{"blockNumber": numbers[0], "annotation": trimmed},
			map[string]any{"blockNumber": numbers[0], "annotation": hideRange},
			map[string]any{"blockNumber": numbers[1], "annotation": hideBlock},
		},
	}, &resp)
	want := map[int32]any{numbers[0]: []any{trimmed, hideRange}, numbers[1]: []any{hideBlock}}
	if got := annotations(resp); !jsonEqual(t, got, want) {
		t.Fatalf("patched annotations: got %v, want %v", got, want)
	}

	// A stale expected segment rejects the entire patch with 409, leaving
	// the valid addition unapplied.
	code, body := httpPost(t, url, map[string]any{
		"removals": []any{map[string]any{"blockNumber": numbers[0], "expected": highlight}},
		"additions": []any{
			map[string]any{"blockNumber": numbers[1], "annotation": textRange("y", "highlight", 0, 5, text)},
		},
	})
	if code != http.StatusConflict {
		t.Fatalf("stale patch: expected 409, got %d: %s", code, body)
	}
	var failure struct {
		Details []struct {
			Reason   string            `json:"reason"`
			Metadata map[string]string `json:"metadata"`
		} `json:"details"`
	}
	if err := json.Unmarshal([]byte(body), &failure); err != nil || len(failure.Details) == 0 ||
		failure.Details[0].Reason != "ANNOTATION_MISMATCH" || failure.Details[0].Metadata["annotation_id"] != "h" {
		t.Fatalf("stale patch: unexpected error body %s", body)
	}
	got, err := client.GetDocument(ctx, &pb.GetDocumentRequest{Name: docName})
	if err != nil {
		t.Fatalf("get document: %v", err)
	}
	current := map[int32]any{}
	for _, blk := range got.GetDocument().GetBlocks() {
		current[blk.GetBlockNumber()] = blk.GetRecord().AsMap()["annotations"]
	}
	if !jsonEqual(t, current, want) {
		t.Fatalf("rejected patch changed annotations: got %v, want %v", current, want)
	}

	// gRPC transport: invalid additions carry attributed field violations.
	_, err = client.ApplyAnnotationPatch(ctx, &pb.ApplyAnnotationPatchRequest{Parent: docName, Additions: []*pb.AnnotationAddition{
		{BlockNumber: numbers[1], Annotation: &pb.Annotation{Id: "y", Action: "highlight", Path: "/content/agent"}},
	}})
	expectRejection(t, err, codes.InvalidArgument, "INELIGIBLE_ANNOTATION_TARGET", "additions.0.annotation")
}

func TestAnnotationSnapshotDescription(t *testing.T) {
	ctx := context.Background()
	conn, err := grpc.NewClient(grpcAddr(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	client := pb.NewInfrapadServiceClient(conn)

	docName := helperCreateDocument(t, client)
	fingerprint := func(s string) string {
		sum := sha256.Sum256([]byte(s))
		return "sha256:" + hex.EncodeToString(sum[:])
	}

	chartDescription := "The WAL fsync latency spikes during compaction."
	chartContent := func(samples float64) map[string]any {
		return map[string]any{
			"query": map[string]any{
				"expression": "histogram_quantile(0.99, rate(etcd_disk_wal_fsync_duration_seconds_bucket[5m]))",
				"start":      "2026-11-13T10:00:00Z", "end": "2026-11-13T10:10:00Z", "step_seconds": 60,
			},
			"title": "etcd WAL fsync latency",
			"text":  chartDescription,
			"query_results": map[string]any{"series": []any{map[string]any{
				"labels": map[string]any{"instance": "etcd-1"}, "samples": []any{[]any{1794564000, samples}},
			}}},
		}
	}
	logsDescription := "One entry repeats across restarts."
	logsContent := func(line string) map[string]any {
		return map[string]any{
			"query": map[string]any{
				"expression": `{app="etcd"}`, "start": "2026-11-13T10:00:00Z",
				"end": "2026-11-13T10:10:00Z", "limit": 100,
			},
			"title": "etcd logs",
			"text":  logsDescription,
			"query_results": map[string]any{"streams": []any{map[string]any{
				"labels":  map[string]any{"pod": "etcd-1"},
				"entries": []any{map[string]any{"timestamp": "1794564000000000000", "line": line}},
			}}},
		}
	}

	add := func(blockType string, content map[string]any) int32 {
		resp, err := client.AddBlock(ctx, &pb.AddBlockRequest{Parent: docName, Block: &pb.Block{
			Type: blockType, Record: contentRecord(t, content),
		}})
		if err != nil {
			t.Fatalf("add %s block: %v", blockType, err)
		}
		return resp.GetBlock().GetBlockNumber()
	}
	chartNumber := add("Prometheus/TimeSeriesChart", chartContent(0.1))
	logsNumber := add("Loki/Logs", logsContent("first line"))

	annotate := func(number int32, annotation *pb.Annotation) error {
		_, err := client.CreateAnnotation(ctx, &pb.CreateAnnotationRequest{Parent: docName, BlockNumber: number, Annotation: annotation})
		return err
	}

	// Description targets are accepted: a partial range and the whole source.
	if err := annotate(chartNumber, &pb.Annotation{
		Id: "spike", Action: "highlight", Path: "/content/text",
		Range: &pb.AnnotationRange{Start: 0, End: 9, Fingerprint: fingerprint(chartDescription)},
	}); err != nil {
		t.Fatalf("chart description range: %v", err)
	}
	if err := annotate(chartNumber, &pb.Annotation{Id: "chart", Action: "highlight", Path: "/content/text"}); err != nil {
		t.Fatalf("whole chart description: %v", err)
	}
	if err := annotate(logsNumber, &pb.Annotation{
		Id: "repeat", Action: "hide", Path: "/content/text",
		Range: &pb.AnnotationRange{Start: 4, End: 9, Fingerprint: fingerprint(logsDescription)},
	}); err != nil {
		t.Fatalf("logs description range: %v", err)
	}

	// Unsupported evidence is rejected: the title and the query expression
	// are not description sources.
	expectRejection(t, annotate(chartNumber, &pb.Annotation{Id: "x", Action: "highlight", Path: "/content/title"}),
		codes.InvalidArgument, "INELIGIBLE_ANNOTATION_TARGET", "annotation")
	expectRejection(t, annotate(logsNumber, &pb.Annotation{Id: "x", Action: "highlight", Path: "/content/query/expression"}),
		codes.InvalidArgument, "INELIGIBLE_ANNOTATION_TARGET", "annotation")

	// Results-only refreshes with unchanged descriptions keep the
	// annotations in place, without creating a revision.
	update := func(blockType string, number int32, content map[string]any) *pb.Block {
		resp, err := client.UpdateBlock(ctx, &pb.UpdateBlockRequest{Parent: docName, BlockNumber: number, Block: &pb.Block{
			Type: blockType, Record: contentRecord(t, content),
		}})
		if err != nil {
			t.Fatalf("update block %d: %v", number, err)
		}
		return resp.GetBlock()
	}
	refreshed := update("Prometheus/TimeSeriesChart", chartNumber, chartContent(0.2))
	if refreshed.GetRevisionNumber() != 1 || len(recordAnnotations(t, refreshed)) != 2 {
		t.Fatalf("chart refresh lost description annotations: rev %d, record %v",
			refreshed.GetRevisionNumber(), refreshed.GetRecord().AsMap())
	}
	refreshedLogs := update("Loki/Logs", logsNumber, logsContent("second line"))
	if refreshedLogs.GetRevisionNumber() != 1 || len(recordAnnotations(t, refreshedLogs)) != 1 {
		t.Fatalf("logs refresh lost description annotations: rev %d, record %v",
			refreshedLogs.GetRevisionNumber(), refreshedLogs.GetRecord().AsMap())
	}

	// The latest records still expose the description as their only source.
	for _, block := range []*pb.Block{refreshed, refreshedLogs} {
		cards, _ := block.GetPresentation().AsMap()["cards"].([]any)
		if len(cards) != 1 {
			t.Fatalf("block %d: expected one presentation card, got %v", block.GetBlockNumber(), cards)
		}
		markdown, _ := cards[0].(map[string]any)["markdown"].(string)
		if !strings.Contains(markdown, `path="/content/text"`) {
			t.Fatalf("block %d: presentation does not map the description: %q", block.GetBlockNumber(), markdown)
		}
	}
}

// jsonEqual compares values by their JSON encoding, normalizing numbers.
func jsonEqual(t *testing.T, a, b any) bool {
	t.Helper()
	normalize := func(v any) any {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		var out any
		if err := json.Unmarshal(data, &out); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		return out
	}
	return reflect.DeepEqual(normalize(a), normalize(b))
}

// recordAnnotations returns the stored envelope annotations of a standalone
// block record.
func recordAnnotations(t *testing.T, block *pb.Block) []any {
	t.Helper()
	annotations, _ := block.GetRecord().AsMap()["annotations"].([]any)
	return annotations
}
