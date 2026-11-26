package output

import (
	"encoding/json"
	"fmt"
	"strings"

	"go.yaml.in/yaml/v3"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/infrapad/infrapad/cli/pkg/content"
	pb "github.com/infrapad/infrapad/proto/gen/go/infrapad/v1alpha1"
)

// DocumentColumns returns the default table columns for documents.
func DocumentColumns() []Column {
	return []Column{
		{Header: "ID", Value: func(m proto.Message) string {
			// Strip the "documents/" resource prefix for readability.
			return strings.TrimPrefix(m.(*pb.Document).GetName(), "documents/")
		}},
		{Header: "Namespace", Value: func(m proto.Message) string { return m.(*pb.Document).GetNamespace() }},
		{Header: "Title", Value: func(m proto.Message) string { return m.(*pb.Document).GetTitle() }},
		{Header: "Status", Value: func(m proto.Message) string { return m.(*pb.Document).GetStatus() }},
		{Header: "Created At", Value: func(m proto.Message) string {
			ts := m.(*pb.Document).GetCreatedAt()
			if ts == nil {
				return ""
			}
			return ts.AsTime().Format("2006-01-02 15:04:05")
		}},
	}
}

// BlockColumns returns the default table columns for blocks.
func BlockColumns() []Column {
	return []Column{
		{Header: "Block", Value: func(m proto.Message) string {
			return fmt.Sprintf("%d", m.(*pb.Block).GetBlockNumber())
		}},
		{Header: "Rev", Value: func(m proto.Message) string {
			return fmt.Sprintf("%d", m.(*pb.Block).GetRevisionNumber())
		}},
		{Header: "Type", Value: func(m proto.Message) string { return m.(*pb.Block).GetType() }},
		{Header: "Content", FullRow: true, Value: func(m proto.Message) string {
			block := m.(*pb.Block)
			if content.IsGrouped(block) {
				// Grouped records show their members (keys, timestamps,
				// content) as stored.
				return blockContentYAML(block.GetType(), block.GetRecord().AsMap())
			}
			inner := content.InnerContent(block)
			if inner == nil {
				return ""
			}
			return blockContentYAML(block.GetType(), inner)
		}},
	}
}

// blockContentYAML converts block content to YAML with smart styling:
// multi-line strings use literal block scalar style (|), and leaf
// sequences (containing only scalars) use flow style ([a, b]).
func blockContentYAML(_ string, data map[string]any) string {
	var node yaml.Node
	if err := node.Encode(data); err != nil {
		out, _ := yaml.Marshal(data)
		return strings.TrimRight(string(out), "\n")
	}
	SetSmartYAMLStyle(&node)
	var buf strings.Builder
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&node); err != nil {
		// Fallback to JSON on error.
		j, _ := json.Marshal(data)
		return string(j)
	}
	enc.Close()
	return strings.TrimRight(buf.String(), "\n")
}

// SetSmartYAMLStyle walks a yaml.Node tree and applies styling heuristics:
// - multi-line strings get literal block scalar style (|)
// - leaf sequences (only scalars) get flow style ([a, b])
func SetSmartYAMLStyle(n *yaml.Node) {
	if n.Kind == yaml.ScalarNode && n.Tag == "!!str" && strings.Contains(n.Value, "\n") {
		n.Style = yaml.LiteralStyle
	}
	if n.Kind == yaml.SequenceNode && allScalar(n) {
		n.Style = yaml.FlowStyle
		return
	}
	for _, child := range n.Content {
		SetSmartYAMLStyle(child)
	}
}

// allScalar returns true if every element of a sequence node is a scalar.
func allScalar(n *yaml.Node) bool {
	for _, child := range n.Content {
		if child.Kind != yaml.ScalarNode {
			return false
		}
	}
	return true
}

// AnnotationColumns returns the default table columns for annotation
// segment rows (see AnnotationRow).
func AnnotationColumns() []Column {
	field := func(m proto.Message, name string) *structpb.Value {
		return m.(*structpb.Struct).GetFields()[name]
	}
	annotation := func(m proto.Message, name string) *structpb.Value {
		return field(m, "annotation").GetStructValue().GetFields()[name]
	}
	return []Column{
		{Header: "Block", Value: func(m proto.Message) string {
			return fmt.Sprintf("%d", int64(field(m, "block_number").GetNumberValue()))
		}},
		{Header: "Member", Value: func(m proto.Message) string { return field(m, "member_key").GetStringValue() }},
		{Header: "ID", Value: func(m proto.Message) string { return annotation(m, "id").GetStringValue() }},
		{Header: "Action", Value: func(m proto.Message) string { return annotation(m, "action").GetStringValue() }},
		{Header: "Path", Value: func(m proto.Message) string { return annotation(m, "path").GetStringValue() }},
		{Header: "Range", Value: func(m proto.Message) string {
			r := annotation(m, "range").GetStructValue()
			if r == nil {
				return ""
			}
			return fmt.Sprintf("%d-%d", int64(r.GetFields()["start"].GetNumberValue()), int64(r.GetFields()["end"].GetNumberValue()))
		}},
		{Header: "Fingerprint", Value: func(m proto.Message) string {
			return annotation(m, "range").GetStructValue().GetFields()["fingerprint"].GetStringValue()
		}},
	}
}

// AnnotationRow converts a stored annotation segment to a printable row:
// {"block_number", "member_key", "annotation"}. The "annotation" object is
// the stored segment verbatim, usable as --expected input.
func AnnotationRow(segment content.AnnotationSegment) (*structpb.Struct, error) {
	return structpb.NewStruct(map[string]any{
		"block_number": segment.BlockNumber,
		"member_key":   segment.MemberKey,
		"annotation":   segment.Annotation,
	})
}
