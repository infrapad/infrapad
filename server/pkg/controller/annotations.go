package controller

// Annotation lifecycle: stored curation is authoritative across content
// writes. Direct updates preserve annotations through WithContent; Markdown
// callbacks must preserve them as host metadata. Reconciliation carries them
// from pre-update live state, ignoring annotations returned by expanders.
// Explicit annotation mutations are separate operations
// (annotation_mutations.go).
//
// Completed candidates are prepared before persistence by the shared
// content-save preparation (prepareRecordWrite in revisions.go): annotations
// are validated and those that no longer apply are pruned
// (content.PruneAnnotations), so the current revision carries only applicable
// annotations. Pruning forces a new revision, keeping the removed segments
// with their evidence on the previous one; annotation-only changes stay in
// place.
//
// Reconciliation (reconciliation.go) carries member annotations by
// (immediate parent, content type, member key) from live blocks only, and
// copies a collection's whole-block annotations, with the same logical IDs,
// to every final group holding its surviving members.

import (
	"fmt"
	"reflect"

	"github.com/infrapad/infrapad/server/pkg/content"
)

// inheritAnnotations returns updated carrying the stored curation of latest,
// the latest stored record of the same block: the envelope annotations of
// latest, and for collections the member annotations of latest by member
// key (members new to the block start without annotations). Annotations
// on updated itself are discarded.
func inheritAnnotations(latest, updated content.Record) (content.Record, error) {
	members := map[string][]content.Annotation{}
	if collection, ok := latest.(content.GroupableRecord); ok {
		for _, member := range collection.KeyedItems() {
			members[member.Key()] = member.Annotations()
		}
	}
	return withAnnotations(updated, latest.Annotations(), func(key string) []content.Annotation { return members[key] })
}

// withAnnotations returns record with the given envelope annotations and,
// for collections, member annotations supplied by key. record is returned
// unchanged when it already carries exactly these annotations.
func withAnnotations(record content.Record, envelope []content.Annotation, member func(key string) []content.Annotation) (content.Record, error) {
	collection, ok := record.(content.GroupableRecord)
	if !ok {
		return withItemAnnotations(record, envelope)
	}
	groupable, ok := record.ContentType().(content.GroupableContentType)
	if !ok {
		return nil, fmt.Errorf("%s: collection record of a non-groupable type", record.ContentType().Name())
	}
	changed := !equalAnnotationList(collection.Annotations(), envelope)
	items := collection.KeyedItems()
	for n, item := range items {
		annotations := member(item.Key())
		if equalAnnotationList(item.Annotations(), annotations) {
			continue
		}
		carried, err := withItemAnnotations(item, annotations)
		if err != nil {
			return nil, err
		}
		items[n] = carried.(content.KeyedRecord)
		changed = true
	}
	if !changed {
		return record, nil
	}
	return groupable.NewCollection(items, envelope)
}

// withItemAnnotations returns the individual record with the given
// annotations, preserving its type association, key, timestamp, and inner
// value.
func withItemAnnotations(record content.Record, annotations []content.Annotation) (content.Record, error) {
	if equalAnnotationList(record.Annotations(), annotations) {
		return record, nil
	}
	item, ok := record.(content.ItemRecord)
	if !ok {
		return nil, fmt.Errorf("cannot carry annotations to %T", record)
	}
	if keyed, ok := record.(content.KeyedRecord); ok {
		return content.NewKeyedItem(record.ContentType(), keyed.Key(), record.Timestamp(), item.Content(), annotations), nil
	}
	return content.NewItem(record.ContentType(), record.Timestamp(), item.Content(), annotations), nil
}

// sameRecord reports whether persisting b over a is a no-op: semantically
// equal records (content.EqualRecords) carrying the same annotations.
func sameRecord(a, b content.Record) bool {
	return content.EqualRecords(a, b) && equalAnnotations(a, b)
}

// equalAnnotations compares the annotations of two records with equal
// structure (content.EqualRecordStructure): the envelope annotations and
// the member annotations in member order.
func equalAnnotations(a, b content.Record) bool {
	if !equalAnnotationList(a.Annotations(), b.Annotations()) {
		return false
	}
	aMembers, bMembers := memberRecords(a), memberRecords(b)
	if len(aMembers) != len(bMembers) {
		return false
	}
	for n := range aMembers {
		if !equalAnnotationList(aMembers[n].Annotations(), bMembers[n].Annotations()) {
			return false
		}
	}
	return true
}

func memberRecords(record content.Record) []content.KeyedRecord {
	if collection, ok := record.(content.GroupableRecord); ok {
		return collection.KeyedItems()
	}
	return nil
}

func equalAnnotationList(a, b []content.Annotation) bool {
	if len(a) == 0 || len(b) == 0 {
		return len(a) == len(b)
	}
	return reflect.DeepEqual(a, b)
}
