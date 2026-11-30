package controller

// Annotation mutations: atomic, targeted changes of host-owned annotations
// on the latest live records, including generated blocks.
//
// Each operation runs in one document-locked transaction: load the latest
// state, check the expected stored segment, build the candidate record,
// validate it strictly (content.ValidateAnnotationMutation plus logical-ID
// action consistency across live blocks), and persist annotation-only
// changes in place (shouldCreateRevision/applyRecordWrite). Content, keys,
// membership, and revision numbers are preserved. Failures are
// *AnnotationError values and leave the document unchanged.
//
// Single-segment operations address one envelope (block, optionally a
// collection member) and leave other segments sharing the logical ID
// untouched. RemoveLogicalAnnotation deliberately removes every current
// segment of an ID from all live blocks (e.g. whole-block copies made by
// collection splits). Coordinated multi-segment saves are
// ApplyAnnotationPatch (annotation_patch.go).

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

// AnnotationDestination addresses the envelope carrying an annotation
// segment: the latest record of a block, or one of its collection members.
type AnnotationDestination struct {
	BlockNumber model.BlockNumber
	// MemberKey selects a collection member envelope; empty selects the
	// record envelope (whole-block annotations for collections).
	MemberKey string
}

// CreateAnnotation adds one segment, with a caller-supplied logical ID and
// a path relative to the destination envelope. Further segments of an
// existing ID are allowed if they share its action across live blocks. An
// exact duplicate of a stored segment conflicts. The segment must be
// active against current content. It returns the refreshed document,
// captured within the mutation transaction.
func (c *Controller) CreateAnnotation(ctx context.Context, documentUID model.DocumentUID, dest AnnotationDestination, annotation content.Annotation) (model.Document, error) {
	return c.changeAnnotationSegment(ctx, documentUID, dest, segmentChange{replacement: &annotation})
}

// EditAnnotation replaces the stored segment equal to expected at the
// destination with replacement, keeping the logical ID and destination; the
// action, path, and range may change. Other segments sharing the ID are
// untouched, so an action change conflicting with them is rejected. A
// missing or changed expected segment conflicts. An exact no-op edit
// succeeds without a write, even for an inactive segment.
func (c *Controller) EditAnnotation(ctx context.Context, documentUID model.DocumentUID, dest AnnotationDestination, expected, replacement content.Annotation) (model.Document, error) {
	if expected.ID != replacement.ID {
		return model.Document{}, &AnnotationError{
			Reason: AnnotationInvalid, DocumentUID: documentUID, BlockNumber: dest.BlockNumber,
			MemberKey: dest.MemberKey, AnnotationID: expected.ID,
			Err: invalidInput("annotation ID %q cannot be changed to %q", expected.ID, replacement.ID),
		}
	}
	return c.changeAnnotationSegment(ctx, documentUID, dest, segmentChange{expected: &expected, replacement: &replacement})
}

// RemoveAnnotation removes the stored segment equal to expected at the
// destination; other segments sharing its ID are untouched. A missing or
// changed segment conflicts. Inactive segments may be removed.
func (c *Controller) RemoveAnnotation(ctx context.Context, documentUID model.DocumentUID, dest AnnotationDestination, expected content.Annotation) (model.Document, error) {
	return c.changeAnnotationSegment(ctx, documentUID, dest, segmentChange{expected: &expected})
}

