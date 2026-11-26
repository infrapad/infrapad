package controller_test

// Annotation lifecycle: stored curation carried through content updates,
// pruning of segments that no longer apply (kept on the previous revision),
// and regrouping. Annotations
// are seeded directly in the store; mutation operations are exercised in the
// regrouping scenario and annotation_mutations_test.go.

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/infrapad/infrapad/server/internal/testext"
	"github.com/infrapad/infrapad/server/internal/testutil"
	"github.com/infrapad/infrapad/server/pkg/content"
	"github.com/infrapad/infrapad/server/pkg/controller"
	"github.com/infrapad/infrapad/server/pkg/extensions/slack"
	"github.com/infrapad/infrapad/server/pkg/model"
)

func TestAnnotationLifecyclePruning(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	doc, err := f.ctrl.CreateDocument(ctx, model.Document{Title: "annotations"})
	testutil.NoErr(t, err)
	snap, err := f.ctrl.AddBlock(ctx, doc.Uid, model.Block{Type: testext.SnapshotTypeName, Content: []byte(`{"name":"Alpha","data":"alpha beta"}`)})
	testutil.NoErr(t, err)
	number := snap.BlockNumber
	update := func(data string) error {
		_, err := f.ctrl.UpdateBlock(ctx, doc.Uid, number, model.Block{Type: testext.SnapshotTypeName, Content: []byte(`{"name":"Alpha","data":"` + data + `"}`)})
		return err
	}
	// A whole-source target, a range on the unchanged name, and a range on
	// the refreshed data.
	whole := content.Annotation{ID: "data", Action: content.ActionHighlight, Path: "/content/data"}
	nameRange := content.Annotation{ID: "nr", Action: content.ActionHighlight, Path: "/content/name",
		Range: &content.TextRange{Start: 0, End: 2, Fingerprint: content.SourceFingerprint("Alpha")}}
	stored := []content.Annotation{whole, nameRange, snapshotRange("r", content.ActionHighlight, "alpha beta", 0, 5)}
	annotateLatest(t, f, doc.Uid, number, stored, nil)

	// Identical content is a no-op.
	testutil.NoErr(t, update("alpha beta"))
	expectBlockRevision(t, f, doc.Uid, number, 1)

	// The range loses its source: it is pruned from a new revision despite
	// the in-place policy, while revision 1 keeps it with its evidence.
	testutil.NoErr(t, update("alpha gamma"))
	expectAnnotations(t, expectBlockRevision(t, f, doc.Uid, number, 2).Record, []content.Annotation{whole, nameRange})
	rev1, err := f.ctrl.GetBlock(ctx, doc.Uid, number, 1)
	testutil.NoErr(t, err)
	expectSnapshotData(t, rev1, "alpha beta")
	expectAnnotations(t, rev1.Record, stored)

	// Nothing invalidated (the whole source survives): further refreshes
	// stay in place, and reverting does not resurrect the pruned range.
	testutil.NoErr(t, update("delta"))
	testutil.NoErr(t, update("alpha beta"))
	latest := expectBlockRevision(t, f, doc.Uid, number, 2)
	expectSnapshotData(t, latest, "alpha beta")
	expectAnnotations(t, latest.Record, []content.Annotation{whole, nameRange})

	// A retained inactive range (seeded directly) that the update would
	// reactivate inside an opposite whole-source hide: the candidate is
	// rejected without a write instead of being pruned.
	conflicting := []content.Annotation{
		{ID: "hide", Action: content.ActionHide, Path: "/content/data"},
		snapshotRange("x", content.ActionHighlight, "alpha gamma", 0, 5),
	}
	annotateLatest(t, f, doc.Uid, number, conflicting, nil)
	if err := update("alpha gamma"); err == nil || !controller.IsInvalidInput(err) {
		t.Fatalf("expected an annotation validation error, got %v", err)
	}
	expectSnapshotData(t, expectBlockRevision(t, f, doc.Uid, number, 2), "alpha beta")
	annotateLatest(t, f, doc.Uid, number, []content.Annotation{whole, nameRange}, nil)

	// Markdown content edits keep the latest curation, pruning the name
	// range whose source changed.
	exported, err := f.ctrl.ExportDocumentMarkdown(ctx, doc.Uid)
	testutil.NoErr(t, err)
	_, err = f.ctrl.PushDocumentMarkdown(ctx, doc.Uid, strings.Replace(exported, "\nAlpha\n", "\nBeta\n", 1), "")
	testutil.NoErr(t, err)
	expectAnnotations(t, expectBlockRevision(t, f, doc.Uid, number, 3).Record, []content.Annotation{whole})
	rev2, err := f.ctrl.GetBlock(ctx, doc.Uid, number, 2)
	testutil.NoErr(t, err)
	expectAnnotations(t, rev2.Record, []content.Annotation{whole, nameRange})

	// Generated output is reconstructed without annotations by the expander;
	// stored curation is inherited and pruned the same way.
	submit := func(childData string) {
		t.Helper()
		_, err := f.ctrl.SubmitBlockPayload(ctx, doc.Uid, number, []byte(`{"children":[{"key":"k","name":"x","data":"`+childData+`"}]}`), "host")
		testutil.NoErr(t, err)
	}
	submit("one two")
	child := childByKey(t, f, doc.Uid, number, "k")
	block := content.Annotation{ID: "block", Action: content.ActionHighlight}
	childAnnotations := []content.Annotation{block, snapshotRange("cr", content.ActionHighlight, "one two", 4, 7)}
	annotateLatest(t, f, doc.Uid, child.BlockNumber, childAnnotations, nil)
	submit("one two")
	expectBlockRevision(t, f, doc.Uid, child.BlockNumber, 1)
	submit("one three")
	expectAnnotations(t, expectBlockRevision(t, f, doc.Uid, child.BlockNumber, 2).Record, []content.Annotation{block})
	childRev1, err := f.ctrl.GetBlock(ctx, doc.Uid, child.BlockNumber, 1)
	testutil.NoErr(t, err)
	expectAnnotations(t, childRev1.Record, childAnnotations)
	submit("four")
	expectAnnotations(t, expectBlockRevision(t, f, doc.Uid, child.BlockNumber, 2).Record, []content.Annotation{block})
	// The primary kept its own curation through the refreshes.
	expectAnnotations(t, expectBlockRevision(t, f, doc.Uid, number, 3).Record, []content.Annotation{whole})
}

