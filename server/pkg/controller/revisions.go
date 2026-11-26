package controller

// Record persistence: changed records either create a revision or replace
// the latest revision in place. No-ops are handled before persistence.
//
// Content writes (direct updates through storeRecord, Markdown edits, and
// reconciliation revisions) share prepareRecordWrite: after their
// path-specific no-op checks, it prunes inherited annotations that no longer
// apply and decides the revision before any writes. Plans then persist
// through applyRecordWrite. Explicit annotation mutations keep their own
// in-place persistence (persistAnnotations). All paths run after validation
// and ownership checks inside the document-locked transaction.

import (
	"context"
	"fmt"

	"github.com/infrapad/infrapad/server/pkg/content"
	"github.com/infrapad/infrapad/server/pkg/model"
	"github.com/infrapad/infrapad/server/pkg/store"
)

// storeRecord persists record over latest. For policy-enabled types,
// unchanged records (including their annotations) with no status change
// return latest without a write or policy call. Types without a policy
// retain their path-specific no-op behavior. Callers carry annotations
// forward and validate the record and identity first; the written record
// is prepared by prepareRecordWrite.
func storeRecord(ctx context.Context, tx store.Tx, documentUID model.DocumentUID, latest model.Block, record content.Record, status model.BlockStatus, author model.AuthorID) (model.Block, error) {
	if _, ok := latest.Record.ContentType().(content.RevisionPolicy); ok &&
		status == latest.Status && latest.Status != model.DeletedBlock &&
		sameRecord(latest.Record, record) {
		return latest, nil
	}
	write, ok, err := prepareRecordWrite(latest, record, status)
	if err != nil {
		return model.Block{}, err
	}
	if !ok {
		return latest, nil
	}
	return applyRecordWrite(ctx, tx, documentUID, latest, write.record, status, author, write.newRevision)
}

// recordWrite is a prepared content write over an existing block: the
// record to persist and whether it appends a revision or replaces the
// latest revision in place.
type recordWrite struct {
	record      content.Record
	newRevision bool
}

// prepareRecordWrite is the shared content-save preparation of a candidate
// replacing latest with status. candidate carries the inherited
// annotations, has passed record validation, and was not excluded by the
// caller's path-specific no-op check. It validates the annotations and
// removes those that no longer apply to the new content
// (content.PruneAnnotations). Any pruning forces a new revision, overriding
// in-place policies, so the previous snapshot keeps its evidence and
// annotations; otherwise shouldCreateRevision decides. ok is false when
// pruning leaves the stored record unchanged (annotations carried from other
// blocks during regrouping), so nothing is written. Annotation errors are
// annotation-stage *content.ValidationError values. It performs no writes.
func prepareRecordWrite(latest model.Block, candidate content.Record, status model.BlockStatus) (write recordWrite, ok bool, err error) {
	record, pruned, err := content.PruneAnnotations(candidate)
	if err != nil {
		return recordWrite{}, false, fmt.Errorf("block %d: %w", latest.BlockNumber, err)
	}
	lifecycle := status != latest.Status || latest.Status == model.DeletedBlock
	if pruned && !lifecycle && sameRecord(latest.Record, record) {
		return recordWrite{}, false, nil
	}
	newRevision := pruned
	if !newRevision {
		if newRevision, err = shouldCreateRevision(latest, record, status); err != nil {
			return recordWrite{}, false, err
		}
	}
	return recordWrite{record: record, newRevision: newRevision}, true, nil
}

// shouldCreateRevision reports whether a validated record change creates
// a new revision instead of replacing the latest revision in place.
// Callers exclude no-ops first; content writes force revisions for pruned
// annotations beforehand (prepareRecordWrite). Host-owned status/lifecycle
// and structural changes always create revisions, while annotation-only
// changes never do. Other inner-content changes are delegated to the
// content type's policy. It performs no writes.
func shouldCreateRevision(latest model.Block, record content.Record, status model.BlockStatus) (bool, error) {
	if status != latest.Status || latest.Status == model.DeletedBlock {
		return true, nil
	}
	if content.EqualRecords(latest.Record, record) && !equalAnnotations(latest.Record, record) {
		return false, nil
	}
	policy, ok := latest.Record.ContentType().(content.RevisionPolicy)
	if !ok {
		return true, nil
	}
	if !content.EqualRecordStructure(latest.Record, record) {
		return true, nil
	}
	newRevision, err := policy.ShouldCreateRevision(latest.Record, record)
	if err != nil {
		return false, fmt.Errorf("block %d: %s revision policy: %w", latest.BlockNumber, latest.Type, err)
	}
	return newRevision, nil
}

// applyRecordWrite persists a changed record over latest and returns the
// resulting block (record set). If newRevision is true, it appends a
// revision with status and author, preserving type and parent. Otherwise
// it replaces the latest revision in place, preserving all revision
// metadata. It performs no validation or no-op checks.
func applyRecordWrite(ctx context.Context, tx store.Tx, documentUID model.DocumentUID, latest model.Block, record content.Record, status model.BlockStatus, author model.AuthorID, newRevision bool) (model.Block, error) {
	blk := latest
	blk.Record = record
	if err := serializeRecord(&blk); err != nil {
		return model.Block{}, err
	}
	var persisted model.Block
	var err error
	if newRevision {
		persisted, err = appendRevision(ctx, tx, documentUID, blk, status, author)
	} else {
		persisted, err = tx.Blocks().ReplaceLatest(ctx, documentUID, latest.BlockNumber, latest.RevisionNumber, blk.SerializedRecord)
		if err != nil {
			return model.Block{}, fmt.Errorf("replace latest revision of block %d: %w", latest.BlockNumber, err)
		}
	}
	if err != nil {
		return model.Block{}, err
	}
	persisted.Record = record
	return persisted, nil
}