// RemoveLogicalAnnotation removes every current segment with the logical
// ID from all live blocks, acting on current state without an expected set.
// An absent ID is a successful no-op.
func (c *Controller) RemoveLogicalAnnotation(ctx context.Context, documentUID model.DocumentUID, id string) (model.Document, error) {
	reject := func(reason AnnotationReason, number model.BlockNumber, err error) error {
		return &AnnotationError{Reason: reason, DocumentUID: documentUID, BlockNumber: number, AnnotationID: id, Err: err}
	}
	if !content.ValidIdentityKey(id) {
		return model.Document{}, reject(AnnotationInvalid, 0, invalidInput("annotation id must match %s", content.IdentityKeyPattern))
	}
	tx, err := c.beginAnnotationTx(ctx, documentUID, id)
	if err != nil {
		return model.Document{}, err
	}
	defer tx.Rollback()

	blocks, err := c.liveAnnotationBlocks(ctx, tx, documentUID)
	if err != nil {
		return model.Document{}, err
	}
	type write struct {
		latest    model.Block
		candidate content.Record
	}
	var writes []write
	for _, blk := range blocks {
		candidate, changed, err := withoutLogicalAnnotation(blk.Record, id)
		if err != nil {
			return model.Document{}, err
		}
		if !changed {
			continue
		}
		if err := c.validateAnnotationCandidate(candidate, nil); err != nil {
			return model.Document{}, rejectAnnotation(err, func(reason AnnotationReason, err error) error {
				return reject(reason, blk.BlockNumber, err)
			})
		}
		writes = append(writes, write{latest: blk, candidate: candidate})
	}
	for _, w := range writes {
		if err := persistAnnotations(ctx, tx, documentUID, w.latest, w.candidate); err != nil {
			return model.Document{}, err
		}
	}
	return c.commitAnnotationTx(ctx, tx, documentUID)
}

// segmentChange is one single-segment mutation: expected is the stored
// segment to match (nil for creation), replacement the resulting segment
// (nil for removal).
type segmentChange struct {
	expected    *content.Annotation
	replacement *content.Annotation
}

func (s segmentChange) id() string {
	if s.expected != nil {
		return s.expected.ID
	}
	return s.replacement.ID
}

// changeAnnotationSegment applies one single-segment mutation at dest.
func (c *Controller) changeAnnotationSegment(ctx context.Context, documentUID model.DocumentUID, dest AnnotationDestination, change segmentChange) (model.Document, error) {
	reject := func(reason AnnotationReason, err error) error {
		return &AnnotationError{
			Reason: reason, DocumentUID: documentUID, BlockNumber: dest.BlockNumber,
			MemberKey: dest.MemberKey, AnnotationID: change.id(), Err: err,
		}
	}
	tx, err := c.beginAnnotationTx(ctx, documentUID, change.id())
	if err != nil {
		return model.Document{}, err
	}
	defer tx.Rollback()

	latest, err := tx.Blocks().Get(ctx, documentUID, dest.BlockNumber, 0)
	if err != nil {
		if IsNotFound(err) {
			return model.Document{}, reject(AnnotationBlockNotFound, fmt.Errorf("block %d: %w", dest.BlockNumber, err))
		}
		return model.Document{}, fmt.Errorf("get block %d: %w", dest.BlockNumber, err)
	}
	if latest.Status == model.DeletedBlock {
		return model.Document{}, reject(AnnotationDeletedBlock, fmt.Errorf("block %d is deleted", dest.BlockNumber))
	}
	if err := c.deserializeRecord(&latest); err != nil {
		return model.Document{}, err
	}

	stored, err := destinationAnnotations(latest.Record, dest.MemberKey)
	if err != nil {
		if errors.Is(err, errMemberNotFound) && change.expected == nil {
			return model.Document{}, reject(AnnotationMemberNotFound, err)
		}
		if errors.Is(err, errMemberNotFound) {
			return model.Document{}, reject(AnnotationMismatch, fmt.Errorf("expected annotation %q: %w", change.id(), err))
		}
		return model.Document{}, reject(AnnotationInvalid, err)
	}
	updated := slices.Clone(stored)
	if change.expected != nil {
		index := indexAnnotation(stored, *change.expected)
		if index < 0 {
			return model.Document{}, reject(AnnotationMismatch, fmt.Errorf("expected annotation %q is not stored at block %d%s", change.id(), dest.BlockNumber, describeMember(dest.MemberKey)))
		}
		if change.replacement != nil && reflect.DeepEqual(*change.expected, *change.replacement) {
			// An exact no-op edit, which may leave an inactive segment unchanged.
			return c.commitAnnotationTx(ctx, tx, documentUID)
		}
		updated = slices.Delete(updated, index, index+1)
		if change.replacement != nil {
			updated = slices.Insert(updated, index, *change.replacement)
		}
	} else {
		updated = append(updated, *change.replacement)
	}
	if change.replacement != nil && indexAnnotation(stored, *change.replacement) >= 0 {
		return model.Document{}, reject(AnnotationDuplicate, fmt.Errorf("annotation %q is already stored at block %d%s", change.id(), dest.BlockNumber, describeMember(dest.MemberKey)))
	}

	candidate, err := withDestinationAnnotations(latest.Record, dest.MemberKey, updated)
	if err != nil {
		return model.Document{}, err
	}
	var introduced []content.IntroducedAnnotation
	if change.replacement != nil {
		introduced = append(introduced, content.IntroducedAnnotation{MemberKey: dest.MemberKey, Annotation: *change.replacement})
	}
	if err := c.validateAnnotationCandidate(candidate, introduced); err != nil {
		return model.Document{}, rejectAnnotation(err, reject)
	}
	if change.replacement != nil {
		if err := c.checkLogicalAction(ctx, tx, documentUID, dest.BlockNumber, *change.replacement); err != nil {
			return model.Document{}, rejectAnnotation(err, reject)
		}
	}
	if err := persistAnnotations(ctx, tx, documentUID, latest, candidate); err != nil {
		return model.Document{}, err
	}
	return c.commitAnnotationTx(ctx, tx, documentUID)
}