func TestAnnotationLifecycleRegrouping(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	doc, err := f.ctrl.CreateDocument(ctx, model.Document{Title: "regrouping"})
	testutil.NoErr(t, err)
	t1 := addThread(t, f, doc.Uid, slackTS(0, 0, 0))
	t2 := addThread(t, f, doc.Uid, slackTS(0, 0, 100))
	reconcile := func(thread model.Block, messages ...slack.SourceMessage) {
		t.Helper()
		thread, err := f.ctrl.GetBlock(ctx, doc.Uid, thread.BlockNumber, 0)
		testutil.NoErr(t, err)
		tx, err := f.ctrl.BeginHostTx(ctx, doc.Uid)
		testutil.NoErr(t, err)
		defer tx.Rollback()
		testutil.NoErr(t, f.ctrl.ExpandTreeTx(ctx, tx, doc.Uid, thread, threadPayload(t, threadAgents, messages...), "host"))
		testutil.NoErr(t, tx.Commit())
	}
	m1 := sourceMessage("1", 0, 0, "Alice")
	m3 := sourceMessage("3", 2, 0, "investigation-agent")
	m4 := sourceMessage("4", 3, 0, "Alice")
	m4b := sourceMessage("4b", 3, 40, "Carol")
	m5 := sourceMessage("5", 4, 0, "Bob")
	reconcile(t1, m1, m3, m4, m5)
	expectChildren(t, f, doc.Uid, t1.BlockNumber, map[model.BlockNumber][]string{
		3: {slackTS(0, 0, 0)}, 4: {slackTS(2, 0, 0)}, 5: {slackTS(3, 0, 0), slackTS(4, 0, 0)},
	})

	k4, k5 := slack.MessageKey(slackTS(3, 0, 0)), slack.MessageKey(slackTS(4, 0, 0))
	whole := []content.Annotation{{ID: "wb", Action: content.ActionHighlight}}
	member4 := []content.Annotation{bodyRange(t, f, doc.Uid, 5, k4, "r4", 0, 7)}
	member5 := []content.Annotation{{ID: "m5", Action: content.ActionHighlight}}
	annotateLatest(t, f, doc.Uid, 5, whole, map[string][]content.Annotation{k4: member4, k5: member5})

	// Identical annotated output remains a no-op.
	before := len(f.store.blocks[doc.Uid])
	reconcile(t1, m1, m3, m4, m5)
	if got := len(f.store.blocks[doc.Uid]) - before; got != 0 {
		t.Fatalf("identical payload appended %d revisions", got)
	}

	// A late event of another parent splits the annotated conversation:
	// both fragments get the whole-block segment with the same ID; member
	// segments follow their members only.
	reconcile(t2, sourceMessage("x", 3, 30, "Dave"))
	expectChildren(t, f, doc.Uid, t1.BlockNumber, map[model.BlockNumber][]string{
		3: {slackTS(0, 0, 0)}, 4: {slackTS(2, 0, 0)}, 5: {slackTS(3, 0, 0)}, 7: {slackTS(4, 0, 0)},
	})
	expectBlockAnnotations(t, f, doc.Uid, 5, whole, map[string][]content.Annotation{k4: member4})
	expectBlockAnnotations(t, f, doc.Uid, 7, whole, map[string][]content.Annotation{k5: member5})
	expectBlockAnnotations(t, f, doc.Uid, 3, nil, nil)
	expectBlockAnnotations(t, f, doc.Uid, 6, nil, nil)
	// The earlier revision keeps the original evidence and annotations.
	rev1, err := f.ctrl.GetBlock(ctx, doc.Uid, 5, 1)
	testutil.NoErr(t, err)
	if len(content.Members(rev1.Record)) != 2 {
		t.Fatal("revision 1 lost its original members")
	}
	expectAnnotations(t, rev1.Record, whole)

	// Split copies share the logical ID: local segment operations leave the
	// sibling untouched, a local action edit cannot diverge from it, and
	// logical removal acts on every live copy.
	at5, at7 := controller.AnnotationDestination{BlockNumber: 5}, controller.AnnotationDestination{BlockNumber: 7}
	_, err = f.ctrl.EditAnnotation(ctx, doc.Uid, at5, whole[0], content.Annotation{ID: "wb", Action: content.ActionHide})
	var rejected *controller.AnnotationError
	if !errors.As(err, &rejected) || rejected.Reason != controller.AnnotationConflicting {
		t.Fatalf("expected a cross-block action conflict, got %v", err)
	}
	_, err = f.ctrl.RemoveAnnotation(ctx, doc.Uid, at5, whole[0])
	testutil.NoErr(t, err)
	expectBlockAnnotations(t, f, doc.Uid, 5, nil, map[string][]content.Annotation{k4: member4})
	expectBlockAnnotations(t, f, doc.Uid, 7, whole, map[string][]content.Annotation{k5: member5})
	_, err = f.ctrl.CreateAnnotation(ctx, doc.Uid, at5, whole[0])
	testutil.NoErr(t, err)
	_, err = f.ctrl.RemoveLogicalAnnotation(ctx, doc.Uid, "wb")
	testutil.NoErr(t, err)
	expectBlockAnnotations(t, f, doc.Uid, 5, nil, map[string][]content.Annotation{k4: member4})
	expectBlockAnnotations(t, f, doc.Uid, 7, nil, map[string][]content.Annotation{k5: member5})
	for _, at := range []controller.AnnotationDestination{at5, at7} {
		_, err = f.ctrl.CreateAnnotation(ctx, doc.Uid, at, whole[0])
		testutil.NoErr(t, err)
	}
	expectBlockAnnotations(t, f, doc.Uid, 5, whole, map[string][]content.Annotation{k4: member4})
	// Annotation-only writes kept the generated revisions in place.
	expectBlockRevision(t, f, doc.Uid, 7, 1)

	// Removing the separator keeps the boundary; a compatible new member
	// extends the preceding annotated group and receives the whole-block
	// segment, but no member segments.
	reconcile(t2)
	deleteTx, err := f.ctrl.BeginHostTx(ctx, doc.Uid)
	testutil.NoErr(t, err)
	_, err = f.ctrl.DeleteBlockTreeTx(ctx, deleteTx, doc.Uid, t2.BlockNumber, "host")
	testutil.NoErr(t, err)
	testutil.NoErr(t, deleteTx.Commit())
	reconcile(t1, m1, m3, m4, m4b, m5)
	expectChildren(t, f, doc.Uid, t1.BlockNumber, map[model.BlockNumber][]string{
		3: {slackTS(0, 0, 0)}, 4: {slackTS(2, 0, 0)}, 5: {slackTS(3, 0, 0), slackTS(3, 40, 0)}, 7: {slackTS(4, 0, 0)},
	})
	expectBlockAnnotations(t, f, doc.Uid, 5, whole, map[string][]content.Annotation{k4: member4})
	expectBlockAnnotations(t, f, doc.Uid, 7, whole, map[string][]content.Annotation{k5: member5})

	// A changed body prunes its member's range from a new revision; the
	// previous revision keeps it.
	changed := m4
	changed.Text = "message 4 edited"
	previous, err := f.ctrl.GetBlock(ctx, doc.Uid, 5, 0)
	testutil.NoErr(t, err)
	reconcile(t1, m1, m3, changed, m4b, m5)
	expectBlockAnnotations(t, f, doc.Uid, 5, whole, nil)
	if pruned := expectBlockRevision(t, f, doc.Uid, 5, previous.RevisionNumber+1); len(content.Members(pruned.Record)) != 2 {
		t.Fatal("unexpected members after the body change")
	}
	kept, err := f.ctrl.GetBlock(ctx, doc.Uid, 5, previous.RevisionNumber)
	testutil.NoErr(t, err)
	if members := content.Members(kept.Record); !reflect.DeepEqual(members[0].Annotations(), member4) {
		t.Fatalf("previous revision lost the pruned range: %+v", members[0].Annotations())
	}

	// Removed members do not resurrect their annotations when returning.
	reconcile(t1, m1, m3, m4b)
	reconcile(t1, m1, m3, m4, m4b, m5)
	expectBlockAnnotations(t, f, doc.Uid, 5, whole, nil)
	for number, keys := range liveChildren(t, f, doc.Uid, t1.BlockNumber) {
		if number != 5 {
			expectBlockAnnotations(t, f, doc.Uid, number, nil, nil)
			continue
		}
		if len(keys) != 3 {
			t.Fatalf("expected the returning members to join block 5, got %v", keys)
		}
	}

	// A new separator splits block 5 while m5's body changes: the new
	// fragment receives the whole-block segment, but m5's range is pruned.
	annotateLatest(t, f, doc.Uid, 5, whole, map[string][]content.Annotation{k5: {bodyRange(t, f, doc.Uid, 5, k5, "r5", 0, 7)}})
	changed5 := m5
	changed5.Text = "message 5 edited"
	reconcile(t1, m1, m3, m4, m4b, sourceMessage("3", 3, 50, "investigation-agent"), changed5)
	fragment := blockWithMember(t, f, doc.Uid, k5)
	if fragment.BlockNumber == 5 || fragment.RevisionNumber != 1 {
		t.Fatalf("expected m5 in a new fragment, got block %d revision %d", fragment.BlockNumber, fragment.RevisionNumber)
	}
	expectBlockAnnotations(t, f, doc.Uid, fragment.BlockNumber, whole, nil)
	expectBlockAnnotations(t, f, doc.Uid, 5, whole, nil)
}

