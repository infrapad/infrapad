package grpc

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/infrapad/infrapad/proto/gen/go/infrapad/v1alpha1"
	"github.com/infrapad/infrapad/server/pkg/controller"
	"github.com/infrapad/infrapad/server/pkg/model"
)

// DefaultPort is the default gRPC listen port.
const DefaultPort = 50061

// Server wraps the gRPC server and the controller.
type Server struct {
	pb.UnimplementedInfrapadServiceServer
	ctrl *controller.Controller
	gs   *grpc.Server
}

// New creates a new gRPC server backed by the given controller.
func New(ctrl *controller.Controller) *Server {
	s := &Server{ctrl: ctrl}
	s.gs = grpc.NewServer()
	pb.RegisterInfrapadServiceServer(s.gs, s)
	return s
}

// Serve starts listening on the given address.
func (s *Server) Serve(addr string) error {
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", addr, err)
	}
	return s.gs.Serve(lis)
}

// GracefulStop stops the gRPC server gracefully.
func (s *Server) GracefulStop() {
	s.gs.GracefulStop()
}

// GRPCServer returns the underlying grpc.Server (useful for testing).
func (s *Server) GRPCServer() *grpc.Server {
	return s.gs
}

// ---------------------------------------------------------------------------
// Document RPCs
// ---------------------------------------------------------------------------

func (s *Server) CreateDocument(ctx context.Context, req *pb.CreateDocumentRequest) (*pb.CreateDocumentResponse, error) {
	doc := model.Document{
		Title:     req.GetTitle(),
		Namespace: req.GetNamespace(),
	}
	for _, b := range req.GetBlocks() {
		blk, err := blockFromProto(b)
		if err != nil {
			return nil, rpcError("create document", err)
		}
		doc.Blocks = append(doc.Blocks, blk)
	}

	created, err := s.ctrl.CreateDocument(ctx, doc)
	if err != nil {
		return nil, rpcError("create document", err)
	}
	out, err := documentToProto(created)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "create document: %v", err)
	}
	return &pb.CreateDocumentResponse{Document: out}, nil
}

// documentUIDFromName extracts the document UID from a resource name like "documents/{uid}".
func documentUIDFromName(name string) model.DocumentUID {
	return model.DocumentUID(strings.TrimPrefix(name, "documents/"))
}

// documentUIDFromParent extracts the document UID from a parent resource name like "documents/{uid}".
func documentUIDFromParent(parent string) model.DocumentUID {
	return documentUIDFromName(parent)
}

func (s *Server) GetDocument(ctx context.Context, req *pb.GetDocumentRequest) (*pb.GetDocumentResponse, error) {
	doc, err := s.ctrl.GetDocument(ctx, documentUIDFromName(req.GetName()))
	if err != nil {
		return nil, rpcError("get document", err)
	}
	out, err := documentToProto(doc)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "get document: %v", err)
	}
	return &pb.GetDocumentResponse{Document: out}, nil
}

// ExportDocumentMarkdown returns the server-rendered Markdown of a
// document.
func (s *Server) ExportDocumentMarkdown(ctx context.Context, req *pb.ExportDocumentMarkdownRequest) (*pb.ExportDocumentMarkdownResponse, error) {
	md, err := s.ctrl.ExportDocumentMarkdown(ctx, documentUIDFromName(req.GetName()))
	if err != nil {
		return nil, rpcError("export document markdown", err)
	}
	return &pb.ExportDocumentMarkdownResponse{Markdown: md}, nil
}

// PushDocumentMarkdown applies an edited Markdown document and returns the
// refreshed Markdown with the persisted changes.
func (s *Server) PushDocumentMarkdown(ctx context.Context, req *pb.PushDocumentMarkdownRequest) (*pb.PushDocumentMarkdownResponse, error) {
	result, err := s.ctrl.PushDocumentMarkdown(ctx, documentUIDFromName(req.GetName()), req.GetMarkdown(), "")
	if err != nil {
		return nil, rpcError("push document markdown", err)
	}
	resp := &pb.PushDocumentMarkdownResponse{Markdown: result.Markdown, Changes: []*pb.MarkdownChange{}}
	for _, change := range result.Changes {
		resp.Changes = append(resp.Changes, &pb.MarkdownChange{
			BlockNumber: int32(change.BlockNumber),
			Action:      string(change.Action),
		})
	}
	return resp, nil
}

