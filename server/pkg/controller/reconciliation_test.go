package controller_test

// Payload reconciliation lifecycle with the Slack/AI-agent slice: two
// thread primaries whose output interleaves, reconciled through the
// trusted host path in document-locked transactions.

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
	"github.com/infrapad/infrapad/server/pkg/extensions/core"
	"github.com/infrapad/infrapad/server/pkg/extensions/slack"
	"github.com/infrapad/infrapad/server/pkg/model"
)

// threadAgents is the per-payload user-ID → agent-name mapping of the
// fixture payloads: user U3 is the investigation agent.
var threadAgents = map[string]string{"U3": "investigation-agent"}

func TestPayloadReconciliationLifecycle(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	ctrl := f.ctrl
	doc, err := ctrl.CreateDocument(ctx, model.Document{Title: "reconciliation"})
	testutil.NoErr(t, err)
	t1 := addThread(t, f, doc.Uid, slackTS(0, 0, 0))
	t2 := addThread(t, f, doc.Uid, slackTS(0, 0, 100))

	reconcile := func(thread model.Block, messages ...slack.SourceMessage) {
		t.Helper()
		// Payloads revise the primary timestamp: expand its latest revision.
		thread, err := ctrl.GetBlock(ctx, doc.Uid, thread.BlockNumber, 0)
		testutil.NoErr(t, err)
		tx, err := ctrl.BeginHostTx(ctx, doc.Uid)
		testutil.NoErr(t, err)
		defer tx.Rollback()
		testutil.NoErr(t, ctrl.ExpandTreeTx(ctx, tx, doc.Uid, thread, threadPayload(t, threadAgents, messages...), "host"))
		testutil.NoErr(t, tx.Commit())
	}
	revisions := func() int { return len(f.store.blocks[doc.Uid]) }

	m1 := sourceMessage("1", 0, 0, "Alice")
	m2 := sourceMessage("2", 1, 0, "Bob")
	m3 := sourceMessage("3", 2, 0, "investigation-agent")
	m4 := sourceMessage("4", 3, 0, "Alice")
	m4b := sourceMessage("4b", 3, 40, "Carol")
	m5 := sourceMessage("5", 4, 0, "Bob")

	// Initial output: the agent message splits the human conversation.
	reconcile(t1, m1, m2, m3, m4, m5)
	expectChildren(t, f, doc.Uid, t1.BlockNumber, map[model.BlockNumber][]string{
		3: {slackTS(0, 0, 0), slackTS(1, 0, 0)}, 4: {slackTS(2, 0, 0)}, 5: {slackTS(3, 0, 0), slackTS(4, 0, 0)},
	})
	// An identical payload creates no revisions anywhere.
	before := revisions()
	reconcile(t1, m1, m2, m3, m4, m5)
	if got := revisions() - before; got != 0 {
		t.Fatalf("identical payload appended %d revisions", got)
	}

	// A late event of another primary splits the existing conversation;
	// the fragment holding the earliest member keeps the block number.
	x := sourceMessage("x", 3, 30, "Dave")
	reconcile(t2, x)
	expectChildren(t, f, doc.Uid, t2.BlockNumber, map[model.BlockNumber][]string{6: {slackTS(3, 30, 0)}})
	expectChildren(t, f, doc.Uid, t1.BlockNumber, map[model.BlockNumber][]string{
		3: {slackTS(0, 0, 0), slackTS(1, 0, 0)}, 4: {slackTS(2, 0, 0)}, 5: {slackTS(3, 0, 0)}, 7: {slackTS(4, 0, 0)},
	})
	expectRevision(t, f, doc.Uid, 3, 1)
	expectRevision(t, f, doc.Uid, 5, 2)

	// Clearing the payload removes the generated separator, but the thread
	// reference keeps its inferred 3:30 timestamp. Delete it too so there
	// is no remaining separator between the surviving conversation groups.
	before = revisions()
	reconcile(t2)
	if got := revisions() - before; got != 1 {
		t.Fatalf("expected only the generated separator deletion, got %d revisions", got)
	}
	deleteTx, err := ctrl.BeginHostTx(ctx, doc.Uid)
	testutil.NoErr(t, err)
	defer deleteTx.Rollback()
	deleted, err := ctrl.DeleteBlockTreeTx(ctx, deleteTx, doc.Uid, t2.BlockNumber, "host")
	testutil.NoErr(t, err)
	testutil.NoErr(t, deleteTx.Commit())
	if len(deleted) != 1 {
		t.Fatalf("expected only the thread reference deletion, got %d revisions", len(deleted))
	}
	expectStatus(t, f, doc.Uid, t2.BlockNumber, model.DeletedBlock)
	// Removing both separators keeps the surviving groups distinct.
	expectChildren(t, f, doc.Uid, t1.BlockNumber, map[model.BlockNumber][]string{
		3: {slackTS(0, 0, 0), slackTS(1, 0, 0)}, 4: {slackTS(2, 0, 0)}, 5: {slackTS(3, 0, 0)}, 7: {slackTS(4, 0, 0)},
	})
	expectStatus(t, f, doc.Uid, 6, model.DeletedBlock)

	// A member inserted between preserved compatible groups attaches to
	// the preceding group.
	reconcile(t1, m1, m2, m3, m4, m4b, m5)
	expectChildren(t, f, doc.Uid, t1.BlockNumber, map[model.BlockNumber][]string{
		3: {slackTS(0, 0, 0), slackTS(1, 0, 0)}, 4: {slackTS(2, 0, 0)}, 5: {slackTS(3, 0, 0), slackTS(3, 40, 0)}, 7: {slackTS(4, 0, 0)},
	})
	expectRevision(t, f, doc.Uid, 7, 1)

	// A nested descendant of the agent block, interleaved between 4 and 4b.
	tx, err := ctrl.BeginHostTx(ctx, doc.Uid)
	testutil.NoErr(t, err)
	nested, err := ctrl.CreateChildBlockTx(ctx, tx, doc.Uid, 4,
		content.NewKeyedItem(f.markdownType, "note", messageTime(3, 20), core.Markdown{Text: "note"}, nil), "host")
	testutil.NoErr(t, err)
	testutil.NoErr(t, tx.Commit())

	// Removing the anchor and the agent message: the conversation keeps
	// its number, the agent block and its descendant are deleted, and the
	// retired descendant no longer splits the following group.
	reconcile(t1, m2, m4, m4b, m5)
	expectChildren(t, f, doc.Uid, t1.BlockNumber, map[model.BlockNumber][]string{
		3: {slackTS(1, 0, 0)}, 5: {slackTS(3, 0, 0), slackTS(3, 40, 0)}, 7: {slackTS(4, 0, 0)},
	})
	expectStatus(t, f, doc.Uid, 4, model.DeletedBlock)
	expectStatus(t, f, doc.Uid, nested.BlockNumber, model.DeletedBlock)

	// Removing all output, then returning keys: no resurrection.
	reconcile(t1)
	expectChildren(t, f, doc.Uid, t1.BlockNumber, map[model.BlockNumber][]string{})
	reconcile(t1, m1, m2, m3, m4, m5)
	expectChildren(t, f, doc.Uid, t1.BlockNumber, map[model.BlockNumber][]string{
		9:  {slackTS(0, 0, 0), slackTS(1, 0, 0)},
		10: {slackTS(2, 0, 0)},
		11: {slackTS(3, 0, 0), slackTS(4, 0, 0)},
	})
	for _, number := range []model.BlockNumber{3, 4, 5, 7} {
		expectStatus(t, f, doc.Uid, number, model.DeletedBlock)
	}
}

