package content

// Annotations are host-owned shared document state, stored in record
// envelopes, never inside extension-owned content. Collection envelopes carry
// whole-block annotations; member envelopes carry member/source annotations;
// standalone envelopes carry both. Several stored segments may share a
// logical ID, including across members, and validate independently.

import (
	"crypto/sha256"
	"encoding/hex"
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
// Inactive segments remain stored but do not participate in overlap or nesting
// checks. Shared-ID action consistency is checked even for inactive segments.
// This derived state is neither persisted nor a mutation or public read API.
type annotationState struct {
	annotation Annotation
	path       SourcePath
	// active means the target currently applies: whole blocks/members always
	// do; whole sources must still resolve; ranges additionally require one
	// string with an unchanged fingerprint and valid UTF-8 byte bounds.
	active bool
}

var fingerprintRE = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// SourceFingerprint returns the fingerprint of a complete source string, as
// stored in TextRange.Fingerprint.
func SourceFingerprint(source string) string {
	sum := sha256.Sum256([]byte(source))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// ValidateAnnotations validates the annotations stored on record and its
// members without normalizing them. It checks annotation form and ranges,
// then rejects:
//   - segments sharing a logical ID with different actions;
//   - duplicate active whole targets of the same block, member, or source;
//   - an active enclosing whole target with the opposite action of a nested
//     target (an opposite text action must clear the enclosing annotation);
//   - overlapping active ranges on the same source, regardless of ID/action.
//
// Retained outdated annotations are permitted (inactive). Input validation
// for new annotations belongs to the future mutation API. Failures are
// annotation-stage *ValidationError values.
func ValidateAnnotations(record Record) error {
	states, err := annotationStates(record)
	if err != nil {
		return err
	}
	actions := map[string]AnnotationAction{}
	for _, state := range states {
		a := state.annotation
		if action, seen := actions[a.ID]; seen && action != a.Action {
			return annotationError(record, state.path, "segments of annotation %q have different actions", a.ID)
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
				return annotationError(record, b.path, "%w", err)
			}
		}
	}
	return nil
}

// annotationStates reads annotations directly from each carrying envelope.
func annotationStates(record Record) ([]annotationState, error) {
	if err := checkShape(record); err != nil {
		return nil, err
	}
	var states []annotationState
	appendEnvelope := func(envelope Record, path SourcePath) error {
		for _, annotation := range envelope.Annotations() {
			state, err := evaluateAnnotation(record, path, annotation)
			if err != nil {
				return annotationError(record, path, "%w", err)
			}
			states = append(states, state)
		}
		return nil
	}
	if err := appendEnvelope(record, nil); err != nil {
		return nil, err
	}
	if collection, ok := record.(GroupableRecord); ok {
		for _, member := range collection.KeyedItems() {
			if err := appendEnvelope(member, MemberPath(member.Key())); err != nil {
				return nil, err
			}
		}
	}
	return states, nil
}

// evaluateAnnotation determines whether a stored annotation segment applies to
// the current content. Whole-block and whole-member targets are always active;
// whole-source targets are active while their paths resolve. Ranges are inactive
// when their source is missing, ambiguous, non-string, or changed, and are never
// relocated. If the fingerprint matches but the range is not a valid partial
// UTF-8 byte range, evaluateAnnotation returns an error.
//
// It assumes [checkShape] has validated the annotation's form through
// [checkAnnotations].
func evaluateAnnotation(record Record, envelopePath SourcePath, annotation Annotation) (annotationState, error) {
	localPath, _ := ParseSourcePath(annotation.Path)
	path := envelopePath.Append(localPath...)
	state := annotationState{annotation: annotation, path: path}
	if len(localPath) == 0 {
		state.active = true
		return state, nil
	}
	values, err := ResolveSourceValues(record, path)
	if err != nil {
		return state, err
	}
	if len(values) == 0 {
		return state, nil
	}
	r := annotation.Range
	if r == nil {
		state.active = true
		return state, nil
	}
	if len(values) != 1 {
		return state, nil
	}
	source, ok := values[0].(string)
	if !ok || SourceFingerprint(source) != r.Fingerprint {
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