func (s *Server) ListDocuments(ctx context.Context, req *pb.ListDocumentsRequest) (*pb.ListDocumentsResponse, error) {
	documents, err := s.ctrl.ListDocuments(ctx)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list documents: %v", err)
	}
	resp := &pb.ListDocumentsResponse{}
	for _, d := range documents {
		out, err := documentToProto(d)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "list documents: %v", err)
		}
		resp.Documents = append(resp.Documents, out)
	}
	return resp, nil
}

// ---------------------------------------------------------------------------
// Block RPCs
// ---------------------------------------------------------------------------

func (s *Server) AddBlock(ctx context.Context, req *pb.AddBlockRequest) (*pb.AddBlockResponse, error) {
	documentUID := documentUIDFromParent(req.GetParent())
	blk, err := blockFromProto(req.GetBlock())
	if err != nil {
		return nil, rpcError("add block", err)
	}
	created, err := s.ctrl.AddBlock(ctx, documentUID, blk)
	if err != nil {
		return nil, rpcError("add block", err)
	}
	out, err := blockToProto(created, documentUID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "add block: %v", err)
	}
	return &pb.AddBlockResponse{Block: out}, nil
}

func (s *Server) UpdateBlock(ctx context.Context, req *pb.UpdateBlockRequest) (*pb.UpdateBlockResponse, error) {
	documentUID := documentUIDFromParent(req.GetParent())
	blk, err := blockFromProto(req.GetBlock())
	if err != nil {
		return nil, rpcError("update block", err)
	}
	updated, err := s.ctrl.UpdateBlock(ctx, documentUID, model.BlockNumber(req.GetBlockNumber()), blk)
	if err != nil {
		return nil, rpcError("update block", err)
	}
	out, err := blockToProto(updated, documentUID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "update block: %v", err)
	}
	return &pb.UpdateBlockResponse{Block: out}, nil
}

func (s *Server) GetBlock(ctx context.Context, req *pb.GetBlockRequest) (*pb.GetBlockResponse, error) {
	documentUID := documentUIDFromParent(req.GetParent())
	blk, err := s.ctrl.GetBlock(ctx, documentUID, model.BlockNumber(req.GetBlockNumber()), model.RevisionNumber(req.GetRevisionNumber()))
	if err != nil {
		return nil, rpcError("get block", err)
	}
	out, err := blockToProto(blk, documentUID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "get block: %v", err)
	}
	return &pb.GetBlockResponse{Block: out}, nil
}

func (s *Server) ListBlocks(ctx context.Context, req *pb.ListBlocksRequest) (*pb.ListBlocksResponse, error) {
	documentUID := documentUIDFromParent(req.GetParent())
	blocks, err := s.ctrl.ListBlocks(ctx, documentUID)
	if err != nil {
		return nil, rpcError("list blocks", err)
	}
	resp := &pb.ListBlocksResponse{}
	for _, b := range blocks {
		out, err := blockToProto(b, documentUID)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "list blocks: %v", err)
		}
		resp.Blocks = append(resp.Blocks, out)
	}
	return resp, nil
}

func (s *Server) ListBlockHistory(ctx context.Context, req *pb.ListBlockHistoryRequest) (*pb.ListBlockHistoryResponse, error) {
	documentUID := documentUIDFromParent(req.GetParent())
	revisions, err := s.ctrl.ListBlockHistory(ctx, documentUID, model.BlockNumber(req.GetBlockNumber()))
	if err != nil {
		return nil, rpcError("list block history", err)
	}
	resp := &pb.ListBlockHistoryResponse{}
	for _, b := range revisions {
		out, err := blockToProto(b, documentUID)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "list block history: %v", err)
		}
		resp.Blocks = append(resp.Blocks, out)
	}
	return resp, nil
}

// SubmitBlockPayload processes a complete payload for a live
// root primary and returns the refreshed document captured within the
// submission transaction.
func (s *Server) SubmitBlockPayload(ctx context.Context, req *pb.SubmitBlockPayloadRequest) (*pb.SubmitBlockPayloadResponse, error) {
	documentUID := documentUIDFromParent(req.GetParent())
	payload, err := json.Marshal(req.GetPayload().AsMap())
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "submit payload: encode payload: %v", err)
	}
	doc, err := s.ctrl.SubmitBlockPayload(ctx, documentUID, model.BlockNumber(req.GetBlockNumber()), payload, "")
	if err != nil {
		return nil, rpcError("submit payload", err)
	}
	out, err := documentToProto(doc)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "submit payload: %v", err)
	}
	return &pb.SubmitBlockPayloadResponse{Document: out}, nil
}

