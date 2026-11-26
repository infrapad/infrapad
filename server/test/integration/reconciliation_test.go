package integration

// Payload reconciliation against the real PostgreSQL store: a
// cross-primary regrouping commits atomically and durably carries
// annotations to every fragment, rolling back after a successful
// reconciliation leaves every revision unchanged, a changed body prunes its
// range from the new revision only, and an annotation validation failure
// rejects the whole reconciliation without writes.

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/infrapad/infrapad/server/internal/testutil"
	"github.com/infrapad/infrapad/server/pkg/content"
	"github.com/infrapad/infrapad/server/pkg/controller"
	"github.com/infrapad/infrapad/server/pkg/extensions/aiagent"
	"github.com/infrapad/infrapad/server/pkg/extensions/slack"
	"github.com/infrapad/infrapad/server/pkg/model"
	"github.com/infrapad/infrapad/server/pkg/store"
	"github.com/infrapad/infrapad/server/pkg/store/postgres"
)

func TestPayloadReconciliationTransactions(t *testing.T) {
	ctx := context.Background()

	db, err := postgres.OpenPG(testConnStr())
	testutil.NoErr(t, err)
	defer db.Close()

	agentType := aiagent.NewMessageType()
	conversationType := slack.NewConversationType()
	threadType := slack.NewThreadType(conversationType, agentType)
	registry, err := content.NewRegistry([]content.ContentType{agentType, threadType, conversationType})
	testutil.NoErr(t, err)
	ctrl := controller.New(postgres.NewStore(db), registry)

	doc, err := ctrl.CreateDocument(ctx, model.Document{Title: "payload reconciliation"})
	testutil.NoErr(t, err)
	addThread := func(ts string) model.Block {
		blk, err := ctrl.AddBlock(ctx, doc.Uid, model.Block{Type: slack.ThreadTypeName, Content: []byte(`{"url":"https://slack.example/archives/C1/p` + strings.ReplaceAll(ts, ".", "") + `"}`)})
		testutil.NoErr(t, err)
		return blk
	}
	t1 := addThread("1788873542.000000")
	t2 := addThread("1788873542.000100")

	// reconcile processes a payload through the production host entry
	// point, returning the transaction and actual appended revision count.
	// The caller decides whether to commit or roll back.
	reconcile := func(thread model.Block, messages ...slack.SourceMessage) (store.Tx, int) {
		t.Helper()
		// Payloads revise the primary timestamp: expand its latest revision.
		thread, err := ctrl.GetBlock(ctx, doc.Uid, thread.BlockNumber, 0)
		testutil.NoErr(t, err)
		payload, err := json.Marshal(slack.Payload{Messages: append([]slack.SourceMessage{}, messages...)})
		testutil.NoErr(t, err)
		tx, err := ctrl.BeginHostTx(ctx, doc.Uid)
		testutil.NoErr(t, err)
		t.Cleanup(func() { tx.Rollback() })
		before, err := tx.Blocks().List(ctx, doc.Uid)
		testutil.NoErr(t, err)
		testutil.NoErr(t, ctrl.ExpandTreeTx(ctx, tx, doc.Uid, thread, payload, "host"))
		after, err := tx.Blocks().List(ctx, doc.Uid)
		testutil.NoErr(t, err)
		return tx, len(after) - len(before)
	}
	// slackBase aligns Slack timestamps with the identityAt wall clock.
	slackBase := identityAt(0).Unix()
	message := func(id string, minute, second int) slack.SourceMessage {
		return slack.SourceMessage{
			Ts:       slackMessageTS(slackBase, minute, second, 0),
			User:     "U" + id,
			Text:     "message " + id,
			UserName: "author-" + id,
		}
	}
	// revisionCounts returns the number of revisions per block.
	revisionCounts := func() map[model.BlockNumber]int {
		blocks, err := ctrl.ListBlocks(ctx, doc.Uid)
		testutil.NoErr(t, err)
		counts := map[model.BlockNumber]int{}
		for _, blk := range blocks {
			history, err := ctrl.ListBlockHistory(ctx, doc.Uid, blk.BlockNumber)
			testutil.NoErr(t, err)
			counts[blk.BlockNumber] = len(history)
		}
		return counts
	}

	tx, _ := reconcile(t1, message("1", 0, 0), message("2", 1, 0), message("3", 2, 0))
	testutil.NoErr(t, tx.Commit())
	blocks, err := ctrl.ListBlocks(ctx, doc.Uid)
	testutil.NoErr(t, err)
	var conversation model.BlockNumber
	for _, blk := range blocks {
		if blk.ParentBlockNumber != nil && *blk.ParentBlockNumber == t1.BlockNumber {
			for _, member := range content.Members(blk.Record) {
				if member.Key() == slack.MessageKey(slackMessageTS(slackBase, 0, 0, 0)) {
					conversation = blk.BlockNumber
				}
			}
		}
	}
	if conversation == 0 {
		t.Fatal("initial payload did not persist the conversation")
	}
	k1, k3 := slack.MessageKey(slackMessageTS(slackBase, 0, 0, 0)), slack.MessageKey(slackMessageTS(slackBase, 2, 0, 0))
	whole := []content.Annotation{{ID: "wb", Action: content.ActionHighlight}}
	member1 := []content.Annotation{{ID: "m1", Action: content.ActionHighlight}}
	member3 := []content.Annotation{bodyRange("r3", "message 3", 0, 7)}
	annotateLatest(t, ctrl, registry, doc.Uid, conversation, whole, map[string][]content.Annotation{k1: member1, k3: member3})

	// Thread 2's late event splits thread 1's conversation: both
	// primaries' changes commit together.
	tx, appended := reconcile(t2, message("x", 1, 30))
	testutil.NoErr(t, tx.Commit())
	if appended != 4 { // primary timestamp + conversation revision + two new blocks
		t.Fatalf("expected 4 revisions, got %d", appended)
	}
	primary, err := ctrl.GetBlock(ctx, doc.Uid, t2.BlockNumber, 0)
	testutil.NoErr(t, err)
	if primary.RevisionNumber != 2 || !primary.Record.Timestamp().Equal(identityAt(1).Add(30*time.Second)) {
		t.Fatalf("primary timestamp not updated atomically: revision %d, timestamp %s", primary.RevisionNumber, primary.Record.Timestamp())
	}
	latest, err := ctrl.GetBlock(ctx, doc.Uid, conversation, 0)
	testutil.NoErr(t, err)
	if keys := content.Members(latest.Record); len(keys) != 2 || keys[1].Key() != slack.MessageKey(slackMessageTS(slackBase, 1, 0, 0)) || latest.RevisionNumber != 2 {
		t.Fatalf("conversation not split atomically: revision %d, %d members", latest.RevisionNumber, len(keys))
	}
	// Both fragments durably carry the whole-block segment (same ID);
	// member segments follow their members.
	fragment := blockWithMember(t, ctrl, doc.Uid, k3)
	expectStoredAnnotations(t, latest, whole, map[string][]content.Annotation{k1: member1})
	expectStoredAnnotations(t, fragment, whole, map[string][]content.Annotation{k3: member3})

	// A successful reconciliation rolled back leaves all revisions
	// unchanged.
	before := revisionCounts()
	tx, appended = reconcile(t2)
	if appended == 0 {
		t.Fatal("expected the removal to produce revisions before rollback")
	}
	testutil.NoErr(t, tx.Rollback())
	after := revisionCounts()
	if len(after) != len(before) {
		t.Fatalf("rollback changed blocks: %v -> %v", before, after)
	}
	for number, count := range before {
		if after[number] != count {
			t.Fatalf("rollback changed revisions of block %d: %d -> %d", number, count, after[number])
		}
	}

	// A changed body durably prunes its member's range from a new revision
	// of the fragment; the previous revision keeps it with its evidence.
	changed := message("3", 2, 0)
	changed.Text = "message 3 changed"
	tx, _ = reconcile(t1, message("1", 0, 0), message("2", 1, 0), changed)
	testutil.NoErr(t, tx.Commit())
	pruned, err := ctrl.GetBlock(ctx, doc.Uid, fragment.BlockNumber, 0)
	testutil.NoErr(t, err)
	if pruned.RevisionNumber != fragment.RevisionNumber+1 {
		t.Fatalf("expected a new fragment revision, got %d", pruned.RevisionNumber)
	}
	expectStoredAnnotations(t, pruned, whole, nil)
	previous, err := ctrl.GetBlock(ctx, doc.Uid, fragment.BlockNumber, fragment.RevisionNumber)
	testutil.NoErr(t, err)
	expectStoredAnnotations(t, previous, whole, map[string][]content.Annotation{k3: member3})

	// Revising the body would reactivate a retained inactive range (seeded
	// directly) inside an opposite whole-member hide: the validator rejects the whole
	// reconciliation (including the new member) before any write.
	conflicting := map[string][]content.Annotation{k3: {
		{ID: "hide", Action: content.ActionHide},
		bodyRange("r3", "message 3 revised", 0, 7),
	}}
	annotateLatest(t, ctrl, registry, doc.Uid, fragment.BlockNumber, nil, conflicting)
	revised := message("3", 2, 0)
	revised.Text = "message 3 revised"
	thread, err := ctrl.GetBlock(ctx, doc.Uid, t1.BlockNumber, 0)
	testutil.NoErr(t, err)
	payload, err := json.Marshal(slack.Payload{Messages: []slack.SourceMessage{message("1", 0, 0), message("2", 1, 0), revised, message("4", 3, 0)}})
	testutil.NoErr(t, err)
	before = revisionCounts()
	tx, err = ctrl.BeginHostTx(ctx, doc.Uid)
	testutil.NoErr(t, err)
	if err := ctrl.ExpandTreeTx(ctx, tx, doc.Uid, thread, payload, "host"); err == nil || !controller.IsInvalidInput(err) {
		t.Fatalf("expected an annotation validation rejection, got %v", err)
	}
	testutil.NoErr(t, tx.Rollback())
	if after := revisionCounts(); !reflect.DeepEqual(after, before) {
		t.Fatalf("rejected reconciliation changed revisions: %v -> %v", before, after)
	}
}

