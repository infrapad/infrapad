package content

// Annotations are host-owned shared document state, stored in record
// envelopes, never inside extension-owned content. Collection envelopes carry
// whole-block annotations; member envelopes carry member/source annotations;
// standalone envelopes carry both. Several stored segments may share a
// logical ID, including across members, and validate independently.

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"unicode/utf8"
)

// AnnotationAction is the effect of an annotation. Highlighting and hiding
// are mutually exclusive on the same content.
type AnnotationAction string

const (
	ActionHighlight AnnotationAction = "highlight"
	ActionHide      AnnotationAction = "hide"
)

// Annotation is one stored annotation segment of an envelope.
type Annotation struct {
	// ID is the logical annotation ID (IdentityKeyPattern), shared by all
	// segments of one annotation.
	ID string `json:"id"`
	// Action is highlight or hide; segments sharing an ID share the action.
	Action AnnotationAction `json:"action"`
	// Path is relative to the carrying envelope: empty for the whole
	// block/member, otherwise below its inner content ("/content/...").
	Path string `json:"path,omitempty"`
	// Range restricts the target to part of the source string at Path.
	// Without it the whole source (including nested values) is targeted.
	Range *TextRange `json:"range,omitempty"`
}

// TextRange is a half-open UTF-8 byte range [Start, End) into the canonical
// source Markdown string, with a fingerprint of the complete targeted
// string (SourceFingerprint). A changed string makes the range outdated;
// ranges are never relocated.
type TextRange struct {
	Start       int    `json:"start"`
	End         int    `json:"end"`
	Fingerprint string `json:"fingerprint"`
}

// annotationState is a temporary evaluation of one stored segment against
// current content, used by ValidateAnnotations. Its record-rooted path lets
// validation compare segments from different carrying envelopes for overlap
// and whole-block/member/source containment; stored paths stay envelope-relative.
//
// Inactive segments do not participate in overlap or nesting checks; content
// writes prune them (PruneAnnotations), while validation of other candidates
// tolerates them. Shared-ID action consistency is checked even for inactive
// segments. This derived state is neither persisted nor a mutation or public
// read API.
type annotationState struct {
	annotation Annotation
	path       SourcePath
	// active means the target currently applies: whole blocks always do;
	// other targets must be eligible sources that still resolve; ranges
	// additionally require one string with an unchanged fingerprint and
	// valid UTF-8 byte bounds.
	active bool
	// stale marks an inactive range on an eligible source that resolves to
	// one string whose fingerprint differs from the stored one.
	stale bool
}

// Annotation validation failures are annotation-stage *ValidationError
// values. Hosts classify them with errors.Is against these causes; other
// annotation-stage failures are malformed annotations or ranges.
var (
	// ErrConflictingAnnotations marks candidate states rejected by the
	// action-consistency, duplicate-target, enclosing-action, or overlap
	// rules.
	ErrConflictingAnnotations = errors.New("conflicting annotations")
	// ErrIneligibleAnnotationTarget marks an introduced segment whose
	// target is not an eligible, resolvable source of the current content
	// (see ValidateAnnotationMutation).
	ErrIneligibleAnnotationTarget = errors.New("ineligible annotation target")
	// ErrStaleAnnotationSource marks an introduced range whose fingerprint
	// does not match its current, otherwise eligible source string.
	ErrStaleAnnotationSource = errors.New("stale annotation source")
	// ErrAnnotationSources marks a failure to derive the record's source
	// contract (presentation or source markup failures); validation fails
	// closed instead of falling back to unchecked targets.
	ErrAnnotationSources = errors.New("derive annotation sources")
)