// TestReconciliationEqualTimePlanning covers deterministic planning of
// equal timestamps across primaries: owners order by primary block number,
// and new blocks are allocated in planner order. Within one payload,
// Slack timestamps are unique identities, so distinct microseconds keep
// same-wall-clock members distinct.
func TestReconciliationEqualTimePlanning(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	ctrl := f.ctrl
	doc, err := ctrl.CreateDocument(ctx, model.Document{Title: "equal time"})
	testutil.NoErr(t, err)
	t1 := addThread(t, f, doc.Uid, slackTS(0, 0, 0))
	t2 := addThread(t, f, doc.Uid, slackTS(0, 0, 100))

	tx, err := ctrl.BeginHostTx(ctx, doc.Uid)
	testutil.NoErr(t, err)
	defer tx.Rollback()
	err = ctrl.ExpandTreeTx(ctx, tx, doc.Uid, t1, threadPayload(t, threadAgents,
		sourceMessage("a", 0, 0, "Alice"),
		sourceMessageAt("b", 0, 0, 100, "Bob"),
		sourceMessage("d", 1, 0, "Dave"),
	), "host")
	testutil.NoErr(t, err)
	// Same transaction: the second reconciliation sees the first one's
	// output. Thread 2 sorts after thread 1 at equal time.
	err = ctrl.ExpandTreeTx(ctx, tx, doc.Uid, t2, threadPayload(t, threadAgents,
		sourceMessageAt("c", 0, 0, 200, "Carol"),
		sourceMessage("e", 1, 0, "Erin"),
	), "host")
	testutil.NoErr(t, err)
	testutil.NoErr(t, tx.Commit())

	expectChildren(t, f, doc.Uid, t1.BlockNumber, map[model.BlockNumber][]string{
		3: {slackTS(0, 0, 0), slackTS(0, 0, 100)}, 5: {slackTS(1, 0, 0)},
	})
	expectChildren(t, f, doc.Uid, t2.BlockNumber, map[model.BlockNumber][]string{
		4: {slackTS(0, 0, 200)}, 6: {slackTS(1, 0, 0)},
	})
}