// annotateLatest replaces the annotations of a block's latest revision in
// place through the store, standing in for the future mutation API.
func annotateLatest(t *testing.T, ctrl *controller.Controller, registry *content.Registry, documentUID model.DocumentUID, number model.BlockNumber, envelope []content.Annotation, members map[string][]content.Annotation) {
	t.Helper()
	ctx := context.Background()
	tx, err := ctrl.BeginHostTx(ctx, documentUID)
	testutil.NoErr(t, err)
	defer tx.Rollback()
	latest, err := tx.Blocks().Get(ctx, documentUID, number, 0)
	testutil.NoErr(t, err)
	record, err := registry.DecodeRecord(latest.Type, latest.SerializedRecord.Data)
	testutil.NoErr(t, err)
	var items []content.KeyedRecord
	for _, member := range content.Members(record) {
		items = append(items, content.NewKeyedItem(member.ContentType(), member.Key(), member.Timestamp(), member.(content.ItemRecord).Content(), members[member.Key()]))
	}
	annotated, err := record.ContentType().(content.GroupableContentType).NewCollection(items, envelope)
	testutil.NoErr(t, err)
	testutil.NoErr(t, content.ValidateAnnotations(annotated))
	data, err := content.EncodeRecord(annotated)
	testutil.NoErr(t, err)
	_, err = tx.Blocks().ReplaceLatest(ctx, documentUID, number, latest.RevisionNumber, model.SerializedRecord{Type: latest.Type, Data: data})
	testutil.NoErr(t, err)
	testutil.NoErr(t, tx.Commit())
}

