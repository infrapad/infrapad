package controller

// Coordinated annotation patches: one atomic, document-scoped save of exact
// expected removals plus targeted additions, spanning collection members,
// blocks, and logical IDs (e.g. trimming highlights while adding one
// multi-block hide annotation). An edit is a removal plus an addition.
//
// The patch runs in one document-locked transaction like the single-segment
// operations: load the latest live state, match every expected removal
// exactly, construct each affected block's final candidate, strictly
// validate the final candidates (every addition must be active), enforce
// same-action logical IDs across the resulting live document, and persist
// annotation-only changes in place. Only the final state is validated, not
// intermediate remove/add states. Unrelated annotations stay untouched; the
// backend never splits, trims, or clears conflicting annotations. Any
// failure leaves the document unchanged.

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"

	"github.com/infrapad/infrapad/server/pkg/content"
	"github.com/infrapad/infrapad/server/pkg/model"
	"github.com/infrapad/infrapad/server/pkg/store"
)

// AnnotationPatch is a coordinated set of annotation changes of one
// document.
type AnnotationPatch struct {
	Removals  []AnnotationRemoval
	Additions []AnnotationAddition
}

// AnnotationRemoval removes the stored segment equal to Expected at
// Destination. Other segments sharing its logical ID are untouched.
type AnnotationRemoval struct {
	Destination AnnotationDestination
	Expected    content.Annotation
}

// AnnotationAddition adds Annotation, with a caller-supplied logical ID and
// a path relative to the Destination envelope.
type AnnotationAddition struct {
	Destination AnnotationDestination
	Annotation  content.Annotation
}

// ApplyAnnotationPatch atomically applies the patch's removals and
// additions to the latest live records and returns the refreshed document,
// captured within the mutation transaction.
//
// Each removal must match a distinct stored segment exactly; a changed or
// missing segment conflicts. An addition exactly duplicating a stored,
// unremoved segment conflicts; duplicates within the patch are invalid.
// Every addition must be active against current content, and the resulting
// candidates must satisfy the shared annotation rules. Every logical ID
// gaining a segment must have one action across the resulting live
// document. A patch without changes is a successful no-op.
func (c *Controller) ApplyAnnotationPatch(ctx context.Context, documentUID model.DocumentUID, patch AnnotationPatch) (model.Document, error) {
	tx, err := c.beginAnnotationTx(ctx, documentUID, "")
	if err != nil {
		return model.Document{}, err
	}
	defer tx.Rollback()

	blocks, err := c.liveAnnotationBlocks(ctx, tx, documentUID)
	if err != nil {
		return model.Document{}, err
	}
	state := newAnnotationPatchState(documentUID, blocks)

	for n, removal := range patch.Removals {
		if err := state.remove(ctx, tx, n, removal); err != nil {
			return model.Document{}, err
		}
	}
	for n, addition := range patch.Additions {
		if err := state.add(ctx, tx, n, addition); err != nil {
			return model.Document{}, err
		}
	}

	changed, err := c.buildPatchCandidates(state)
	if err != nil {
		return model.Document{}, err
	}
	if err := state.checkLogicalActions(patch.Additions); err != nil {
		return model.Document{}, err
	}
	for _, blk := range changed {
		if err := persistAnnotations(ctx, tx, documentUID, blk.latest, blk.candidate); err != nil {
			return model.Document{}, err
		}
	}
	return c.commitAnnotationTx(ctx, tx, documentUID)
}

// buildPatchCandidates constructs and strictly validates the final
// candidate of every block whose annotations the patch changes, returning
// them in block order.
func (c *Controller) buildPatchCandidates(state *annotationPatchState) ([]*patchedBlock, error) {
	var changed []*patchedBlock
	for _, number := range state.order {
		blk := state.affected[number]
		if !blk.changed() {
			continue
		}
		candidate, err := withAnnotations(blk.latest.Record, blk.envelopes[""], func(key string) []content.Annotation {
			return blk.envelopes[key]
		})
		if err != nil {
			return nil, err
		}
		var introduced []content.IntroducedAnnotation
		for _, addition := range blk.additions {
			introduced = append(introduced, content.IntroducedAnnotation{
				MemberKey: addition.addition.Destination.MemberKey, Annotation: addition.addition.Annotation,
			})
		}
		if err := c.validateAnnotationCandidate(candidate, introduced); err != nil {
			return nil, rejectAnnotation(err, func(reason AnnotationReason, err error) error {
				failure := &AnnotationError{
					Reason: reason, DocumentUID: state.documentUID, BlockNumber: number, Field: "additions", Err: err,
				}
				var attributed *content.IntroducedAnnotationError
				if errors.As(err, &attributed) {
					addition := blk.additions[attributed.Index]
					failure.MemberKey = addition.addition.Destination.MemberKey
					failure.AnnotationID = addition.addition.Annotation.ID
					failure.Field = fmt.Sprintf("additions.%d.annotation", addition.index)
				}
				return failure
			})
		}
		blk.candidate = candidate
		changed = append(changed, blk)
	}
	return changed, nil
}