// ---------------------------------------------------------------------------
// Annotation RPCs
// ---------------------------------------------------------------------------

// CreateAnnotation adds one annotation segment and returns the refreshed
// document captured within the mutation transaction.
func (s *Server) CreateAnnotation(ctx context.Context, req *pb.CreateAnnotationRequest) (*pb.CreateAnnotationResponse, error) {
	documentUID := documentUIDFromParent(req.GetParent())
	annotation, err := annotationFromProto("annotation", req.GetAnnotation())
	if err != nil {
		return nil, err
	}
	doc, err := s.ctrl.CreateAnnotation(ctx, documentUID, annotationDestination(req.GetBlockNumber(), req.GetMemberKey()), annotation)
	if err != nil {
		return nil, rpcError("create annotation", err)
	}
	out, err := documentToProto(doc)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "create annotation: %v", err)
	}
	return &pb.CreateAnnotationResponse{Document: out}, nil
}

// EditAnnotation replaces one expected annotation segment and returns the
// refreshed document captured within the mutation transaction.
func (s *Server) EditAnnotation(ctx context.Context, req *pb.EditAnnotationRequest) (*pb.EditAnnotationResponse, error) {
	documentUID := documentUIDFromParent(req.GetParent())
	expected, err := annotationFromProto("expected", req.GetExpected())
	if err != nil {
		return nil, err
	}
	replacement, err := annotationFromProto("annotation", req.GetAnnotation())
	if err != nil {
		return nil, err
	}
	doc, err := s.ctrl.EditAnnotation(ctx, documentUID, annotationDestination(req.GetBlockNumber(), req.GetMemberKey()), expected, replacement)
	if err != nil {
		return nil, rpcError("edit annotation", err)
	}
	out, err := documentToProto(doc)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "edit annotation: %v", err)
	}
	return &pb.EditAnnotationResponse{Document: out}, nil
}

// RemoveAnnotation removes one expected annotation segment and returns the
// refreshed document captured within the mutation transaction.
func (s *Server) RemoveAnnotation(ctx context.Context, req *pb.RemoveAnnotationRequest) (*pb.RemoveAnnotationResponse, error) {
	documentUID := documentUIDFromParent(req.GetParent())
	expected, err := annotationFromProto("expected", req.GetExpected())
	if err != nil {
		return nil, err
	}
	doc, err := s.ctrl.RemoveAnnotation(ctx, documentUID, annotationDestination(req.GetBlockNumber(), req.GetMemberKey()), expected)
	if err != nil {
		return nil, rpcError("remove annotation", err)
	}
	out, err := documentToProto(doc)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "remove annotation: %v", err)
	}
	return &pb.RemoveAnnotationResponse{Document: out}, nil
}

// RemoveLogicalAnnotation removes every segment of a logical annotation ID
// from the document's live blocks and returns the refreshed document
// captured within the mutation transaction.
func (s *Server) RemoveLogicalAnnotation(ctx context.Context, req *pb.RemoveLogicalAnnotationRequest) (*pb.RemoveLogicalAnnotationResponse, error) {
	documentUID := documentUIDFromParent(req.GetParent())
	doc, err := s.ctrl.RemoveLogicalAnnotation(ctx, documentUID, req.GetAnnotationId())
	if err != nil {
		return nil, rpcError("remove logical annotation", err)
	}
	out, err := documentToProto(doc)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "remove logical annotation: %v", err)
	}
	return &pb.RemoveLogicalAnnotationResponse{Document: out}, nil
}

// ApplyAnnotationPatch atomically applies coordinated annotation removals
// and additions and returns the refreshed document captured within the
// mutation transaction.
func (s *Server) ApplyAnnotationPatch(ctx context.Context, req *pb.ApplyAnnotationPatchRequest) (*pb.ApplyAnnotationPatchResponse, error) {
	documentUID := documentUIDFromParent(req.GetParent())
	patch, err := annotationPatchFromProto(req)
	if err != nil {
		return nil, err
	}
	doc, err := s.ctrl.ApplyAnnotationPatch(ctx, documentUID, patch)
	if err != nil {
		return nil, rpcError("apply annotation patch", err)
	}
	out, err := documentToProto(doc)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "apply annotation patch: %v", err)
	}
	return &pb.ApplyAnnotationPatchResponse{Document: out}, nil
}