// beginAnnotationTx starts the document-locked mutation transaction.
func (c *Controller) beginAnnotationTx(ctx context.Context, documentUID model.DocumentUID, id string) (store.Tx, error) {
	tx, err := c.BeginHostTx(ctx, documentUID)
	if err != nil {
		if IsNotFound(err) {
			return nil, &AnnotationError{Reason: AnnotationDocumentNotFound, DocumentUID: documentUID, AnnotationID: id, Err: err}
		}
		return nil, err
	}
	return tx, nil
}

// commitAnnotationTx captures the refreshed document within the transaction
// and commits.
func (c *Controller) commitAnnotationTx(ctx context.Context, tx store.Tx, documentUID model.DocumentUID) (model.Document, error) {
	doc, err := c.loadDocumentTx(ctx, tx, documentUID)
	if err != nil {
		return model.Document{}, err
	}
	if err := tx.Commit(); err != nil {
		return model.Document{}, fmt.Errorf("commit tx: %w", err)
	}
	return doc, nil
}

// validateAnnotationCandidate validates the record and strictly validates
// its annotations, requiring every introduced segment to be active.
func (c *Controller) validateAnnotationCandidate(candidate content.Record, introduced []content.IntroducedAnnotation) error {
	if err := c.registry.ValidateRecord(candidate); err != nil {
		return err
	}
	return content.ValidateAnnotationMutation(candidate, introduced)
}

// checkLogicalAction rejects a segment whose action differs from any
// segment (active or not) of the same logical ID on other live blocks;
// the addressed block's candidate is checked by content validation.
func (c *Controller) checkLogicalAction(ctx context.Context, tx store.Tx, documentUID model.DocumentUID, addressed model.BlockNumber, annotation content.Annotation) error {
	blocks, err := c.liveAnnotationBlocks(ctx, tx, documentUID)
	if err != nil {
		return err
	}
	for _, blk := range blocks {
		if blk.BlockNumber == addressed {
			continue
		}
		for _, envelope := range annotationEnvelopes(blk.Record) {
			for _, other := range envelope.Annotations() {
				if other.ID == annotation.ID && other.Action != annotation.Action {
					return invalidInput("%w: annotation %q has action %q on block %d, not %q",
						content.ErrConflictingAnnotations, annotation.ID, other.Action, blk.BlockNumber, annotation.Action)
				}
			}
		}
	}
	return nil
}

// liveAnnotationBlocks returns the latest revision of every live block with
// records deserialized.
func (c *Controller) liveAnnotationBlocks(ctx context.Context, tx store.Tx, documentUID model.DocumentUID) ([]model.Block, error) {
	blocks, err := tx.Blocks().ListLatest(ctx, documentUID)
	if err != nil {
		return nil, fmt.Errorf("list latest blocks: %w", err)
	}
	for i := range blocks {
		if err := c.deserializeRecord(&blocks[i]); err != nil {
			return nil, err
		}
	}
	return blocks, nil
}

