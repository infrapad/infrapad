package controller_test

// Annotation mutations: expected-value conflicts, strict target validation,
// rejection without writes, and retained inactive segments. Shared-ID
// semantics across split blocks are covered in TestAnnotationLifecycleRegrouping.

import (
	"context"
	"errors"
	"testing"

	"github.com/infrapad/infrapad/server/internal/testutil"
	"github.com/infrapad/infrapad/server/pkg/content"
	"github.com/infrapad/infrapad/server/pkg/controller"
	"github.com/infrapad/infrapad/server/pkg/extensions/aiagent"
	"github.com/infrapad/infrapad/server/pkg/model"
)

func TestAnnotationMutations(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	doc, err := f.ctrl.CreateDocument(ctx, model.Document{Title: "annotations"})
	testutil.NoErr(t, err)
	message := func(text string) model.Block {
		return model.Block{Type: aiagent.MessageTypeName, Content: []byte(`{"agent":"bot","text":"` + text + `"}`)}
	}
	blk, err := f.ctrl.AddBlock(ctx, doc.Uid, message("alpha beta"))
	testutil.NoErr(t, err)
	number := blk.BlockNumber
	_, err = f.ctrl.UpdateBlock(ctx, doc.Uid, number, message("alpha beta gamma"))
	testutil.NoErr(t, err)
	text := "alpha beta gamma"
	at := controller.AnnotationDestination{BlockNumber: number}
	textRange := func(id string, action content.AnnotationAction, source, part string, start int) content.Annotation {
		return content.Annotation{ID: id, Action: action, Path: "/content/text",
			Range: &content.TextRange{Start: start, End: start + len(part), Fingerprint: content.SourceFingerprint(source)}}
	}
	expectReason := func(err error, reason controller.AnnotationReason) {
		t.Helper()
		var rejected *controller.AnnotationError
		if !errors.As(err, &rejected) || rejected.Reason != reason {
			t.Fatalf("expected %s, got %v", reason, err)
		}
	}
	expectLatest := func(want ...content.Annotation) {
		t.Helper()
		// Annotation-only writes stay in place on revision 2.
		expectAnnotations(t, expectBlockRevision(t, f, doc.Uid, number, 2).Record, want)
	}

	whole := content.Annotation{ID: "wb", Action: content.ActionHighlight}
	beta := textRange("r", content.ActionHighlight, text, "beta", 6)
	refreshed, err := f.ctrl.CreateAnnotation(ctx, doc.Uid, at, whole)
	testutil.NoErr(t, err)
	if len(refreshed.Blocks) != 1 || len(refreshed.Blocks[0].Record.Annotations()) != 1 {
		t.Fatalf("refreshed document lacks the annotation: %+v", refreshed.Blocks)
	}
	_, err = f.ctrl.CreateAnnotation(ctx, doc.Uid, at, beta)
	testutil.NoErr(t, err)
	expectLatest(whole, beta)

	// Strict creation: duplicates, stale fingerprints, ineligible targets,
	// and candidate conflicts are rejected without writes.
	_, err = f.ctrl.CreateAnnotation(ctx, doc.Uid, at, beta)
	expectReason(err, controller.AnnotationDuplicate)
	_, err = f.ctrl.CreateAnnotation(ctx, doc.Uid, at, textRange("s", content.ActionHighlight, "alpha beta", "alpha", 0))
	expectReason(err, controller.AnnotationStaleSource)
	_, err = f.ctrl.CreateAnnotation(ctx, doc.Uid, at, content.Annotation{ID: "a", Action: content.ActionHighlight, Path: "/content/agent"})
	expectReason(err, controller.AnnotationIneligibleTarget)
	_, err = f.ctrl.CreateAnnotation(ctx, doc.Uid, at, textRange("h", content.ActionHide, text, "gamma", 11))
	expectReason(err, controller.AnnotationConflicting)
	_, err = f.ctrl.CreateAnnotation(ctx, doc.Uid, at, textRange("r", content.ActionHide, text, "gamma", 11))
	expectReason(err, controller.AnnotationConflicting)
	_, err = f.ctrl.CreateAnnotation(ctx, doc.Uid, at, textRange("w", content.ActionHighlight, text, text, 0))
	expectReason(err, controller.AnnotationInvalid)
	_, err = f.ctrl.CreateAnnotation(ctx, doc.Uid, controller.AnnotationDestination{BlockNumber: number, MemberKey: "m"}, whole)
	expectReason(err, controller.AnnotationInvalid)
	expectLatest(whole, beta)

	// Edits and removals match the complete expected segment.
	gamma := textRange("r", content.ActionHighlight, text, "gamma", 11)
	_, err = f.ctrl.EditAnnotation(ctx, doc.Uid, at, gamma, beta)
	expectReason(err, controller.AnnotationMismatch)
	_, err = f.ctrl.EditAnnotation(ctx, doc.Uid, at, beta, textRange("x", content.ActionHighlight, text, "gamma", 11))
	expectReason(err, controller.AnnotationInvalid)
	_, err = f.ctrl.EditAnnotation(ctx, doc.Uid, at, beta, gamma)
	testutil.NoErr(t, err)
	expectLatest(whole, gamma)
	_, err = f.ctrl.RemoveAnnotation(ctx, doc.Uid, at, beta)
	expectReason(err, controller.AnnotationMismatch)

	// Missing or deleted destinations.
	_, err = f.ctrl.CreateAnnotation(ctx, doc.Uid, controller.AnnotationDestination{BlockNumber: 99}, whole)
	expectReason(err, controller.AnnotationBlockNotFound)
	_, err = f.ctrl.CreateAnnotation(ctx, "missing", at, whole)
	expectReason(err, controller.AnnotationDocumentNotFound)
	deleted, err := f.ctrl.AddBlock(ctx, doc.Uid, message("gone"))
	testutil.NoErr(t, err)
	gone := message("gone")
	gone.Status = model.DeletedBlock
	_, err = f.ctrl.UpdateBlock(ctx, doc.Uid, deleted.BlockNumber, gone)
	testutil.NoErr(t, err)
	_, err = f.ctrl.CreateAnnotation(ctx, doc.Uid, controller.AnnotationDestination{BlockNumber: deleted.BlockNumber}, whole)
	expectReason(err, controller.AnnotationDeletedBlock)

	// A content change prunes the outdated range from the new revision.
	_, err = f.ctrl.UpdateBlock(ctx, doc.Uid, number, message("changed"))
	testutil.NoErr(t, err)
	expectAnnotations(t, expectBlockRevision(t, f, doc.Uid, number, 3).Record, []content.Annotation{whole})

	// A retained inactive segment (legacy data, seeded directly) permits
	// exact no-op edits and removal, but cannot be re-targeted to another
	// stale range; mutations do not prune it opportunistically.
	annotateLatest(t, f, doc.Uid, number, []content.Annotation{whole, gamma}, nil)
	_, err = f.ctrl.CreateAnnotation(ctx, doc.Uid, at, content.Annotation{ID: "t", Action: content.ActionHighlight, Path: "/content/text"})
	testutil.NoErr(t, err)
	_, err = f.ctrl.RemoveAnnotation(ctx, doc.Uid, at, content.Annotation{ID: "t", Action: content.ActionHighlight, Path: "/content/text"})
	testutil.NoErr(t, err)
	expectAnnotations(t, expectBlockRevision(t, f, doc.Uid, number, 3).Record, []content.Annotation{whole, gamma})
	_, err = f.ctrl.EditAnnotation(ctx, doc.Uid, at, gamma, gamma)
	testutil.NoErr(t, err)
	_, err = f.ctrl.EditAnnotation(ctx, doc.Uid, at, gamma, textRange("r", content.ActionHighlight, text, "beta", 6))
	expectReason(err, controller.AnnotationStaleSource)
	_, err = f.ctrl.RemoveAnnotation(ctx, doc.Uid, at, gamma)
	testutil.NoErr(t, err)
	expectAnnotations(t, expectBlockRevision(t, f, doc.Uid, number, 3).Record, []content.Annotation{whole})

	// Logical removal: absent IDs are a no-op; present ones are removed.
	_, err = f.ctrl.RemoveLogicalAnnotation(ctx, doc.Uid, "absent")
	testutil.NoErr(t, err)
	_, err = f.ctrl.RemoveLogicalAnnotation(ctx, doc.Uid, "wb")
	testutil.NoErr(t, err)
	expectAnnotations(t, expectBlockRevision(t, f, doc.Uid, number, 3).Record, nil)
}