// blockWithMember returns the latest live block holding the member key.
func blockWithMember(t *testing.T, f *fixture, documentUID model.DocumentUID, key string) model.Block {
	t.Helper()
	blocks, err := f.ctrl.ListBlocks(context.Background(), documentUID)
	testutil.NoErr(t, err)
	for _, blk := range blocks {
		for _, member := range content.Members(blk.Record) {
			if member.Key() == key {
				return blk
			}
		}
	}
	t.Fatalf("no live block holds member %q", key)
	return model.Block{}
}

// annotateLatest replaces the annotations of a block's latest revision in
// place, seeding arbitrary curation without the mutation operations.
func annotateLatest(t *testing.T, f *fixture, documentUID model.DocumentUID, number model.BlockNumber, envelope []content.Annotation, members map[string][]content.Annotation) {
	t.Helper()
	ctx := context.Background()
	latest, err := f.store.Blocks().Get(ctx, documentUID, number, 0)
	testutil.NoErr(t, err)
	record, err := f.registry.DecodeRecord(latest.Type, latest.SerializedRecord.Data)
	testutil.NoErr(t, err)
	var annotated content.Record
	if collection, ok := record.(content.GroupableRecord); ok {
		var items []content.KeyedRecord
		for _, member := range collection.KeyedItems() {
			items = append(items, content.NewKeyedItem(member.ContentType(), member.Key(), member.Timestamp(), member.(content.ItemRecord).Content(), members[member.Key()]))
		}
		annotated, err = record.ContentType().(content.GroupableContentType).NewCollection(items, envelope)
		testutil.NoErr(t, err)
	} else {
		item := record.(content.ItemRecord)
		if keyed, ok := record.(content.KeyedRecord); ok {
			annotated = content.NewKeyedItem(record.ContentType(), keyed.Key(), record.Timestamp(), item.Content(), envelope)
		} else {
			annotated = content.NewItem(record.ContentType(), record.Timestamp(), item.Content(), envelope)
		}
	}
	testutil.NoErr(t, content.ValidateAnnotations(annotated))
	data, err := content.EncodeRecord(annotated)
	testutil.NoErr(t, err)
	_, err = f.store.Blocks().ReplaceLatest(ctx, documentUID, number, latest.RevisionNumber, model.SerializedRecord{Type: latest.Type, Data: data})
	testutil.NoErr(t, err)
}

