package controller_test

// Provenance contract tests: nested host-owned parent relationships,
// public/internal write boundaries, generated-block edit protection,
// cascading deletion, and restoration.

import (
	"context"
	"errors"
	"testing"

	"github.com/infrapad/infrapad/server/internal/testutil"
	"github.com/infrapad/infrapad/server/pkg/content"
	"github.com/infrapad/infrapad/server/pkg/controller"
	"github.com/infrapad/infrapad/server/pkg/extensions/core"
	"github.com/infrapad/infrapad/server/pkg/model"
)

// TestProvenanceLifecycle covers the focused provenance scenario: a root,
// child, and grandchild created through the internal host path, provenance
// visible through reads and history, public edit protection, atomic
// cascading deletion with preserved content and parents, and parent-only
// restoration.
func TestProvenanceLifecycle(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	ctrl := f.ctrl
	doc, err := ctrl.CreateDocument(ctx, model.Document{Title: "incident"})
	testutil.NoErr(t, err)

	root, err := ctrl.AddBlock(ctx, doc.Uid, markdownBlock("root"))
	testutil.NoErr(t, err)
	if root.ParentBlockNumber != nil {
		t.Fatalf("public block unexpectedly carries provenance: %d", *root.ParentBlockNumber)
	}

	childTx, err := ctrl.BeginHostTx(ctx, doc.Uid)
	testutil.NoErr(t, err)
	defer childTx.Rollback()
	childRecord := content.NewKeyedItem(f.markdownType, "md:child", at(0), core.Markdown{Text: "child"}, nil)
	child, err := ctrl.CreateChildBlockTx(ctx, childTx, doc.Uid, root.BlockNumber, childRecord, "host")
	testutil.NoErr(t, err)
	testutil.NoErr(t, childTx.Commit())

	grandchildTx, err := ctrl.BeginHostTx(ctx, doc.Uid)
	testutil.NoErr(t, err)
	defer grandchildTx.Rollback()
	grandchildRecord := content.NewKeyedItem(f.markdownType, "md:grandchild", at(0), core.Markdown{Text: "grandchild"}, nil)
	grandchild, err := ctrl.CreateChildBlockTx(ctx, grandchildTx, doc.Uid, child.BlockNumber, grandchildRecord, "host")
	testutil.NoErr(t, err)
	testutil.NoErr(t, grandchildTx.Commit())
	if parentOf(t, child) != root.BlockNumber || parentOf(t, grandchild) != child.BlockNumber {
		t.Fatalf("unexpected provenance: child=%d grandchild=%d", child.BlockNumber, grandchild.BlockNumber)
	}

	// Provenance is returned through document reads and block lists.
	gotDoc, err := ctrl.GetDocument(ctx, doc.Uid)
	testutil.NoErr(t, err)
	if len(gotDoc.Blocks) != 3 {
		t.Fatalf("expected 3 blocks, got %d", len(gotDoc.Blocks))
	}
	for _, blk := range gotDoc.Blocks {
		switch blk.BlockNumber {
		case root.BlockNumber:
			if blk.ParentBlockNumber != nil {
				t.Fatalf("root carries provenance: %d", *blk.ParentBlockNumber)
			}
		case child.BlockNumber:
			if parentOf(t, blk) != root.BlockNumber {
				t.Fatalf("child provenance lost: %d", parentOf(t, blk))
			}
		case grandchild.BlockNumber:
			if parentOf(t, blk) != child.BlockNumber {
				t.Fatalf("grandchild provenance lost: %d", parentOf(t, blk))
			}
		}
	}

	// Roots remain editable, but public writes cannot change generated
	// blocks, even with echoed, omitted, or forged provenance.
	_, err = ctrl.UpdateBlock(ctx, doc.Uid, root.BlockNumber, markdownBlock("root edited"))
	testutil.NoErr(t, err)
	echo := child
	echo.Content = markdownBlock("child").Content
	ts := child.Record.Timestamp()
	echo.Timestamp = &ts
	forged := markdownBlock("grandchild edited")
	forged.ParentBlockNumber = &root.BlockNumber // Actual parent is the child.
	deletion := echo
	deletion.Status = model.DeletedBlock
	revisionsBefore := len(f.store.blocks[doc.Uid])
	for _, attempt := range []struct {
		name   string
		stored model.Block
		input  model.Block
	}{
		{"identical echo", child, echo},
		{"omitted provenance", child, markdownBlock("child edited")},
		{"forged provenance", grandchild, forged},
		{"deletion", child, deletion},
	} {
		_, err := ctrl.UpdateBlock(ctx, doc.Uid, attempt.stored.BlockNumber, attempt.input)
		requireForbiddenEdit(t, attempt.name, err, doc.Uid, attempt.stored.BlockNumber, parentOf(t, attempt.stored))
	}
	if got := len(f.store.blocks[doc.Uid]); got != revisionsBefore {
		t.Fatalf("rejected updates appended revisions: got %d, want %d", got, revisionsBefore)
	}

	// A trusted host revision still succeeds and preserves provenance on
	// the new revision, visible through revision history.
	reviseTx, err := ctrl.BeginHostTx(ctx, doc.Uid)
	testutil.NoErr(t, err)
	defer reviseTx.Rollback()
	editedRecord := content.NewKeyedItem(f.markdownType, "md:child", at(0), core.Markdown{Text: "child edited"}, nil)
	_, err = ctrl.AppendGeneratedRevisionTx(ctx, reviseTx, doc.Uid, child.BlockNumber, editedRecord, "host")
	testutil.NoErr(t, err)
	testutil.NoErr(t, reviseTx.Commit())
	history, err := ctrl.ListBlockHistory(ctx, doc.Uid, child.BlockNumber)
	testutil.NoErr(t, err)
	if len(history) != 2 {
		t.Fatalf("expected 2 child revisions, got %d", len(history))
	}
	for _, rev := range history {
		if parentOf(t, rev) != root.BlockNumber {
			t.Fatalf("revision %d lost provenance: %d", rev.RevisionNumber, parentOf(t, rev))
		}
	}

	// Deleting the root atomically appends deletion revisions for the whole
	// tree, preserving content and parent relationships.
	deleteTx, err := ctrl.BeginHostTx(ctx, doc.Uid)
	testutil.NoErr(t, err)
	deleted, err := ctrl.DeleteBlockTreeTx(ctx, deleteTx, doc.Uid, root.BlockNumber, "host")
	testutil.NoErr(t, err)
	testutil.NoErr(t, deleteTx.Commit())
	if len(deleted) != 3 {
		t.Fatalf("expected 3 deletion revisions, got %d", len(deleted))
	}
	for _, rev := range deleted {
		if rev.Status != model.DeletedBlock {
			t.Fatalf("deletion revision %d has status %q", rev.BlockNumber, rev.Status)
		}
		switch rev.BlockNumber {
		case child.BlockNumber:
			if parentOf(t, rev) != root.BlockNumber {
				t.Fatalf("deletion revision lost provenance: %d", parentOf(t, rev))
			}
		case grandchild.BlockNumber:
			if parentOf(t, rev) != child.BlockNumber {
				t.Fatalf("deletion revision lost provenance: %d", parentOf(t, rev))
			}
		}
	}

	// Content is preserved on deletion revisions and readable through the
	// API paths.
	deletedChild, err := ctrl.GetBlock(ctx, doc.Uid, child.BlockNumber, 0)
	testutil.NoErr(t, err)
	if deletedChild.Status != model.DeletedBlock {
		t.Fatalf("child not deleted: %q", deletedChild.Status)
	}
	view, err := recordContentView(deletedChild)
	testutil.NoErr(t, err)
	if view != "child edited" {
		t.Fatalf("deletion revision content not preserved: %q", view)
	}

	// Restoring the root restores only the root; descendants stay deleted.
	restoreTx, err := ctrl.BeginHostTx(ctx, doc.Uid)
	testutil.NoErr(t, err)
	restored, err := ctrl.RestoreBlockTx(ctx, restoreTx, doc.Uid, root.BlockNumber, "host")
	testutil.NoErr(t, err)
	testutil.NoErr(t, restoreTx.Commit())
	if restored.Status != model.PublishedBlock {
		t.Fatalf("restored root status: %q", restored.Status)
	}
	for _, number := range []model.BlockNumber{child.BlockNumber, grandchild.BlockNumber} {
		blk, err := ctrl.GetBlock(ctx, doc.Uid, number, 0)
		testutil.NoErr(t, err)
		if blk.Status != model.DeletedBlock {
			t.Fatalf("block %d resurrected with the parent: %q", number, blk.Status)
		}
	}

	// Reviving a child requires a live parent: the grandchild cannot be
	// restored while its parent stays deleted.
	reviveTx, err := ctrl.BeginHostTx(ctx, doc.Uid)
	testutil.NoErr(t, err)
	_, err = ctrl.RestoreBlockTx(ctx, reviveTx, doc.Uid, grandchild.BlockNumber, "host")
	if err == nil || !controller.IsInvalidInput(err) {
		t.Fatalf("expected invalid input restoring beneath a deleted parent, got: %v", err)
	}
	reviveTx.Rollback()

	// Public restoration is forbidden too; only the host may restore the
	// child beneath the now-live root, leaving the grandchild deleted.
	revisionsBefore = len(f.store.blocks[doc.Uid])
	_, err = ctrl.UpdateBlock(ctx, doc.Uid, child.BlockNumber, echo)
	requireForbiddenEdit(t, "restoration", err, doc.Uid, child.BlockNumber, root.BlockNumber)
	if got := len(f.store.blocks[doc.Uid]); got != revisionsBefore {
		t.Fatalf("rejected restoration appended revisions: got %d, want %d", got, revisionsBefore)
	}
	childRestoreTx, err := ctrl.BeginHostTx(ctx, doc.Uid)
	testutil.NoErr(t, err)
	defer childRestoreTx.Rollback()
	restoredChild, err := ctrl.RestoreBlockTx(ctx, childRestoreTx, doc.Uid, child.BlockNumber, "host")
	testutil.NoErr(t, err)
	testutil.NoErr(t, childRestoreTx.Commit())
	if restoredChild.Status != model.PublishedBlock || parentOf(t, restoredChild) != root.BlockNumber {
		t.Fatalf("unexpected restored child: %+v", restoredChild)
	}
	latestGrandchild, err := ctrl.GetBlock(ctx, doc.Uid, grandchild.BlockNumber, 0)
	testutil.NoErr(t, err)
	if latestGrandchild.Status != model.DeletedBlock {
		t.Fatalf("grandchild resurrected with the parent: %q", latestGrandchild.Status)
	}
}