// annotationPatchState tracks the working annotations of the blocks a patch
// addresses, on top of the document's latest live blocks.
type annotationPatchState struct {
	documentUID model.DocumentUID
	live        []model.Block
	byNumber    map[model.BlockNumber]int
	// affected holds the addressed live blocks, in order of first use.
	affected map[model.BlockNumber]*patchedBlock
	order    []model.BlockNumber
}

// patchedBlock is one addressed live block with its working annotations.
type patchedBlock struct {
	latest model.Block
	// envelopes maps member keys ("" for the record envelope) to the
	// working annotations of the addressed block's envelopes.
	envelopes map[string][]content.Annotation
	original  map[string][]content.Annotation
	additions []indexedAddition
	candidate content.Record
}

type indexedAddition struct {
	index    int
	addition AnnotationAddition
}

func (b *patchedBlock) changed() bool {
	for key, annotations := range b.envelopes {
		if !equalAnnotationList(annotations, b.original[key]) {
			return true
		}
	}
	return false
}

func newAnnotationPatchState(documentUID model.DocumentUID, live []model.Block) *annotationPatchState {
	byNumber := make(map[model.BlockNumber]int, len(live))
	for n, blk := range live {
		byNumber[blk.BlockNumber] = n
	}
	return &annotationPatchState{
		documentUID: documentUID,
		live:        live,
		byNumber:    byNumber,
		affected:    map[model.BlockNumber]*patchedBlock{},
	}
}

// remove applies the removal at index n, matching a distinct stored
// segment exactly.
func (s *annotationPatchState) remove(ctx context.Context, tx store.Tx, n int, removal AnnotationRemoval) error {
	dest := removal.Destination
	reject := s.rejecter(dest, removal.Expected.ID, fmt.Sprintf("removals.%d.expected", n))
	blk, err := s.block(ctx, tx, dest.BlockNumber, reject)
	if err != nil {
		return err
	}
	annotations, err := blk.envelope(dest.MemberKey)
	if err != nil {
		if errors.Is(err, errMemberNotFound) {
			return reject(AnnotationMismatch, fmt.Errorf("expected annotation %q: %w", removal.Expected.ID, err))
		}
		return reject(AnnotationInvalid, err)
	}
	index := indexAnnotation(annotations, removal.Expected)
	if index < 0 {
		return reject(AnnotationMismatch, fmt.Errorf("expected annotation %q is not stored at block %d%s", removal.Expected.ID, dest.BlockNumber, describeMember(dest.MemberKey)))
	}
	blk.envelopes[dest.MemberKey] = slices.Delete(slices.Clone(annotations), index, index+1)
	return nil
}

// add applies the addition at index n.
func (s *annotationPatchState) add(ctx context.Context, tx store.Tx, n int, addition AnnotationAddition) error {
	dest := addition.Destination
	reject := s.rejecter(dest, addition.Annotation.ID, fmt.Sprintf("additions.%d.annotation", n))
	blk, err := s.block(ctx, tx, dest.BlockNumber, reject)
	if err != nil {
		return err
	}
	annotations, err := blk.envelope(dest.MemberKey)
	if err != nil {
		if errors.Is(err, errMemberNotFound) {
			return reject(AnnotationMemberNotFound, err)
		}
		return reject(AnnotationInvalid, err)
	}
	if indexAnnotation(annotations, addition.Annotation) >= 0 {
		for _, previous := range blk.additions {
			if previous.addition.Destination == dest && reflect.DeepEqual(previous.addition.Annotation, addition.Annotation) {
				return reject(AnnotationInvalid, invalidInput("annotation %q duplicates addition %d", addition.Annotation.ID, previous.index))
			}
		}
		return reject(AnnotationDuplicate, fmt.Errorf("annotation %q is already stored at block %d%s", addition.Annotation.ID, dest.BlockNumber, describeMember(dest.MemberKey)))
	}
	blk.envelopes[dest.MemberKey] = append(slices.Clone(annotations), addition.Annotation)
	blk.additions = append(blk.additions, indexedAddition{index: n, addition: addition})
	return nil
}