// snapshotRange is a range segment on a Test/Snapshot's data string.
func snapshotRange(id string, action content.AnnotationAction, data string, start, end int) content.Annotation {
	return content.Annotation{ID: id, Action: action, Path: "/content/data",
		Range: &content.TextRange{Start: start, End: end, Fingerprint: content.SourceFingerprint(data)}}
}

// bodyRange is a range segment on the current body of a Slack member.
func bodyRange(t *testing.T, f *fixture, documentUID model.DocumentUID, number model.BlockNumber, key, id string, start, end int) content.Annotation {
	t.Helper()
	blk, err := f.ctrl.GetBlock(context.Background(), documentUID, number, 0)
	testutil.NoErr(t, err)
	values, err := content.ResolveSourceValues(blk.Record, content.MemberContentPath(key, content.FieldSegment("body")))
	testutil.NoErr(t, err)
	return content.Annotation{ID: id, Action: content.ActionHighlight, Path: "/content/body",
		Range: &content.TextRange{Start: start, End: end, Fingerprint: content.SourceFingerprint(values[0].(string))}}
}

func expectSnapshotData(t *testing.T, blk model.Block, data string) {
	t.Helper()
	item, err := content.ItemView[testext.Snapshot](blk.Record)
	testutil.NoErr(t, err)
	if item.ContentValue.Data != data {
		t.Fatalf("block %d revision %d: expected data %q, got %q", blk.BlockNumber, blk.RevisionNumber, data, item.ContentValue.Data)
	}
}

