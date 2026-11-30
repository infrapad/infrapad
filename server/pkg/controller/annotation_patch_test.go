package controller_test

// Coordinated annotation patches: final-state validation across members,
// blocks, and logical IDs; exact expected removals; all-or-nothing
// rejection; and preservation of unrelated concurrent annotations. The
// shared source-validation matrix is covered by the content tests.

import (
	"context"
	"errors"
	"testing"

	"github.com/infrapad/infrapad/server/internal/testutil"
	"github.com/infrapad/infrapad/server/pkg/content"
	"github.com/infrapad/infrapad/server/pkg/controller"
	"github.com/infrapad/infrapad/server/pkg/extensions/aiagent"
	"github.com/infrapad/infrapad/server/pkg/extensions/slack"
	"github.com/infrapad/infrapad/server/pkg/model"
)

func TestAnnotationPatch(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	doc, err := f.ctrl.CreateDocument(ctx, model.Document{Title: "patch"})
	testutil.NoErr(t, err)
	thread := addThread(t, f, doc.Uid, slackTS(0, 0, 0))
	tx, err := f.ctrl.BeginHostTx(ctx, doc.Uid)
	testutil.NoErr(t, err)
	testutil.NoErr(t, f.ctrl.ExpandTreeTx(ctx, tx, doc.Uid, thread, threadPayload(t, threadAgents,
		sourceMessage("1", 0, 0, "Alice"), sourceMessage("3", 2, 0, "investigation-agent"),
		sourceMessage("4", 3, 0, "Alice"), sourceMessage("5", 4, 0, "Bob")), "host"))
	testutil.NoErr(t, tx.Commit())
	expectChildren(t, f, doc.Uid, thread.BlockNumber, map[model.BlockNumber][]string{
		2: {slackTS(0, 0, 0)}, 3: {slackTS(2, 0, 0)}, 4: {slackTS(3, 0, 0), slackTS(4, 0, 0)},
	})
	text := "alpha beta gamma"
	agent, err := f.ctrl.AddBlock(ctx, doc.Uid, model.Block{Type: aiagent.MessageTypeName, Content: []byte(`{"agent":"bot","text":"` + text + `"}`)})
	testutil.NoErr(t, err)
	// Generated conversation blocks: b1 holds m1, b2 m3, b3 m4 and m5.
	b1, b2, b3 := model.BlockNumber(2), model.BlockNumber(3), model.BlockNumber(4)
	k1, k4, k5 := slack.MessageKey(slackTS(0, 0, 0)), slack.MessageKey(slackTS(3, 0, 0)), slack.MessageKey(slackTS(4, 0, 0))

	body := func(id string, action content.AnnotationAction, start, end int) content.Annotation {
		a := bodyRange(t, f, doc.Uid, b3, k4, id, start, end) // "message 4"
		a.Action = action
		return a
	}
	agentRange := func(id string, action content.AnnotationAction, source string, start, end int) content.Annotation {
		return content.Annotation{ID: id, Action: action, Path: "/content/text",
			Range: &content.TextRange{Start: start, End: end, Fingerprint: content.SourceFingerprint(source)}}
	}
	at := func(number model.BlockNumber, key string) controller.AnnotationDestination {
		return controller.AnnotationDestination{BlockNumber: number, MemberKey: key}
	}
	add := func(dest controller.AnnotationDestination, a content.Annotation) controller.AnnotationAddition {
		return controller.AnnotationAddition{Destination: dest, Annotation: a}
	}
	remove := func(dest controller.AnnotationDestination, a content.Annotation) controller.AnnotationRemoval {
		return controller.AnnotationRemoval{Destination: dest, Expected: a}
	}
	expectRejected := func(err error, reason controller.AnnotationReason, field string) {
		t.Helper()
		var rejected *controller.AnnotationError
		if !errors.As(err, &rejected) || rejected.Reason != reason || rejected.Field != field {
			t.Fatalf("expected %s at %q, got %v", reason, field, err)
		}
	}
	// Annotation-only writes keep every block on its original revision.
	expectRevisions := func() {
		t.Helper()
		for _, number := range []model.BlockNumber{b1, b2, b3, agent.BlockNumber} {
			expectBlockRevision(t, f, doc.Uid, number, 1)
		}
	}

	highlight := body("h", content.ActionHighlight, 0, 9-2) // "message"
	_, err = f.ctrl.CreateAnnotation(ctx, doc.Uid, at(b3, k4), highlight)
	testutil.NoErr(t, err)

	// Trim a highlight while adding one multi-block hide annotation whose
	// k4 range overlaps the original highlight: valid only as a whole.
	trimmed := body("h", content.ActionHighlight, 0, 3)
	hideBody := body("x", content.ActionHide, 4, 9)
	hideBlock := content.Annotation{ID: "x", Action: content.ActionHide}
	hideMember := content.Annotation{ID: "x", Action: content.ActionHide}
	hideText := agentRange("x", content.ActionHide, text, 6, 10)
	_, err = f.ctrl.CreateAnnotation(ctx, doc.Uid, at(b3, k4), hideBody)
	expectRejected(err, controller.AnnotationConflicting, "")
	patch := controller.AnnotationPatch{
		Removals: []controller.AnnotationRemoval{remove(at(b3, k4), highlight)},
		Additions: []controller.AnnotationAddition{
			add(at(b3, k4), trimmed), add(at(b3, k4), hideBody), add(at(b1, ""), hideBlock),
			add(at(b3, k5), hideMember), add(at(agent.BlockNumber, ""), hideText),
		},
	}
	refreshed, err := f.ctrl.ApplyAnnotationPatch(ctx, doc.Uid, patch)
	testutil.NoErr(t, err)
	for _, blk := range refreshed.Blocks {
		if blk.BlockNumber == agent.BlockNumber {
			expectAnnotations(t, blk.Record, []content.Annotation{hideText})
		}
	}
	expectBlockAnnotations(t, f, doc.Uid, b1, []content.Annotation{hideBlock}, nil)
	expectBlockAnnotations(t, f, doc.Uid, b3, nil, map[string][]content.Annotation{k4: {trimmed, hideBody}, k5: {hideMember}})
	expectAnnotations(t, expectBlockRevision(t, f, doc.Uid, agent.BlockNumber, 1).Record, []content.Annotation{hideText})
	expectRevisions()
	expectState := func() {
		t.Helper()
		expectBlockAnnotations(t, f, doc.Uid, b1, []content.Annotation{hideBlock}, nil)
		expectBlockAnnotations(t, f, doc.Uid, b2, nil, nil)
		expectBlockAnnotations(t, f, doc.Uid, b3, nil, map[string][]content.Annotation{k4: {trimmed, hideBody}, k5: {hideMember}})
		expectAnnotations(t, expectBlockRevision(t, f, doc.Uid, agent.BlockNumber, 1).Record, []content.Annotation{hideText})
		expectRevisions()
	}

	// One failing item rejects the entire patch, attributed to the item.
	valid := add(at(b2, ""), content.Annotation{ID: "x", Action: content.ActionHide})
	for name, tc := range map[string]struct {
		patch  controller.AnnotationPatch
		reason controller.AnnotationReason
		field  string
	}{
		"stale addition": {
			patch:  controller.AnnotationPatch{Additions: []controller.AnnotationAddition{valid, add(at(agent.BlockNumber, ""), agentRange("y", content.ActionHide, "older text", 0, 5))}},
			reason: controller.AnnotationStaleSource, field: "additions.1.annotation",
		},
		"ineligible addition": {
			patch:  controller.AnnotationPatch{Additions: []controller.AnnotationAddition{valid, add(at(agent.BlockNumber, ""), content.Annotation{ID: "y", Action: content.ActionHide, Path: "/content/agent"})}},
			reason: controller.AnnotationIneligibleTarget, field: "additions.1.annotation",
		},
		"changed expected segment": {
			patch:  controller.AnnotationPatch{Removals: []controller.AnnotationRemoval{remove(at(b3, k4), highlight)}, Additions: []controller.AnnotationAddition{valid}},
			reason: controller.AnnotationMismatch, field: "removals.0.expected",
		},
		"removal is not broadened to the logical ID": {
			patch:  controller.AnnotationPatch{Removals: []controller.AnnotationRemoval{remove(at(b3, k4), hideBody), remove(at(b2, ""), hideBlock)}},
			reason: controller.AnnotationMismatch, field: "removals.1.expected",
		},
		"missing block": {
			patch:  controller.AnnotationPatch{Additions: []controller.AnnotationAddition{valid, add(at(99, ""), hideBlock)}},
			reason: controller.AnnotationBlockNotFound, field: "additions.1.annotation",
		},
		"missing member": {
			patch:  controller.AnnotationPatch{Additions: []controller.AnnotationAddition{valid, add(at(b3, "missing"), hideMember)}},
			reason: controller.AnnotationMemberNotFound, field: "additions.1.annotation",
		},
		"duplicate of a stored segment": {
			patch:  controller.AnnotationPatch{Additions: []controller.AnnotationAddition{valid, add(at(b1, ""), hideBlock)}},
			reason: controller.AnnotationDuplicate, field: "additions.1.annotation",
		},
		"duplicate within the patch": {
			patch:  controller.AnnotationPatch{Additions: []controller.AnnotationAddition{valid, valid}},
			reason: controller.AnnotationInvalid, field: "additions.1.annotation",
		},
		"final overlap": {
			patch:  controller.AnnotationPatch{Additions: []controller.AnnotationAddition{valid, add(at(b3, k4), body("y", content.ActionHighlight, 2, 5))}},
			reason: controller.AnnotationConflicting, field: "additions",
		},
		"enclosing opposite action": {
			patch:  controller.AnnotationPatch{Additions: []controller.AnnotationAddition{valid, add(at(b1, k1), content.Annotation{ID: "y", Action: content.ActionHighlight})}},
			reason: controller.AnnotationConflicting, field: "additions",
		},
		"logical-ID action conflict across blocks": {
			patch:  controller.AnnotationPatch{Additions: []controller.AnnotationAddition{add(at(b2, ""), content.Annotation{ID: "x", Action: content.ActionHighlight})}},
			reason: controller.AnnotationConflicting, field: "additions.0.annotation",
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := f.ctrl.ApplyAnnotationPatch(ctx, doc.Uid, tc.patch)
			expectRejected(err, tc.reason, tc.field)
			expectState()
		})
	}

	// Logical-ID consistency uses the final state: replacing every hide
	// segment of "x" lets the ID become a highlight.
	newHighlight := add(at(b2, ""), content.Annotation{ID: "x", Action: content.ActionHighlight})
	removeX := []controller.AnnotationRemoval{
		remove(at(b3, k4), hideBody), remove(at(b1, ""), hideBlock), remove(at(b3, k5), hideMember),
	}
	_, err = f.ctrl.ApplyAnnotationPatch(ctx, doc.Uid, controller.AnnotationPatch{Removals: removeX, Additions: []controller.AnnotationAddition{newHighlight}})
	expectRejected(err, controller.AnnotationConflicting, "additions.0.annotation") // hideText remains
	expectState()

	// A concurrent unrelated annotation survives a later patch prepared
	// from an older snapshot, which only touches its own segments.
	concurrent := content.Annotation{ID: "c", Action: content.ActionHighlight}
	_, err = f.ctrl.CreateAnnotation(ctx, doc.Uid, at(b2, ""), concurrent)
	testutil.NoErr(t, err)
	_, err = f.ctrl.ApplyAnnotationPatch(ctx, doc.Uid, controller.AnnotationPatch{
		Removals:  append(removeX, remove(at(agent.BlockNumber, ""), hideText)),
		Additions: []controller.AnnotationAddition{add(at(b3, k5), content.Annotation{ID: "x", Action: content.ActionHighlight})},
	})
	testutil.NoErr(t, err)
	expectBlockAnnotations(t, f, doc.Uid, b1, nil, nil)
	expectBlockAnnotations(t, f, doc.Uid, b2, []content.Annotation{concurrent}, nil)
	expectBlockAnnotations(t, f, doc.Uid, b3, nil, map[string][]content.Annotation{k4: {trimmed}, k5: {{ID: "x", Action: content.ActionHighlight}}})
	expectAnnotations(t, expectBlockRevision(t, f, doc.Uid, agent.BlockNumber, 1).Record, nil)
	expectRevisions()

	// An empty patch is a successful no-op.
	_, err = f.ctrl.ApplyAnnotationPatch(ctx, doc.Uid, controller.AnnotationPatch{})
	testutil.NoErr(t, err)
	_, err = f.ctrl.ApplyAnnotationPatch(ctx, "missing", controller.AnnotationPatch{})
	expectRejected(err, controller.AnnotationDocumentNotFound, "")
}
