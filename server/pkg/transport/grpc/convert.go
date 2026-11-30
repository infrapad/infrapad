package grpc

import (
	"encoding/json"
	"fmt"
	"log/slog"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/infrapad/infrapad/proto/gen/go/infrapad/v1alpha1"
	"github.com/infrapad/infrapad/server/pkg/content"
	"github.com/infrapad/infrapad/server/pkg/controller"
	"github.com/infrapad/infrapad/server/pkg/model"
)

// ---------------------------------------------------------------------------
// model → proto
// ---------------------------------------------------------------------------

func documentToProto(d model.Document) (*pb.Document, error) {
	out := &pb.Document{
		Name:      "documents/" + string(d.Uid),
		Status:    string(d.Status),
		Title:     d.Title,
		Namespace: d.Namespace,
	}
	if !d.CreatedAt.IsZero() {
		out.CreatedAt = timestamppb.New(d.CreatedAt)
	}
	for _, b := range d.Blocks {
		block, err := blockToProto(b, d.Uid)
		if err != nil {
			return nil, err
		}
		out.Blocks = append(out.Blocks, block)
	}
	return out, nil
}

func blockToProto(b model.Block, documentUID model.DocumentUID) (*pb.Block, error) {
	out := &pb.Block{
		Name:           fmt.Sprintf("documents/%s/blocks/%d", string(documentUID), b.BlockNumber),
		BlockNumber:    int32(b.BlockNumber),
		RevisionNumber: int32(b.RevisionNumber),
		AuthorId:       string(b.AuthorID),
		Type:           b.Type,
		Status:         string(b.Status),
	}
	if !b.CreatedAt.IsZero() {
		out.CreatedAt = timestamppb.New(b.CreatedAt)
	}
	if b.ParentBlockNumber != nil {
		out.ParentBlockNumber = int32Ptr(*b.ParentBlockNumber)
	}

	// The public record is the serialized host record envelope, verbatim:
	// standalone {timestamp, content[, key]} or grouped {items: [...]}.
	if b.Record != nil {
		data, err := content.EncodeRecord(b.Record)
		if err != nil {
			return nil, fmt.Errorf("block %d: encode record: %w", b.BlockNumber, err)
		}
		record, err := structFromJSON(data)
		if err != nil {
			return nil, fmt.Errorf("block %d: convert record: %w", b.BlockNumber, err)
		}
		out.Record = record

		markdown, presentation, err := renderBlock(b)
		if err != nil {
			return nil, err
		}
		out.Markdown = markdown
		out.Presentation = presentation
	}
	return out, nil
}

// renderBlock derives the output-only Markdown body and optional structured
// presentation from the block's exact record. Markdown failures are errors;
// presentation failures are logged and fall back to Markdown (nil
// presentation). Empty presentations are omitted.
func renderBlock(b model.Block) (string, *structpb.Struct, error) {
	ct := b.Record.ContentType()
	markdown, err := ct.RenderMarkdown(b.Record)
	if err != nil {
		return "", nil, fmt.Errorf("block %d (%s): render markdown: %w", b.BlockNumber, b.Type, err)
	}
	presenter, ok := ct.(content.Presenter)
	if !ok {
		return markdown, nil, nil
	}
	// Card Markdown and field values keep their <infrapad-source> mappings;
	// the UI renders annotations from them.
	presentation, err := presenter.Present(b.Record)
	var presentationStruct *structpb.Struct
	if err == nil && len(presentation.Cards) > 0 {
		// The backend/frontend own the JSON contract; transport passes it
		// through without knowing about individual presentation primitives.
		var data []byte
		data, err = json.Marshal(presentation)
		if err == nil {
			presentationStruct, err = structFromJSON(data)
		}
	}
	if err != nil {
		slog.Error("block presentation failed; falling back to markdown",
			"block_number", b.BlockNumber, "revision_number", b.RevisionNumber,
			"type", b.Type, "error", err)
		return markdown, nil, nil
	}
	return markdown, presentationStruct, nil
}