func expectAnnotations(t *testing.T, record content.Record, want []content.Annotation) {
	t.Helper()
	if got := record.Annotations(); !(len(got) == 0 && len(want) == 0) && !reflect.DeepEqual(got, want) {
		t.Fatalf("expected annotations %+v, got %+v", want, got)
	}
}

// expectBlockAnnotations checks the latest envelope annotations of a block
// and the annotations of every member (members absent from members carry none).
func expectBlockAnnotations(t *testing.T, f *fixture, documentUID model.DocumentUID, number model.BlockNumber, envelope []content.Annotation, members map[string][]content.Annotation) {
	t.Helper()
	blk, err := f.ctrl.GetBlock(context.Background(), documentUID, number, 0)
	testutil.NoErr(t, err)
	expectAnnotations(t, blk.Record, envelope)
	if collection, ok := blk.Record.(content.GroupableRecord); ok {
		for _, member := range collection.KeyedItems() {
			if got, want := member.Annotations(), members[member.Key()]; !(len(got) == 0 && len(want) == 0) && !reflect.DeepEqual(got, want) {
				t.Fatalf("block %d member %q: expected annotations %+v, got %+v", number, member.Key(), want, got)
			}
		}
	}
}

// liveChildren returns the member keys of each live direct child of parent.
func liveChildren(t *testing.T, f *fixture, documentUID model.DocumentUID, parent model.BlockNumber) map[model.BlockNumber][]string {
	t.Helper()
	blocks, err := f.ctrl.ListBlocks(context.Background(), documentUID)
	testutil.NoErr(t, err)
	out := map[model.BlockNumber][]string{}
	for _, blk := range blocks {
		if blk.ParentBlockNumber == nil || *blk.ParentBlockNumber != parent {
			continue
		}
		for _, member := range content.Members(blk.Record) {
			out[blk.BlockNumber] = append(out[blk.BlockNumber], member.Key())
		}
	}
	return out
}