var fingerprintRE = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// SourceFingerprint returns the fingerprint of a complete source string, as
// stored in TextRange.Fingerprint.
func SourceFingerprint(source string) string {
	sum := sha256.Sum256([]byte(source))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// ValidateAnnotations validates the annotations stored on record and its
// members without normalizing them. It checks annotation form and ranges,
// evaluates targets against the record's source contract (see checkTargets),
// then rejects:
//   - segments sharing a logical ID with different actions;
//   - duplicate active whole targets of the same block, member, or source;
//   - an active enclosing whole target with the opposite action of a nested
//     target (an opposite text action must clear the enclosing annotation);
//   - overlapping active ranges on the same source, regardless of ID/action.
//
// Retained outdated or ineligible annotations are permitted (inactive); content
// writes remove them with PruneAnnotations instead, and strict validation of
// introduced segments is ValidateAnnotationMutation. Failures
// are annotation-stage *ValidationError values; conflicts wrap
// ErrConflictingAnnotations and source-contract failures ErrAnnotationSources.
func ValidateAnnotations(record Record) error {
	states, err := checkTargets(record)
	if err != nil {
		return err
	}
	return checkStateConflicts(record, states)
}

// IntroducedAnnotation is a segment added or changed by an annotation
// mutation, stored on the envelope identified by MemberKey: "" for the
// record envelope, otherwise the collection member with that key.
type IntroducedAnnotation struct {
	MemberKey  string
	Annotation Annotation
}

// IntroducedAnnotationError attributes a strict-validation failure to the
// introduced segment at Index of the ValidateAnnotationMutation argument.
// Err is the annotation-stage *ValidationError.
type IntroducedAnnotationError struct {
	Index int
	Err   error
}

func (e *IntroducedAnnotationError) Error() string { return e.Err.Error() }
func (e *IntroducedAnnotationError) Unwrap() error { return e.Err }

// ValidateAnnotationMutation is the strict validation of a candidate record
// produced by targeted annotation mutations. It applies every
// ValidateAnnotations rule to the candidate's final state, deriving the
// source contract at most once, and additionally requires every introduced
// segment (none for pure removals) to be stored on the candidate and active
// against current content.
//
// An inactive introduced segment fails with ErrStaleAnnotationSource when
// it is a range on an eligible source that resolves to one string with a
// different fingerprint, and with ErrIneligibleAnnotationTarget otherwise
// (unmapped, atomic-restricted, unresolvable, ambiguous, or non-string
// targets); such failures are wrapped in *IntroducedAnnotationError.
// Unchanged retained inactive segments remain permitted.
func ValidateAnnotationMutation(record Record, introduced []IntroducedAnnotation) error {
	states, err := checkTargets(record)
	if err != nil {
		return err
	}
	for n, segment := range introduced {
		if err := checkIntroducedAnnotation(record, states, segment); err != nil {
			return &IntroducedAnnotationError{Index: n, Err: err}
		}
	}
	return checkStateConflicts(record, states)
}

// checkIntroducedAnnotation requires the introduced segment to be stored on
// the candidate (among its evaluated states) and active.
func checkIntroducedAnnotation(record Record, states []annotationState, introduced IntroducedAnnotation) error {
	var envelopePath SourcePath
	if introduced.MemberKey != "" {
		envelopePath = MemberPath(introduced.MemberKey)
	}
	annotation := introduced.Annotation
	localPath, err := ParseSourcePath(annotation.Path)
	if err != nil {
		return annotationError(record, envelopePath, "%w", err)
	}
	path := envelopePath.Append(localPath...)
	var state annotationState
	found := false
	for _, candidate := range states {
		if candidate.path.String() == path.String() && sameAnnotation(candidate.annotation, annotation) {
			state, found = candidate, true
			break
		}
	}
	switch {
	case !found:
		return annotationError(record, path, "annotation %q is not stored on the candidate", annotation.ID)
	case state.stale:
		return annotationError(record, path, "%w: the range fingerprint of annotation %q does not match the current source %q", ErrStaleAnnotationSource, annotation.ID, path)
	case !state.active:
		return annotationError(record, path, "%w: annotation %q does not target an annotatable source of the current content", ErrIneligibleAnnotationTarget, annotation.ID)
	}
	return nil
}

// sameAnnotation reports whether two stored segments are identical: the
// same ID, action, envelope-relative path, and range (including its
// fingerprint).
func sameAnnotation(a, b Annotation) bool {
	if a.ID != b.ID || a.Action != b.Action || a.Path != b.Path || (a.Range == nil) != (b.Range == nil) {
		return false
	}
	return a.Range == nil || *a.Range == *b.Range
}

// checkStateConflicts applies the candidate-state rules of
// ValidateAnnotations to evaluated segments.
func checkStateConflicts(record Record, states []annotationState) error {
	actions := map[string]AnnotationAction{}
	for _, state := range states {
		a := state.annotation
		if action, seen := actions[a.ID]; seen && action != a.Action {
			return annotationError(record, state.path, "%w: segments of annotation %q have different actions", ErrConflictingAnnotations, a.ID)
		}
		actions[a.ID] = a.Action
	}
	for i, a := range states {
		if !a.active {
			continue
		}
		for j, b := range states {
			if i == j || !b.active {
				continue
			}
			if err := checkAnnotationPairConflicts(a, b, i < j); err != nil {
				return annotationError(record, b.path, "%w: %w", ErrConflictingAnnotations, err)
			}
		}
	}
	return nil
}

// PruneAnnotations prepares the inherited annotations of a content-write
// candidate (a direct update, Markdown edit, or generated record): it applies
// every ValidateAnnotations rule to record, deriving the source contract at
// most once, then returns record without the segments that no longer apply
// to its content (see evaluateAnnotation): changed, ambiguous, or non-string
// range sources, and targets that disappeared or are no longer eligible.
// Applicable segments are retained unchanged and in order; shared-ID
// segments are evaluated independently. Ranges are never relocated.
//
// pruned reports whether any segment was removed; record itself is returned
// otherwise. Hosts must not overwrite the stored previous record with a
// pruned candidate (append a revision instead), so removed segments remain
// with their evidence in history. Malformed annotations, source-contract
// failures, and conflicts are errors, as for ValidateAnnotations; they never
// cause segments to be discarded.
func PruneAnnotations(record Record) (result Record, pruned bool, err error) {
	states, err := checkTargets(record)
	if err != nil {
		return nil, false, err
	}
	if err := checkStateConflicts(record, states); err != nil {
		return nil, false, err
	}
	for _, state := range states {
		pruned = pruned || !state.active
	}
	if !pruned {
		return record, false, nil
	}
	// states follow forEachAnnotation order: the record envelope, then
	// each member envelope.
	applicable := func(annotations []Annotation) []Annotation {
		var kept []Annotation
		for _, annotation := range annotations {
			if states[0].active {
				kept = append(kept, annotation)
			}
			states = states[1:]
		}
		return kept
	}
	envelope := applicable(record.Annotations())
	collection, ok := record.(GroupableRecord)
	if !ok {
		result, err := withEnvelopeAnnotations(record, envelope)
		return result, true, err
	}
	groupable, ok := record.ContentType().(GroupableContentType)
	if !ok {
		return nil, false, fmt.Errorf("%s: collection record of a non-groupable type", typeName(record.ContentType()))
	}
	var items []KeyedRecord
	for _, member := range collection.KeyedItems() {
		kept, err := withEnvelopeAnnotations(member, applicable(member.Annotations()))
		if err != nil {
			return nil, false, err
		}
		items = append(items, kept.(KeyedRecord))
	}
	result, err = groupable.NewCollection(items, envelope)
	if err != nil {
		return nil, false, err
	}
	return result, true, nil
}

// withEnvelopeAnnotations returns the individual record with the given
// annotations, preserving its type association, key, timestamp, and inner
// value.
func withEnvelopeAnnotations(record Record, annotations []Annotation) (Record, error) {
	item, ok := record.(ItemRecord)
	if !ok {
		return nil, fmt.Errorf("cannot replace the annotations of %T", record)
	}
	if keyed, ok := record.(KeyedRecord); ok {
		return NewKeyedItem(record.ContentType(), keyed.Key(), record.Timestamp(), item.Content(), annotations), nil
	}
	return NewItem(record.ContentType(), record.Timestamp(), item.Content(), annotations), nil
}

// checkTargets evaluates every annotation segment stored on record and its
// members against current content and the record's source contract. Stored
// annotations are read directly from each carrying envelope. The source
// contract is derived at most once, and only when a segment targets anything
// other than the whole block.
func checkTargets(record Record) ([]annotationState, error) {
	if err := checkShape(record); err != nil {
		return nil, err
	}
	var sources *sourceContract
	var states []annotationState
	err := forEachAnnotation(record, func(path SourcePath, annotation Annotation) error {
		if sources == nil && len(path) > 0 {
			var err error
			sources, err = extractSourceContract(record)
			if err != nil {
				return annotationError(record, path, "%w", err)
			}
		}
		state, err := evaluateAnnotation(record, sources, annotation, path)
		if err != nil {
			return annotationError(record, state.path, "%w", err)
		}
		states = append(states, state)
		return nil
	})
	return states, err
}

// forEachAnnotation calls fn for every annotation segment stored on record and
// its members, with the segment's record-rooted target path. It assumes the
// annotations are well-formed (checkShape).
func forEachAnnotation(record Record, fn func(path SourcePath, annotation Annotation) error) error {
	visit := func(envelope Record, envelopePath SourcePath) error {
		for _, annotation := range envelope.Annotations() {
			localPath, _ := ParseSourcePath(annotation.Path)
			if err := fn(envelopePath.Append(localPath...), annotation); err != nil {
				return err
			}
		}
		return nil
	}
	if err := visit(record, nil); err != nil {
		return err
	}
	if collection, ok := record.(GroupableRecord); ok {
		for _, member := range collection.KeyedItems() {
			if err := visit(member, MemberPath(member.Key())); err != nil {
				return err
			}
		}
	}
	return nil
}

// evaluateAnnotation determines whether a stored annotation segment applies to
// the current content. Whole-block targets are always active and never consult
// the source contract. Other targets (whole member, source, or object, and
// ranges) are active only when eligible (see [sourceContract.eligible]) and
// resolvable. Ranges are additionally inactive when their source is ambiguous,
// non-string, or changed, and are never relocated. If an eligible range's
// fingerprint matches but it is not a valid partial UTF-8 byte range,
// evaluateAnnotation returns an error.
//
// It assumes [checkShape] has validated the annotation's form through
// [checkAnnotations].
func evaluateAnnotation(record Record, sources *sourceContract, annotation Annotation, path SourcePath) (annotationState, error) {
	state := annotationState{annotation: annotation, path: path}
	if len(path) == 0 {
		state.active = true
		return state, nil
	}
	r := annotation.Range
	if !sources.eligible(path, r != nil) {
		return state, nil
	}
	values, err := ResolveSourceValues(record, path)
	if err != nil {
		return state, err
	}
	if len(values) == 0 {
		return state, nil
	}
	if r == nil {
		state.active = true
		return state, nil
	}
	if len(values) != 1 {
		return state, nil
	}
	source, ok := values[0].(string)
	if !ok {
		return state, nil
	}
	if SourceFingerprint(source) != r.Fingerprint {
		state.stale = true
		return state, nil
	}
	if r.End > len(source) {
		return state, fmt.Errorf("range [%d, %d) exceeds the source length %d", r.Start, r.End, len(source))
	}
	if !utf8.RuneStart(source[r.Start]) || (r.End < len(source) && !utf8.RuneStart(source[r.End])) {
		return state, fmt.Errorf("range [%d, %d) does not lie on UTF-8 character boundaries", r.Start, r.End)
	}
	if r.Start == 0 && r.End == len(source) {
		return state, fmt.Errorf("a range covering the entire source must be a whole-source target")
	}
	state.active = true
	return state, nil
}

// sourceContract is the set of annotatable sources of one candidate record,
// extracted from its Presenter output by extractSourceContract. It is the
// single backend declaration of source eligibility, shared with source-aware
// rendering; there is no separate allowlist. It is scoped to one validation
// and never cached across records.
type sourceContract struct {
	// paths contains the exposed record-rooted paths and their source properties.
	paths map[string]SourceSpan
}

// eligible reports whether a non-block target at the record-rooted path is
// exposed by the source contract:
//   - the exact path must be mapped; mapping a parent does not expose its
//     descendants, and a whole member requires its outer member mapping;
//   - an atomic source permits only its whole unit: no ranges on it and no
//     targets below it, even if a descendant is separately mapped.
func (s *sourceContract) eligible(path SourcePath, partial bool) bool {
	for n := 1; n < len(path); n++ {
		if s.paths[path[:n].String()].Atomic {
			return false
		}
	}
	source, mapped := s.paths[path.String()]
	return mapped && !(source.Atomic && partial)
}

// extractSourceContract generates the presentation and collects source mappings
// from card Markdown and field values. Without a Presenter, or without mappings,
// no source is eligible. Presentation or marker failures and contradictory
// atomic declarations of one path fail closed rather than falling back to
// resolvable content paths.
func extractSourceContract(record Record) (*sourceContract, error) {
	sc := &sourceContract{paths: make(map[string]SourceSpan)}
	presenter, ok := record.ContentType().(Presenter)
	if !ok {
		return sc, nil
	}
	presentation, err := presenter.Present(record)
	if err != nil {
		return nil, fmt.Errorf("%w: presentation failed: %w", ErrAnnotationSources, err)
	}
	for _, card := range presentation.Cards {
		texts := []string{card.Markdown}
		for _, field := range card.Fields {
			texts = append(texts, field.Value)
		}
		for _, text := range texts {
			spans, _, err := ParseSourceMarkup(text)
			if err == nil {
				err = collectSourceMappings(sc, spans)
			}
			if err != nil {
				return nil, fmt.Errorf("%w: %w", ErrAnnotationSources, err)
			}
		}
	}
	return sc, nil
}

func collectSourceMappings(sc *sourceContract, spans []SourceSpan) error {
	for _, span := range spans {
		if _, err := ParseSourcePath(span.Path); err != nil {
			return err
		}
		if source, seen := sc.paths[span.Path]; seen && source.Atomic != span.Atomic {
			return fmt.Errorf("source %q has contradictory atomic declarations", span.Path)
		}
		sc.paths[span.Path] = span
		if err := collectSourceMappings(sc, span.Children); err != nil {
			return err
		}
	}
	return nil
}

// checkAnnotations validates an envelope's annotations independently of content.
// Collection envelopes carry whole-block annotations only.
func checkAnnotations(ct ContentType, annotations []Annotation, collectionEnvelope bool) error {
	for n, annotation := range annotations {
		if err := checkAnnotation(annotation, collectionEnvelope); err != nil {
			return &ValidationError{ContentType: typeName(ct), Stage: StageAnnotation, Err: fmt.Errorf("annotation %d (id %q): %w", n, annotation.ID, err)}
		}
	}
	return nil
}

func checkAnnotation(annotation Annotation, collectionEnvelope bool) error {
	if !ValidIdentityKey(annotation.ID) {
		return fmt.Errorf("id must match %s", IdentityKeyPattern)
	}
	if annotation.Action != ActionHighlight && annotation.Action != ActionHide {
		return fmt.Errorf("unknown action %q", annotation.Action)
	}
	path, err := ParseSourcePath(annotation.Path)
	if err != nil {
		return err
	}
	if err := checkEnvelopePath(path); err != nil {
		return fmt.Errorf("path %q: %w", annotation.Path, err)
	}
	if collectionEnvelope && (len(path) > 0 || annotation.Range != nil) {
		return fmt.Errorf("collection envelopes carry whole-block annotations only")
	}
	if r := annotation.Range; r != nil {
		if len(path) == 0 {
			return fmt.Errorf("a range requires a source path")
		}
		if r.Start < 0 || r.End <= r.Start {
			return fmt.Errorf("invalid range [%d, %d)", r.Start, r.End)
		}
		if !fingerprintRE.MatchString(r.Fingerprint) {
			return fmt.Errorf("invalid fingerprint %q", r.Fingerprint)
		}
	}
	return nil
}

// checkAnnotationPairConflicts reports conflicts between two active annotation
// segments. It rejects:
//   - whole-target annotations on the same block, member, or source, regardless
//     of their actions or logical IDs;
//   - a whole-target annotation a enclosing b with the opposite action;
//   - overlapping text ranges on the same source, regardless of their actions
//     or logical IDs.
//
// Same-action nesting is allowed. The caller must pass only active segments
// and check both orderings (a, b) and (b, a) to detect enclosure in either
// direction. first enables the symmetric duplicate-target and range-overlap
// checks for only one ordering. Shared-ID action consistency is checked
// separately by [ValidateAnnotations].
func checkAnnotationPairConflicts(a, b annotationState, first bool) error {
	ap, bp := a.path, b.path
	aa, ba := a.annotation, b.annotation
	samePath := ap.String() == bp.String()
	switch {
	case aa.Range == nil && ba.Range == nil && samePath:
		if first {
			return fmt.Errorf("annotations %q and %q target the same %s", aa.ID, ba.ID, describeAnnotationTarget(bp))
		}
	case aa.Range == nil && bp.HasPrefix(ap):
		if aa.Action != ba.Action {
			return fmt.Errorf("annotation %q (%s) conflicts with enclosing annotation %q (%s)", ba.ID, ba.Action, aa.ID, aa.Action)
		}
	case aa.Range != nil && ba.Range != nil && samePath:
		if first && aa.Range.Start < ba.Range.End && ba.Range.Start < aa.Range.End {
			return fmt.Errorf("ranges of annotations %q and %q overlap on %s", aa.ID, ba.ID, describeAnnotationTarget(bp))
		}
	}
	return nil
}

func describeAnnotationTarget(path SourcePath) string {
	switch {
	case len(path) == 0:
		return "block"
	case len(path) == 2 && path[0] == FieldSegment(itemsField) && path[1].Key != "":
		return fmt.Sprintf("member %q", path[1].Key)
	default:
		return fmt.Sprintf("source %q", path)
	}
}

func annotationError(record Record, path SourcePath, format string, args ...any) error {
	err := &ValidationError{ContentType: typeName(record.ContentType()), Stage: StageAnnotation, Err: fmt.Errorf(format, args...)}
	if collection, ok := record.(GroupableRecord); ok && len(path) >= 2 {
		for n, member := range collection.KeyedItems() {
			if member.Key() == path[1].Key {
				err.Location = Location{atMember(n, member.Key())}
			}
		}
	}
	return err
}