// TestProvenanceRejection covers the public/internal write boundaries and
// ancestry validation, including rollback of rejected operations.
func TestProvenanceRejection(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	ctrl := f.ctrl
	doc, err := ctrl.CreateDocument(ctx, model.Document{Title: "incident"})
	testutil.NoErr(t, err)
	root, err := ctrl.AddBlock(ctx, doc.Uid, markdownBlock("root"))
	testutil.NoErr(t, err)
	blocks, err := ctrl.ListBlocks(ctx, doc.Uid)
	testutil.NoErr(t, err)
	blocksBefore := len(blocks)

	// Public creation rejects any supplied provenance, including through
	// initial document blocks and explicit zero.
	withParent := markdownBlock("nope")
	withParent.ParentBlockNumber = &root.BlockNumber
	if _, err := ctrl.AddBlock(ctx, doc.Uid, withParent); err == nil || !controller.IsInvalidInput(err) {
		t.Fatalf("expected invalid input for public provenance assignment, got: %v", err)
	}
	zeroParent := markdownBlock("nope")
	zero := model.BlockNumber(0)
	zeroParent.ParentBlockNumber = &zero
	if _, err := ctrl.AddBlock(ctx, doc.Uid, zeroParent); err == nil || !controller.IsInvalidInput(err) {
		t.Fatalf("expected invalid input for zero parent, got: %v", err)
	}
	initial := withParent
	if _, err := ctrl.CreateDocument(ctx, model.Document{Title: "x", Blocks: []model.Block{initial}}); err == nil || !controller.IsInvalidInput(err) {
		t.Fatalf("expected invalid input for initial-block provenance, got: %v", err)
	}

	// Public updates cannot change or assign provenance.
	changed := markdownBlock("edited")
	wrong := root.BlockNumber + 100
	changed.ParentBlockNumber = &wrong
	if _, err := ctrl.UpdateBlock(ctx, doc.Uid, root.BlockNumber, changed); err == nil || !controller.IsInvalidInput(err) {
		t.Fatalf("expected invalid input for provenance change, got: %v", err)
	}
	if _, err := ctrl.UpdateBlock(ctx, doc.Uid, root.BlockNumber, withParent); err == nil || !controller.IsInvalidInput(err) {
		t.Fatalf("expected invalid input for provenance assignment on update, got: %v", err)
	}

	// Invalid ancestry is rejected: missing parent and a non-positive
	// parent number.
	tx, err := ctrl.BeginHostTx(ctx, doc.Uid)
	testutil.NoErr(t, err)
	orphanRecord := content.NewKeyedItem(f.markdownType, "md:orphan", at(0), core.Markdown{Text: "orphan"}, nil)
	if _, err := ctrl.CreateChildBlockTx(ctx, tx, doc.Uid, model.BlockNumber(999), orphanRecord, "host"); err == nil || !controller.IsInvalidInput(err) {
		t.Fatalf("expected invalid input for missing parent, got: %v", err)
	}
	zeroRecord := content.NewKeyedItem(f.markdownType, "md:zero", at(0), core.Markdown{Text: "zero"}, nil)
	if _, err := ctrl.CreateChildBlockTx(ctx, tx, doc.Uid, 0, zeroRecord, "host"); err == nil || !controller.IsInvalidInput(err) {
		t.Fatalf("expected invalid input for zero parent, got: %v", err)
	}
	tx.Rollback()

	// Rejected operations committed nothing.
	blocks, err = ctrl.ListBlocks(ctx, doc.Uid)
	testutil.NoErr(t, err)
	if len(blocks) != blocksBefore {
		t.Fatalf("rejected operations changed the document: %d blocks", len(blocks))
	}

	// A child cannot be created beneath a deleted parent; the failing
	// transaction is rolled back without changes.
	childTx, err := ctrl.BeginHostTx(ctx, doc.Uid)
	testutil.NoErr(t, err)
	defer childTx.Rollback()
	childRecord := content.NewKeyedItem(f.markdownType, "md:child", at(0), core.Markdown{Text: "child"}, nil)
	child, err := ctrl.CreateChildBlockTx(ctx, childTx, doc.Uid, root.BlockNumber, childRecord, "host")
	testutil.NoErr(t, err)
	testutil.NoErr(t, childTx.Commit())

	deleteTx, err := ctrl.BeginHostTx(ctx, doc.Uid)
	testutil.NoErr(t, err)
	defer deleteTx.Rollback()
	_, err = ctrl.DeleteBlockTreeTx(ctx, deleteTx, doc.Uid, root.BlockNumber, "host")
	testutil.NoErr(t, err)
	testutil.NoErr(t, deleteTx.Commit())
	failTx, err := ctrl.BeginHostTx(ctx, doc.Uid)
	testutil.NoErr(t, err)
	lateRecord := content.NewKeyedItem(f.markdownType, "md:late", at(0), core.Markdown{Text: "late"}, nil)
	if _, err := ctrl.CreateChildBlockTx(ctx, failTx, doc.Uid, root.BlockNumber, lateRecord, "host"); err == nil || !controller.IsInvalidInput(err) {
		t.Fatalf("expected invalid input for child beneath deleted parent, got: %v", err)
	}
	failTx.Rollback()
	latest, err := ctrl.GetBlock(ctx, doc.Uid, child.BlockNumber, 0)
	testutil.NoErr(t, err)
	if latest.Status != model.DeletedBlock {
		t.Fatalf("child not deleted by cascade: %q", latest.Status)
	}
	// No live blocks remain; history still holds the two blocks with one
	// creation and one deletion revision each. The rejected host
	// transaction added nothing.
	blocks, err = ctrl.ListBlocks(ctx, doc.Uid)
	testutil.NoErr(t, err)
	if len(blocks) != 0 {
		t.Fatalf("expected no live blocks after deletion, got %d", len(blocks))
	}
	if got := len(f.store.blocks[doc.Uid]); got != 4 {
		t.Fatalf("expected 4 stored revisions, got %d", got)
	}
}