func structFromJSON(data []byte) (*structpb.Struct, error) {
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	return structpb.NewStruct(m)
}

// ---------------------------------------------------------------------------
// proto → model
// ---------------------------------------------------------------------------

func blockFromProto(b *pb.Block) (model.Block, error) {
	if b == nil {
		return model.Block{}, nil
	}
	out := model.Block{
		BlockNumber:    model.BlockNumber(b.BlockNumber),
		RevisionNumber: model.RevisionNumber(b.RevisionNumber),
		AuthorID:       model.AuthorID(b.AuthorId),
		Type:           b.Type,
		Status:         model.BlockStatus(b.Status),
	}
	if b.CreatedAt != nil {
		out.CreatedAt = b.CreatedAt.AsTime()
	}
	if b.ParentBlockNumber != nil {
		out.ParentBlockNumber = blockNumberPtr(model.BlockNumber(*b.ParentBlockNumber))
	}
	// The public record envelope is passed through as raw JSON: the
	// controller's public write boundary decodes it (inner content plus an
	// optional timestamp echo) after the ownership checks, rejecting
	// generated keys and collection membership.
	if b.Record != nil {
		data, err := json.Marshal(b.Record.AsMap())
		if err != nil {
			return model.Block{}, fmt.Errorf("encode block record: %w", err)
		}
		out.PublicRecord = data
	}
	return out, nil
}

func annotationDestination(blockNumber int32, memberKey string) controller.AnnotationDestination {
	return controller.AnnotationDestination{BlockNumber: model.BlockNumber(blockNumber), MemberKey: memberKey}
}

// annotationFromProto converts a submitted annotation segment to its stored
// representation. A missing segment is invalid; the controller validates
// the segment's form and target.
func annotationFromProto(field string, a *pb.Annotation) (content.Annotation, error) {
	if a == nil {
		return content.Annotation{}, withDetails(
			status.New(codes.InvalidArgument, fmt.Sprintf("%s is required", field)),
			&errdetails.ErrorInfo{Reason: string(controller.AnnotationInvalid), Domain: errorDomain},
			&errdetails.BadRequest{FieldViolations: []*errdetails.BadRequest_FieldViolation{{Field: field, Description: "required"}}},
		)
	}
	out := content.Annotation{ID: a.GetId(), Action: content.AnnotationAction(a.GetAction()), Path: a.GetPath()}
	if r := a.GetRange(); r != nil {
		out.Range = &content.TextRange{Start: int(r.GetStart()), End: int(r.GetEnd()), Fingerprint: r.GetFingerprint()}
	}
	return out, nil
}

// annotationPatchFromProto converts a coordinated annotation patch request.
// Missing segments are invalid; the controller validates the rest.
func annotationPatchFromProto(req *pb.ApplyAnnotationPatchRequest) (controller.AnnotationPatch, error) {
	var patch controller.AnnotationPatch
	for n, removal := range req.GetRemovals() {
		expected, err := annotationFromProto(fmt.Sprintf("removals.%d.expected", n), removal.GetExpected())
		if err != nil {
			return controller.AnnotationPatch{}, err
		}
		patch.Removals = append(patch.Removals, controller.AnnotationRemoval{
			Destination: annotationDestination(removal.GetBlockNumber(), removal.GetMemberKey()),
			Expected:    expected,
		})
	}
	for n, addition := range req.GetAdditions() {
		annotation, err := annotationFromProto(fmt.Sprintf("additions.%d.annotation", n), addition.GetAnnotation())
		if err != nil {
			return controller.AnnotationPatch{}, err
		}
		patch.Additions = append(patch.Additions, controller.AnnotationAddition{
			Destination: annotationDestination(addition.GetBlockNumber(), addition.GetMemberKey()),
			Annotation:  annotation,
		})
	}
	return patch, nil
}

func blockNumberPtr(n model.BlockNumber) *model.BlockNumber {
	parent := n
	return &parent
}

func int32Ptr(n model.BlockNumber) *int32 {
	v := int32(n)
	return &v
}