// bodyRange is a range segment on a Slack member body, fingerprinting the
// given body (active only while the member body equals it).
func bodyRange(id, body string, start, end int) content.Annotation {
	return content.Annotation{ID: id, Action: content.ActionHighlight, Path: "/content/body",
		Range: &content.TextRange{Start: start, End: end, Fingerprint: content.SourceFingerprint(body)}}
}

// blockWithMember returns the latest live block holding the member key.
func blockWithMember(t *testing.T, ctrl *controller.Controller, documentUID model.DocumentUID, key string) model.Block {
	t.Helper()
	blocks, err := ctrl.ListBlocks(context.Background(), documentUID)
	testutil.NoErr(t, err)
	for _, blk := range blocks {
		for _, member := range content.Members(blk.Record) {
			if blk.ParentBlockNumber != nil && member.Key() == key {
				return blk
			}
		}
	}
	t.Fatalf("no live block holds member %q", key)
	return model.Block{}
}

// expectStoredAnnotations checks the envelope and member annotations of a
// block (members absent from members carry none).
func expectStoredAnnotations(t *testing.T, blk model.Block, envelope []content.Annotation, members map[string][]content.Annotation) {
	t.Helper()
	same := func(got, want []content.Annotation) bool {
		return (len(got) == 0 && len(want) == 0) || reflect.DeepEqual(got, want)
	}
	if !same(blk.Record.Annotations(), envelope) {
		t.Fatalf("block %d: expected annotations %+v, got %+v", blk.BlockNumber, envelope, blk.Record.Annotations())
	}
	for _, member := range content.Members(blk.Record) {
		if !same(member.Annotations(), members[member.Key()]) {
			t.Fatalf("block %d member %q: expected annotations %+v, got %+v", blk.BlockNumber, member.Key(), members[member.Key()], member.Annotations())
		}
	}
}

// slackMessageTS formats a realistic Slack message timestamp aligned with
// the identityAt wall clock of the fixture.
func slackMessageTS(base int64, minute, second, micro int) string {
	return fmt.Sprintf("%d.%06d", base+int64(minute)*60+int64(second), micro)
}