// persistAnnotations writes an annotation-only change of latest; revision
// decisions keep it in place without a new content revision.
func persistAnnotations(ctx context.Context, tx store.Tx, documentUID model.DocumentUID, latest model.Block, candidate content.Record) error {
	newRevision, err := shouldCreateRevision(latest, candidate, latest.Status)
	if err != nil {
		return err
	}
	_, err = applyRecordWrite(ctx, tx, documentUID, latest, candidate, latest.Status, latest.AuthorID, newRevision)
	return err
}

var errMemberNotFound = errors.New("member not found")

// destinationAnnotations returns the annotations stored on the addressed
// envelope of record.
func destinationAnnotations(record content.Record, memberKey string) ([]content.Annotation, error) {
	if memberKey == "" {
		return record.Annotations(), nil
	}
	collection, ok := record.(content.GroupableRecord)
	if !ok {
		return nil, invalidInput("member key %q: %s blocks have no members", memberKey, record.ContentType().Name())
	}
	for _, member := range collection.KeyedItems() {
		if member.Key() == memberKey {
			return member.Annotations(), nil
		}
	}
	return nil, fmt.Errorf("%w: %q", errMemberNotFound, memberKey)
}

// withDestinationAnnotations returns record with the addressed envelope
// carrying annotations; other envelopes are unchanged.
func withDestinationAnnotations(record content.Record, memberKey string, annotations []content.Annotation) (content.Record, error) {
	if memberKey == "" {
		return withAnnotations(record, annotations, memberAnnotations(record, "", nil))
	}
	return withAnnotations(record, record.Annotations(), memberAnnotations(record, memberKey, annotations))
}

// withoutLogicalAnnotation returns record without the segments of id on any
// envelope, reporting whether any were removed.
func withoutLogicalAnnotation(record content.Record, id string) (content.Record, bool, error) {
	changed := false
	wihoutAnnotions := func(annotations []content.Annotation) []content.Annotation {
		kept := slices.DeleteFunc(slices.Clone(annotations), func(a content.Annotation) bool { return a.ID == id })
		if len(kept) != len(annotations) {
			changed = true
		}
		return kept
	}
	members := map[string][]content.Annotation{}
	for _, member := range memberRecords(record) {
		members[member.Key()] = wihoutAnnotions(member.Annotations())
	}
	envelope := wihoutAnnotions(record.Annotations())
	if !changed {
		return record, false, nil
	}
	updated, err := withAnnotations(record, envelope, func(key string) []content.Annotation { return members[key] })
	return updated, true, err
}

// memberAnnotations supplies the current member annotations of record by
// key, replacing those of memberKey (if any) with annotations.
func memberAnnotations(record content.Record, memberKey string, annotations []content.Annotation) func(string) []content.Annotation {
	current := map[string][]content.Annotation{}
	for _, member := range memberRecords(record) {
		current[member.Key()] = member.Annotations()
	}
	return func(key string) []content.Annotation {
		if memberKey != "" && key == memberKey {
			return annotations
		}
		return current[key]
	}
}

// annotationEnvelopes returns the envelopes of record carrying annotations:
// the record itself and its collection members.
func annotationEnvelopes(record content.Record) []content.Record {
	envelopes := []content.Record{record}
	for _, member := range memberRecords(record) {
		envelopes = append(envelopes, member)
	}
	return envelopes
}

func indexAnnotation(annotations []content.Annotation, annotation content.Annotation) int {
	return slices.IndexFunc(annotations, func(a content.Annotation) bool { return reflect.DeepEqual(a, annotation) })
}

func describeMember(key string) string {
	if key == "" {
		return ""
	}
	return fmt.Sprintf(" member %q", key)
}

// ---------------------------------------------------------------------------
// Structured failures
// ---------------------------------------------------------------------------

// AnnotationReason is a stable, machine-readable annotation mutation
// rejection reason. Transports map it to their status codes.
type AnnotationReason string