// block returns the addressed live block, classifying missing and deleted
// blocks.
func (s *annotationPatchState) block(ctx context.Context, tx store.Tx, number model.BlockNumber, reject func(AnnotationReason, error) error) (*patchedBlock, error) {
	if blk, ok := s.affected[number]; ok {
		return blk, nil
	}
	n, live := s.byNumber[number]
	if !live {
		// Distinguish deleted from missing blocks.
		stored, err := tx.Blocks().Get(ctx, s.documentUID, number, 0)
		switch {
		case err == nil && stored.Status == model.DeletedBlock:
			return nil, reject(AnnotationDeletedBlock, fmt.Errorf("block %d is deleted", number))
		case err == nil:
			// Unexpected: a stored block that is neither live nor deleted.
			return nil, fmt.Errorf("block %d is not live (status %q)", number, stored.Status)
		case IsNotFound(err):
			return nil, reject(AnnotationBlockNotFound, fmt.Errorf("block %d: %w", number, err))
		default:
			return nil, fmt.Errorf("get block %d: %w", number, err)
		}
	}
	latest := s.live[n]
	blk := &patchedBlock{
		latest:    latest,
		envelopes: map[string][]content.Annotation{"": latest.Record.Annotations()},
		original:  map[string][]content.Annotation{"": latest.Record.Annotations()},
	}
	for _, member := range memberRecords(latest.Record) {
		blk.envelopes[member.Key()] = member.Annotations()
		blk.original[member.Key()] = member.Annotations()
	}
	s.affected[number] = blk
	s.order = append(s.order, number)
	return blk, nil
}

// envelope returns the working annotations of the addressed envelope.
func (b *patchedBlock) envelope(memberKey string) ([]content.Annotation, error) {
	if memberKey == "" {
		return b.envelopes[""], nil
	}
	if _, ok := b.latest.Record.(content.GroupableRecord); !ok {
		return nil, invalidInput("member key %q: %s blocks have no members", memberKey, b.latest.Record.ContentType().Name())
	}
	annotations, ok := b.envelopes[memberKey]
	if !ok {
		return nil, fmt.Errorf("%w: %q", errMemberNotFound, memberKey)
	}
	return annotations, nil
}

// checkLogicalActions rejects an addition whose action differs from any
// segment (active or not) of the same logical ID in the resulting live
// document, accounting for every change of the patch.
func (s *annotationPatchState) checkLogicalActions(additions []AnnotationAddition) error {
	type location struct {
		block  model.BlockNumber
		action content.AnnotationAction
	}
	actions := map[string][]location{}
	for _, live := range s.live {
		envelopes := map[string][]content.Annotation{"": live.Record.Annotations()}
		for _, member := range memberRecords(live.Record) {
			envelopes[member.Key()] = member.Annotations()
		}
		if blk, ok := s.affected[live.BlockNumber]; ok {
			envelopes = blk.envelopes
		}
		for _, annotations := range envelopes {
			for _, annotation := range annotations {
				actions[annotation.ID] = append(actions[annotation.ID], location{live.BlockNumber, annotation.Action})
			}
		}
	}
	for n, addition := range additions {
		annotation := addition.Annotation
		for _, other := range actions[annotation.ID] {
			if other.action != annotation.Action {
				reject := s.rejecter(addition.Destination, annotation.ID, fmt.Sprintf("additions.%d.annotation", n))
				return reject(AnnotationConflicting, invalidInput("%w: annotation %q has action %q on block %d, not %q",
					content.ErrConflictingAnnotations, annotation.ID, other.action, other.block, annotation.Action))
			}
		}
	}
	return nil
}

// rejecter builds structured failures attributed to one patch item.
func (s *annotationPatchState) rejecter(dest AnnotationDestination, id, field string) func(AnnotationReason, error) error {
	return func(reason AnnotationReason, err error) error {
		return &AnnotationError{
			Reason: reason, DocumentUID: s.documentUID, BlockNumber: dest.BlockNumber,
			MemberKey: dest.MemberKey, AnnotationID: id, Field: field, Err: err,
		}
	}
}