func markdownBlock(text string) model.Block {
	return model.Block{
		Type:    core.MarkdownTypeName,
		Content: []byte(`{"text":"` + text + `"}`),
	}
}

func parentOf(t *testing.T, blk model.Block) model.BlockNumber {
	t.Helper()
	if blk.ParentBlockNumber == nil {
		t.Fatalf("block %d: expected a parent, got a root", blk.BlockNumber)
	}
	return *blk.ParentBlockNumber
}

func recordContentView(blk model.Block) (string, error) {
	view, err := content.ItemView[core.Markdown](blk.Record)
	if err != nil {
		return "", err
	}
	return view.ContentValue.Text, nil
}

// requireForbiddenEdit fails the test unless err is a forbidden-edit
// rejection carrying the expected document, block, and immediate-parent
// identity, and is not classified as invalid input.
func requireForbiddenEdit(t *testing.T, label string, err error, documentUID model.DocumentUID, blockNumber, parentBlockNumber model.BlockNumber) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: expected a forbidden-edit rejection, got success", label)
	}
	if !controller.IsForbiddenEdit(err) {
		t.Fatalf("%s: not a forbidden-edit error: %v", label, err)
	}
	if controller.IsInvalidInput(err) {
		t.Fatalf("%s: forbidden edit misclassified as invalid input: %v", label, err)
	}
	var forbidden *controller.ForbiddenEditError
	if !errors.As(err, &forbidden) {
		t.Fatalf("%s: error does not unwrap to ForbiddenEditError: %v", label, err)
	}
	if forbidden.DocumentUID != documentUID || forbidden.BlockNumber != blockNumber || forbidden.ParentBlockNumber != parentBlockNumber {
		t.Fatalf("%s: forbidden edit carries %q block %d of parent %d, want %q block %d of parent %d",
			label, forbidden.DocumentUID, forbidden.BlockNumber, forbidden.ParentBlockNumber,
			documentUID, blockNumber, parentBlockNumber)
	}
}
