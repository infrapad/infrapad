// Package annotation implements the `infrapad annotation` command and its
// sub-commands: minimal single-segment annotation mutations and inspection
// of the stored segments.
package annotation

import (
	"fmt"

	"github.com/infrapad/infrapad/cli/pkg/cliutil"
	"github.com/infrapad/infrapad/cli/pkg/content"
	"github.com/infrapad/infrapad/cli/pkg/output"
	pb "github.com/infrapad/infrapad/proto/gen/go/infrapad/v1alpha1"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// segmentHelp describes the segment JSON accepted by --annotation/--expected.
const segmentHelp = `Segments use the stored annotation JSON:
  {"id": "…", "action": "highlight"|"hide", "path": "/content/…",
   "range": {"start": 0, "end": 5, "fingerprint": "sha256:…"}}
"path" is relative to the carrying envelope (omit it for the whole
block/member); "range" is a UTF-8 byte range with the fingerprint of the
complete source string. IDs and fingerprints are caller-supplied.`

// NewCmd builds the `annotation` command tree.
func NewCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "annotation",
		Short: "Manage block annotations (highlight/hide)",
	}
	cmd.AddCommand(
		newCreateCmd(),
		newEditCmd(),
		newRemoveCmd(),
		newListCmd(),
	)
	return cmd
}

func newCreateCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Add one annotation segment to a block or collection member",
		Long:  "Add one annotation segment to a block or collection member.\n\n" + segmentHelp,
		RunE: func(cmd *cobra.Command, args []string) error {
			document, _ := cmd.Flags().GetString("document")
			blockNumber, _ := cmd.Flags().GetInt32("block-number")
			memberKey, _ := cmd.Flags().GetString("member-key")
			annotation, err := parseSegment(cmd, "annotation")
			if err != nil {
				return err
			}
			c, err := cliutil.NewClient()
			if err != nil {
				return err
			}
			defer c.Close()
			doc, err := c.CreateAnnotation(cmd.Context(), document, blockNumber, memberKey, annotation)
			if err != nil {
				return err
			}
			return printAnnotations(doc.GetBlocks())
		},
	}
	addDestinationFlags(cmd)
	cmd.Flags().String("annotation", "", "Segment JSON to add (required)")
	_ = cmd.MarkFlagRequired("block-number")
	_ = cmd.MarkFlagRequired("annotation")
	return cmd
}

func newEditCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "edit",
		Short: "Replace one stored annotation segment",
		Long: "Replace the stored segment equal to --expected with --annotation, keeping its ID\n" +
			"and destination. Other segments sharing the ID are untouched.\n\n" + segmentHelp,
		RunE: func(cmd *cobra.Command, args []string) error {
			document, _ := cmd.Flags().GetString("document")
			blockNumber, _ := cmd.Flags().GetInt32("block-number")
			memberKey, _ := cmd.Flags().GetString("member-key")
			expected, err := parseSegment(cmd, "expected")
			if err != nil {
				return err
			}
			annotation, err := parseSegment(cmd, "annotation")
			if err != nil {
				return err
			}
			c, err := cliutil.NewClient()
			if err != nil {
				return err
			}
			defer c.Close()
			doc, err := c.EditAnnotation(cmd.Context(), document, blockNumber, memberKey, expected, annotation)
			if err != nil {
				return err
			}
			return printAnnotations(doc.GetBlocks())
		},
	}
	addDestinationFlags(cmd)
	cmd.Flags().String("expected", "", "Complete currently stored segment JSON (required)")
	cmd.Flags().String("annotation", "", "Replacement segment JSON (required)")
	_ = cmd.MarkFlagRequired("block-number")
	_ = cmd.MarkFlagRequired("expected")
	_ = cmd.MarkFlagRequired("annotation")
	return cmd
}

func newRemoveCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "remove",
		Short: "Remove one annotation segment, or a whole logical annotation",
		Long: "Remove the stored segment equal to --expected at --block-number (and --member-key),\n" +
			"leaving other segments sharing its ID untouched; or, with --id, remove every\n" +
			"segment of that logical annotation from all live blocks of the document.\n\n" + segmentHelp,
		RunE: func(cmd *cobra.Command, args []string) error {
			document, _ := cmd.Flags().GetString("document")
			id, _ := cmd.Flags().GetString("id")
			blockNumber, _ := cmd.Flags().GetInt32("block-number")
			memberKey, _ := cmd.Flags().GetString("member-key")
			logical := cmd.Flags().Changed("id")
			if logical == cmd.Flags().Changed("expected") {
				return fmt.Errorf("specify either --expected (with --block-number) or --id")
			}
			if logical && (cmd.Flags().Changed("block-number") || cmd.Flags().Changed("member-key")) {
				return fmt.Errorf("--id removes the logical annotation from all blocks; --block-number and --member-key are not allowed")
			}
			if !logical && !cmd.Flags().Changed("block-number") {
				return fmt.Errorf("--expected requires --block-number")
			}
			c, err := cliutil.NewClient()
			if err != nil {
				return err
			}
			defer c.Close()
			var doc *pb.Document
			if logical {
				doc, err = c.RemoveLogicalAnnotation(cmd.Context(), document, id)
			} else {
				expected, perr := parseSegment(cmd, "expected")
				if perr != nil {
					return perr
				}
				doc, err = c.RemoveAnnotation(cmd.Context(), document, blockNumber, memberKey, expected)
			}
			if err != nil {
				return err
			}
			return printAnnotations(doc.GetBlocks())
		},
	}
	addDestinationFlags(cmd)
	cmd.Flags().String("expected", "", "Complete currently stored segment JSON")
	cmd.Flags().String("id", "", "Logical annotation ID to remove from all blocks")
	return cmd
}

func newListCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List stored annotation segments of a document or block",
		Long: "List the annotation segments stored in the latest block records, with their\n" +
			"block/member location. Segments are shown as stored; activity is not evaluated.",
		RunE: func(cmd *cobra.Command, args []string) error {
			document, _ := cmd.Flags().GetString("document")
			blockNumber, _ := cmd.Flags().GetInt32("block-number")
			c, err := cliutil.NewClient()
			if err != nil {
				return err
			}
			defer c.Close()
			if cmd.Flags().Changed("block-number") {
				block, err := c.GetBlock(cmd.Context(), document, blockNumber)
				if err != nil {
					return err
				}
				return printAnnotations([]*pb.Block{block})
			}
			doc, err := c.GetDocument(cmd.Context(), document)
			if err != nil {
				return err
			}
			return printAnnotations(doc.GetBlocks())
		},
	}
	cmd.Flags().String("document", "", "Document name (required)")
	cmd.Flags().Int32("block-number", 0, "Only list segments of this block")
	_ = cmd.MarkFlagRequired("document")
	return cmd
}

func addDestinationFlags(cmd *cobra.Command) {
	cmd.Flags().String("document", "", "Document name (required)")
	cmd.Flags().Int32("block-number", 0, "Block number carrying the segment")
	cmd.Flags().String("member-key", "", "Collection member key carrying the segment (omit for the block envelope)")
	_ = cmd.MarkFlagRequired("document")
}

// parseSegment decodes the segment JSON of the named flag; unknown fields
// are rejected.
func parseSegment(cmd *cobra.Command, flag string) (*pb.Annotation, error) {
	raw, _ := cmd.Flags().GetString(flag)
	annotation := &pb.Annotation{}
	if err := protojson.Unmarshal([]byte(raw), annotation); err != nil {
		return nil, fmt.Errorf("invalid --%s JSON: %w", flag, err)
	}
	return annotation, nil
}

// printAnnotations lists the stored segments of blocks as table rows or
// JSON objects (see output.AnnotationRow).
func printAnnotations(blocks []*pb.Block) error {
	rows := []proto.Message{}
	for _, block := range blocks {
		for _, segment := range content.Annotations(block) {
			row, err := output.AnnotationRow(segment)
			if err != nil {
				return err
			}
			rows = append(rows, row)
		}
	}
	return cliutil.NewPrinter().PrintResourceList(rows, output.AnnotationColumns())
}