// addThread adds a Slack thread root primary with a realistic permalink
// derived from the given thread-parent Slack timestamp.
func addThread(t *testing.T, f *fixture, documentUID model.DocumentUID, ts string) model.Block {
	t.Helper()
	thread, err := f.ctrl.AddBlock(context.Background(), documentUID, model.Block{
		Type:    slack.ThreadTypeName,
		Content: []byte(fmt.Sprintf(`{"url":"https://slack.example/archives/C1/p%s"}`, strings.ReplaceAll(ts, ".", ""))),
	})
	testutil.NoErr(t, err)
	return thread
}

// threadPayload builds a complete Slack payload for host expansion.
func threadPayload(t *testing.T, agents map[string]string, messages ...slack.SourceMessage) json.RawMessage {
	t.Helper()
	payload, err := json.Marshal(slack.Payload{Agents: agents, Messages: append([]slack.SourceMessage{}, messages...)})
	testutil.NoErr(t, err)
	return payload
}

// sourceMessage builds a realistic enriched source message keyed by a
// Slack timestamp matching the wall-clock event time of the fixture
// (messageTime below).
func sourceMessage(id string, minute, second int, author string) slack.SourceMessage {
	return sourceMessageAt(id, minute, second, 0, author)
}

// sourceMessageAt is sourceMessage with explicit microseconds, keeping
// same-wall-clock messages distinct.
func sourceMessageAt(id string, minute, second, micro int, author string) slack.SourceMessage {
	return slack.SourceMessage{
		Ts:       slackTS(minute, second, micro),
		User:     "U" + id,
		Text:     "message " + id,
		UserName: author,
	}
}

// slackBase is the Unix seconds of the fixture's wall-clock origin; Slack
// timestamps are derived from it so event times interleave with messageTime.
var slackBase = time.Date(2026, 10, 25, 10, 0, 0, 0, time.UTC).Unix()

// slackTS returns a realistic Slack message timestamp for the wall-clock
// offset, with microseconds keeping same-time identities distinct.
func slackTS(minute, second, micro int) string {
	return fmt.Sprintf("%d.%06d", slackBase+int64(minute)*60+int64(second), micro)
}

func messageTime(minute, second int) time.Time {
	return time.Date(2026, 10, 25, 10, minute, second, 0, time.UTC)
}

// expectChildren checks the live direct children of parent: block number
// to Slack message timestamps in persisted member order.
func expectChildren(t *testing.T, f *fixture, documentUID model.DocumentUID, parent model.BlockNumber, want map[model.BlockNumber][]string) {
	t.Helper()
	blocks, err := f.ctrl.ListBlocks(context.Background(), documentUID)
	testutil.NoErr(t, err)
	got := map[model.BlockNumber][]string{}
	for _, blk := range blocks {
		if blk.Status == model.DeletedBlock || blk.ParentBlockNumber == nil || *blk.ParentBlockNumber != parent {
			continue
		}
		var ids []string
		for _, member := range content.Members(blk.Record) {
			ids = append(ids, member.Key()[len("slack-message:"):])
		}
		got[blk.BlockNumber] = ids
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("children of %d: expected %v, got %v", parent, want, got)
	}
}

func expectRevision(t *testing.T, f *fixture, documentUID model.DocumentUID, number model.BlockNumber, revision model.RevisionNumber) {
	t.Helper()
	blk, err := f.ctrl.GetBlock(context.Background(), documentUID, number, 0)
	testutil.NoErr(t, err)
	if blk.RevisionNumber != revision {
		t.Fatalf("block %d: expected revision %d, got %d", number, revision, blk.RevisionNumber)
	}
}

func expectStatus(t *testing.T, f *fixture, documentUID model.DocumentUID, number model.BlockNumber, status model.BlockStatus) {
	t.Helper()
	blk, err := f.ctrl.GetBlock(context.Background(), documentUID, number, 0)
	testutil.NoErr(t, err)
	if blk.Status != status {
		t.Fatalf("block %d: expected status %s, got %s", number, status, blk.Status)
	}
}
