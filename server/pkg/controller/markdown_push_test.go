package controller_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/infrapad/infrapad/server/internal/testext"
	"github.com/infrapad/infrapad/server/internal/testutil"
	"github.com/infrapad/infrapad/server/pkg/content"
	"github.com/infrapad/infrapad/server/pkg/controller"
	"github.com/infrapad/infrapad/server/pkg/extensions/core"
	"github.com/infrapad/infrapad/server/pkg/model"
)

// TestPushDocumentMarkdownBaselines checks edit detection against the
// referenced revisions: untouched stale and generated blocks are skipped,
// while edited stale blocks conflict and edited generated blocks are
// forbidden, rejecting the whole push before any write.
func TestPushDocumentMarkdownBaselines(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	doc, err := f.ctrl.CreateDocument(ctx, model.Document{Title: "push", Blocks: []model.Block{
		{Type: "Core/Markdown", Content: []byte(`{"text":"one"}`)},
		{Type: "Core/Markdown", Content: []byte(`{"text":"two"}`)},
	}})
	testutil.NoErr(t, err)
	root, err := f.ctrl.AddBlock(ctx, doc.Uid, model.Block{Type: testext.RefTypeName, Content: []byte(`{"name":"root"}`)})
	testutil.NoErr(t, err)
	_, err = f.ctrl.SubmitBlockPayload(ctx, doc.Uid, root.BlockNumber, []byte(`{"children":[{"name":"child"}]}`), "")
	testutil.NoErr(t, err)
	child := childByKey(t, f, doc.Uid, root.BlockNumber, "child")

	exported, err := f.ctrl.ExportDocumentMarkdown(ctx, doc.Uid)
	testutil.NoErr(t, err)
	// Block 2 changes concurrently: the exported Markdown is now stale for it.
	_, err = f.ctrl.UpdateBlock(ctx, doc.Uid, 2, model.Block{Type: "Core/Markdown", Content: []byte(`{"text":"two (server)"}`)})
	testutil.NoErr(t, err)

	push := func(md string) (controller.MarkdownPushResult, error) {
		return f.ctrl.PushDocumentMarkdown(ctx, doc.Uid, md, "")
	}
	reason := func(err error) controller.MarkdownPushReason {
		var pushErr *controller.MarkdownPushError
		if !errors.As(err, &pushErr) {
			t.Fatalf("expected a MarkdownPushError, got %v", err)
		}
		return pushErr.Reason
	}

	// An edited stale block conflicts; the edit of block 1 is not applied.
	editedBoth := strings.Replace(strings.Replace(exported, "\none\n", "\none (local)\n", 1), "\ntwo\n", "\ntwo (local)\n", 1)
	if _, err := push(editedBoth); reason(err) != controller.PushStaleRevision {
		t.Fatalf("expected a stale revision conflict, got %v", err)
	}
	// An edited generated block is forbidden, regardless of capabilities.
	editedChild := strings.Replace(exported, "\nchild\n", "\nchild (local)\n", 1)
	if _, err := push(editedChild); reason(err) != controller.PushGeneratedBlock {
		t.Fatalf("expected a generated-block rejection, got %v", err)
	}
	if history, err := f.ctrl.ListBlockHistory(ctx, doc.Uid, 1); err != nil || len(history) != 1 {
		t.Fatalf("rejected pushes must not write: %v %v", history, err)
	}

	// Untouched stale (block 2) and generated blocks are skipped; only the
	// genuinely edited block is revised.
	result, err := push(strings.Replace(exported, "\none\n", "\none (local)\n", 1))
	testutil.NoErr(t, err)
	if len(result.Changes) != 1 || result.Changes[0] != (controller.MarkdownChange{BlockNumber: 1, Action: controller.MarkdownBlockUpdated}) {
		t.Fatalf("unexpected changes: %+v", result.Changes)
	}
	for _, want := range []string{"rev=2 type=Core/Markdown", "one (local)\n", "two (server)\n", fmt.Sprintf("block=%d rev=1", child.BlockNumber)} {
		if !strings.Contains(result.Markdown, want) {
			t.Fatalf("expected %q in refreshed Markdown:\n%s", want, result.Markdown)
		}
	}

	// Pushing the refreshed Markdown back is a no-op.
	again, err := push(result.Markdown)
	testutil.NoErr(t, err)
	if len(again.Changes) != 0 || again.Markdown != result.Markdown {
		t.Fatalf("expected a no-op push, got %+v", again.Changes)
	}
}

