package content

// Key-aware source paths: the host-owned addressing scheme shared by
// annotations and source-aware presentations.
//
// A path is rooted at a record envelope. "/" separates segments; a segment
// is either a JSON field name or "@key", selecting the members of an array
// whose "key" field equals key. Array positions are never part of a path.
// The empty path is the envelope itself. Examples:
//
//	/content/text
//	/items/@slack-message:1794576279.882879
//	/items/@slack-message:1794576279.882879/content/body
//	/items/@slack-message:1794576255.355919/content/attachments/@url:abc123
//
// This is a custom format; it is neither JSON Pointer nor JSONPath.

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// IdentityKeyPattern is the shared alphabet of identity keys: host record
// member keys, extension-owned identity keys (e.g. Slack attachment keys),
// and annotation IDs. It excludes path separators, selector markers,
// whitespace, and escape sequences, so keys embed in paths verbatim.
const IdentityKeyPattern = `^[A-Za-z0-9._:-]+$`

var (
	identityKeyRE = regexp.MustCompile(IdentityKeyPattern)
	fieldNameRE   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// ValidIdentityKey reports whether key is a non-empty identity key using the
// shared alphabet (IdentityKeyPattern).
func ValidIdentityKey(key string) bool { return identityKeyRE.MatchString(key) }

// Envelope field names used by source paths.
const (
	contentField = "content"
	itemsField   = "items"
	keyField     = "key"
)

// PathSegment is one segment of a SourcePath: either a field name or an
// identity-key selector.
type PathSegment struct {
	// Field is the JSON field name (empty for key selectors).
	Field string
	// Key is the selected array-member key (empty for field segments).
	Key string
}

// FieldSegment returns a field-name segment.
func FieldSegment(name string) PathSegment { return PathSegment{Field: name} }

// KeySegment returns an "@key" selector segment.
func KeySegment(key string) PathSegment { return PathSegment{Key: key} }

func (s PathSegment) String() string {
	if s.Key != "" {
		return "@" + s.Key
	}
	return s.Field
}

// SourcePath is a parsed key-aware path. The empty path is the envelope.
type SourcePath []PathSegment

func (p SourcePath) String() string {
	var out strings.Builder
	for _, segment := range p {
		out.WriteByte('/')
		out.WriteString(segment.String())
	}
	return out.String()
}

// Append returns a new path with segments appended; p is not modified.
func (p SourcePath) Append(segments ...PathSegment) SourcePath {
	return append(append(SourcePath{}, p...), segments...)
}

// HasPrefix reports whether prefix is a segment-wise prefix of p (or equal).
func (p SourcePath) HasPrefix(prefix SourcePath) bool {
	if len(prefix) > len(p) {
		return false
	}
	for n := range prefix {
		if p[n] != prefix[n] {
			return false
		}
	}
	return true
}

// ContentPath returns a standalone-record path below its inner content,
// e.g. ContentPath(FieldSegment("text")) is "/content/text".
func ContentPath(segments ...PathSegment) SourcePath {
	return SourcePath{FieldSegment(contentField)}.Append(segments...)
}

// MemberPath returns the path of a whole collection member.
func MemberPath(key string) SourcePath { return SourcePath{FieldSegment(itemsField), KeySegment(key)} }

// MemberContentPath returns a collection-record path below a member's inner
// content, e.g. "/items/@k/content/body".
func MemberContentPath(key string, segments ...PathSegment) SourcePath {
	return MemberPath(key).Append(FieldSegment(contentField)).Append(segments...)
}

// ParseSourcePath parses a key-aware path. "" is the envelope itself;
// otherwise every segment is preceded by "/" and is a field name
// ([A-Za-z_][A-Za-z0-9_]*) or "@" followed by an identity key.
func ParseSourcePath(path string) (SourcePath, error) {
	if path == "" {
		return nil, nil
	}
	if !strings.HasPrefix(path, "/") {
		return nil, fmt.Errorf("path %q must start with %q", path, "/")
	}
	parts := strings.Split(path[1:], "/")
	result := make(SourcePath, 0, len(parts))
	for _, part := range parts {
		switch {
		case strings.HasPrefix(part, "@"):
			if !ValidIdentityKey(part[1:]) {
				return nil, fmt.Errorf("path %q: invalid key selector %q", path, part)
			}
			result = append(result, KeySegment(part[1:]))
		case fieldNameRE.MatchString(part):
			result = append(result, FieldSegment(part))
		default:
			return nil, fmt.Errorf("path %q: invalid segment %q", path, part)
		}
	}
	return result, nil
}

// ResolveSourceValues returns the JSON-compatible values (map[string]any,
// []any, string, float64, bool, nil) addressed by a record-rooted path: none
// when the source or member no longer exists, and several when a key
// selector deliberately matches multiple array members (e.g. duplicate
// Slack attachment keys within one message). Whole member or standalone
// envelopes resolve to their inner content; a whole collection block
// resolves to a single nil placeholder. Paths below an envelope must lie
// within its inner content, never host metadata.
func ResolveSourceValues(record Record, path SourcePath) ([]any, error) {
	envelope, localPath, err := sourceEnvelope(record, path)
	if err != nil || envelope == nil {
		return nil, err
	}
	item, ok := envelope.(ItemRecord)
	if !ok {
		// Whole collection block.
		return []any{nil}, nil
	}
	data, err := json.Marshal(item.Content())
	if err != nil {
		return nil, fmt.Errorf("encode content: %w", err)
	}
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		return nil, fmt.Errorf("decode content: %w", err)
	}
	if len(localPath) == 0 {
		return []any{value}, nil
	}
	return selectValues([]any{value}, localPath[1:]), nil
}

// sourceEnvelope locates the carrying envelope and removes its prefix.
// Stored annotations use the remaining envelope-relative path so they can
// follow their member when it moves to another collection.
func sourceEnvelope(record Record, path SourcePath) (Record, SourcePath, error) {
	envelope, localPath := record, path
	if collection, ok := record.(GroupableRecord); ok && len(path) > 0 {
		if len(path) < 2 || path[0] != FieldSegment(itemsField) || path[1].Key == "" {
			return nil, nil, fmt.Errorf("path %q: collection paths must address the whole block or a member (/items/@key)", path)
		}
		envelope = memberByKey(collection, path[1].Key)
		localPath = path[2:]
	}
	if err := checkEnvelopePath(localPath); err != nil {
		return nil, nil, fmt.Errorf("path %q: %w", path, err)
	}
	return envelope, localPath, nil
}

// checkEnvelopePath accepts the envelope itself or paths within its inner
// content; host metadata (timestamps, keys) is not a source.
func checkEnvelopePath(path SourcePath) error {
	if len(path) > 0 && path[0] != FieldSegment(contentField) {
		return fmt.Errorf("targets must lie within the record content")
	}
	return nil
}

func selectValues(values []any, path SourcePath) []any {
	for _, segment := range path {
		var next []any
		for _, value := range values {
			if segment.Key == "" {
				if object, ok := value.(map[string]any); ok {
					if field, exists := object[segment.Field]; exists {
						next = append(next, field)
					}
				}
				continue
			}
			array, _ := value.([]any)
			for _, element := range array {
				if object, ok := element.(map[string]any); ok && object[keyField] == segment.Key {
					next = append(next, element)
				}
			}
		}
		values = next
	}
	return values
}

func memberByKey(collection GroupableRecord, key string) KeyedRecord {
	for _, member := range collection.KeyedItems() {
		if member.Key() == key {
			return member
		}
	}
	return nil
}