const (
	// AnnotationInvalid marks malformed input or an invalid candidate
	// record (annotation form, range bounds, UTF-8 boundaries, whole-source
	// promotion, member keys on non-collection blocks).
	AnnotationInvalid AnnotationReason = "INVALID_ANNOTATION"
	// AnnotationIneligibleTarget marks an introduced segment targeting a
	// source that is not annotatable in the current content.
	AnnotationIneligibleTarget AnnotationReason = "INELIGIBLE_ANNOTATION_TARGET"
	// AnnotationConflicting marks a candidate conflicting with other
	// annotations: overlaps, enclosing opposite actions, duplicate whole
	// targets, or logical-ID action mismatches across live blocks.
	AnnotationConflicting AnnotationReason = "CONFLICTING_ANNOTATIONS"
	// AnnotationMismatch marks an expected segment that no longer matches
	// (changed or disappeared).
	AnnotationMismatch AnnotationReason = "ANNOTATION_MISMATCH"
	// AnnotationStaleSource marks a range whose fingerprint does not match
	// the current source string.
	AnnotationStaleSource AnnotationReason = "STALE_ANNOTATION_SOURCE"
	// AnnotationDuplicate marks a segment exactly duplicating a stored one.
	AnnotationDuplicate        AnnotationReason = "DUPLICATE_ANNOTATION"
	AnnotationDocumentNotFound AnnotationReason = "DOCUMENT_NOT_FOUND"
	AnnotationBlockNotFound    AnnotationReason = "BLOCK_NOT_FOUND"
	// AnnotationMemberNotFound marks a creation addressing a member key
	// absent from the block.
	AnnotationMemberNotFound AnnotationReason = "MEMBER_NOT_FOUND"
	AnnotationDeletedBlock   AnnotationReason = "DELETED_BLOCK"
	// AnnotationSourcesUnavailable marks a failure to derive the source
	// contract the candidate is validated against.
	AnnotationSourcesUnavailable AnnotationReason = "ANNOTATION_SOURCES_UNAVAILABLE"
)

// AnnotationError is a structured, transport-neutral annotation mutation
// rejection. A wrapped *content.ValidationError (if any) carries the stage,
// location, and details.
type AnnotationError struct {
	Reason      AnnotationReason
	DocumentUID model.DocumentUID
	// BlockNumber is the addressed block, or the block whose candidate
	// failed during logical removal; zero when not applicable.
	BlockNumber  model.BlockNumber
	MemberKey    string
	AnnotationID string
	// Field is the request field the failure refers to (e.g.
	// "additions.2.annotation"), rooting transport field violations; empty
	// for single-segment operations, whose submitted segment is
	// "annotation".
	Field string
	Err   error
}

func (e *AnnotationError) Error() string {
	msg := fmt.Sprintf("annotation %q of document %q", e.AnnotationID, e.DocumentUID)
	if e.BlockNumber > 0 {
		msg += fmt.Sprintf(" at block %d%s", e.BlockNumber, describeMember(e.MemberKey))
	}
	msg += ": " + string(e.Reason)
	if e.Err != nil {
		msg += ": " + e.Err.Error()
	}
	return msg
}

func (e *AnnotationError) Unwrap() error { return e.Err }

// Validation returns the wrapped validation error, if any.
func (e *AnnotationError) Validation() *content.ValidationError {
	var validation *content.ValidationError
	if errors.As(e.Err, &validation) {
		return validation
	}
	return nil
}

// rejectAnnotation classifies a candidate validation failure through
// reject. Unexpected failures are returned unchanged (internal errors).
func rejectAnnotation(err error, reject func(AnnotationReason, error) error) error {
	if !IsInvalidInput(err) {
		return err
	}
	return reject(classifyAnnotationError(err), err)
}

// classifyAnnotationError maps a candidate validation failure to its reason.
func classifyAnnotationError(err error) AnnotationReason {
	switch {
	case errors.Is(err, content.ErrAnnotationSources):
		return AnnotationSourcesUnavailable
	case errors.Is(err, content.ErrStaleAnnotationSource):
		return AnnotationStaleSource
	case errors.Is(err, content.ErrIneligibleAnnotationTarget):
		return AnnotationIneligibleTarget
	case errors.Is(err, content.ErrConflictingAnnotations):
		return AnnotationConflicting
	default:
		return AnnotationInvalid
	}
}