// Markdown content callbacks must preserve annotations, not rely on the host
// repairing their output. Test both existing records and empty creation seeds.
func TestPushDocumentMarkdownCallbackAnnotationRejection(t *testing.T) {
	highlight := []content.Annotation{{ID: "curation", Action: content.ActionHighlight}}
	hide := []content.Annotation{{ID: "curation", Action: content.ActionHide}}
	for _, tc := range []struct {
		name             string
		stored, returned []content.Annotation
		newBlock, header bool
	}{
		{name: "body drops annotations", stored: highlight},
		{name: "body replaces annotations", stored: highlight, returned: hide},
		{name: "body introduces annotations", returned: highlight},
		{name: "header drops annotations", stored: highlight, header: true},
		{name: "new block introduces annotations", returned: highlight, newBlock: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f := newFixture(t)
			ct := &annotationChangingMarkdownType{MarkdownType: f.markdownType, annotations: tc.returned}
			registry, err := content.NewRegistry([]content.ContentType{ct})
			testutil.NoErr(t, err)
			f.registry = registry
			f.ctrl = controller.New(f.store, registry)
			doc, err := f.ctrl.CreateDocument(ctx, model.Document{Title: "callback annotations", Blocks: []model.Block{
				{Type: ct.Name(), Content: []byte(`{"text":"original","extras":{"note":"before"}}`)},
			}})
			testutil.NoErr(t, err)
			annotateLatest(t, f, doc.Uid, 1, tc.stored, nil)
			exported, err := f.ctrl.ExportDocumentMarkdown(ctx, doc.Uid)
			testutil.NoErr(t, err)
			edited := strings.Replace(exported, "\noriginal\n", "\nedited\n", 1)
			if tc.header {
				edited = strings.Replace(exported, "note: before", "note: after", 1)
			}
			if tc.newBlock {
				edited = exported + "\n::infrapad_block{block=new type=Core/Markdown}\nadded\n"
			}
			if edited == exported {
				t.Fatal("test did not edit Markdown")
			}
			before := len(f.store.blocks[doc.Uid])
			_, err = f.ctrl.PushDocumentMarkdown(ctx, doc.Uid, edited, "")
			var pushErr *controller.MarkdownPushError
			if !errors.As(err, &pushErr) || pushErr.Reason != controller.PushInvalidOutput || !strings.Contains(err.Error(), "update changed the annotations") {
				t.Fatalf("expected invalid callback output, got %v", err)
			}
			if got := len(f.store.blocks[doc.Uid]); got != before {
				t.Fatalf("rejected push wrote revisions: %d -> %d", before, got)
			}
			after, err := f.ctrl.ExportDocumentMarkdown(ctx, doc.Uid)
			testutil.NoErr(t, err)
			if after != exported {
				t.Fatal("rejected push changed stored content")
			}
			expectBlockAnnotations(t, f, doc.Uid, 1, tc.stored, nil)
		})
	}
}

// annotationChangingMarkdownType deliberately violates the metadata contract
// while returning valid content and otherwise unchanged host metadata.
type annotationChangingMarkdownType struct {
	*core.MarkdownType
	annotations []content.Annotation
}

func (ct *annotationChangingMarkdownType) UpdateMarkdown(existing content.Record, body string) (content.Record, error) {
	updated, err := ct.MarkdownType.UpdateMarkdown(existing, body)
	if err != nil {
		return nil, err
	}
	return content.NewItem(updated.ContentType(), updated.Timestamp(), updated.(content.ItemRecord).Content(), ct.annotations), nil
}

func (ct *annotationChangingMarkdownType) UpdateMarkdownHeader(existing content.Record, fields content.MarkdownFields) (content.Record, error) {
	updated, err := ct.MarkdownType.UpdateMarkdownHeader(existing, fields)
	if err != nil {
		return nil, err
	}
	return content.NewItem(updated.ContentType(), updated.Timestamp(), updated.(content.ItemRecord).Content(), ct.annotations), nil
}
