package e2e

// Coordinated annotation patches through the real HTTP gateway: an atomic
// replacement across blocks (trimming a highlight while adding one
// multi-block hide annotation overlapping its old range) and an
// all-or-nothing rejection.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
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
