package content

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

const msgCUE = `
#Msg: close({body: string, attachments?: [...close({key: string, details: string})]})
`

type msgAttachment struct {
	Key     string `json:"key"`
	Details string `json:"details"`
}

type msg struct {
	Body        string          `json:"body"`
	Attachments []msgAttachment `json:"attachments,omitempty"`
}

// conversation is a groupable test type with keyed nested attachments.
type conversation struct {
	TypedMarkdownRenderer[GroupableCollection[msg]]
}

func (*conversation) Name() string          { return "Test/Conversation" }
func (*conversation) ContentSchema() Schema { return Schema{[]byte(msgCUE), "#Msg"} }
func (*conversation) DecodeJSON(data json.RawMessage) (Content, error) {
	return DecodeContent[msg](data)
}
func (c *conversation) NewCollection(items []KeyedRecord, annotations []Annotation) (GroupableRecord, error) {
	return NewCollection[msg](c, items, annotations)
}

func newConversation(t *testing.T) (*Registry, *conversation, Record) {
	t.Helper()
	ct := &conversation{}
	registry, err := NewRegistry([]ContentType{ct})
	if err != nil {
		t.Fatal(err)
	}
	record, err := ct.NewCollection([]KeyedRecord{
		NewKeyedItem(ct, "m1", ts, msg{Body: "Example: first middle last", Attachments: []msgAttachment{
			{Key: "url:a", Details: "first preview"}, {Key: "url:a", Details: "second preview"}, {Key: "url:b", Details: "other"},
		}}, nil),

		NewKeyedItem(ct, "m2", ts, msg{Body: "Žluťoučký kůň", Attachments: []msgAttachment{{Key: "url:a", Details: "elsewhere"}}}, nil),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return registry, ct, record
}

func rangeOn(source string, sub string) *TextRange {
	start := strings.Index(source, sub)
	return &TextRange{Start: start, End: start + len(sub), Fingerprint: SourceFingerprint(source)}
}

func TestSourcePaths(t *testing.T) {
	_, _, record := newConversation(t)
	for _, bad := range []string{"content", "/", "/content//body", "/@", "/@a b", "/items/0", "/con-tent"} {
		if _, err := ParseSourcePath(bad); err == nil {
			t.Errorf("path %q accepted", bad)
		}
	}
	path := MemberContentPath("m1", FieldSegment("attachments"), KeySegment("url:a")).String()
	if path != "/items/@m1/content/attachments/@url:a" {
		t.Fatalf("unexpected path %q", path)
	}
	parsed, err := ParseSourcePath(path)
	if err != nil || parsed.String() != path {
		t.Fatalf("unexpected path %+v (%v)", parsed, err)
	}
	// Duplicate attachment keys within the member deliberately match all
	// previews; the same key in another member is a different target.
	values, err := ResolveSourceValues(record, parsed)
	if err != nil || len(values) != 2 {
		t.Fatalf("expected both duplicate attachments, got %v (%v)", values, err)
	}
	// Keyed resolution is independent of the member's array position.
	members := record.(GroupableRecord).KeyedItems()
	reordered, err := record.ContentType().(GroupableContentType).NewCollection([]KeyedRecord{members[1], members[0]}, record.Annotations())
	if err != nil {
		t.Fatal(err)
	}
	if actual, err := ResolveSourceValues(reordered, parsed); err != nil || !reflect.DeepEqual(actual, values) {
		t.Fatalf("reordered members changed the resolved source: %v (%v)", actual, err)
	}
	for _, bad := range []string{"/content/body", "/items", "/items/@m1/key", "/items/@m1/timestamp"} {
		parsed, err := ParseSourcePath(bad)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ResolveSourceValues(record, parsed); err == nil {
			t.Errorf("collection path %q accepted", bad)
		}
	}
	if values, err := ResolveSourceValues(record, MemberPath("missing")); err != nil || len(values) != 0 {
		t.Fatalf("missing member should resolve to no values: %v (%v)", values, err)
	}
	if values, err := ResolveSourceValues(record, nil); err != nil || len(values) != 1 || values[0] != nil {
		t.Fatalf("whole block not resolved: %v (%v)", values, err)
	}
}

func TestAnnotationCodec(t *testing.T) {
	registry, ct, record := newConversation(t)
	original, err := CollectionView[msg](record)
	if err != nil {
		t.Fatal(err)
	}
	block := []Annotation{{ID: "block", Action: ActionHighlight}}
	m1 := []Annotation{{ID: "a1", Action: ActionHighlight, Path: "/content/body", Range: rangeOn(original.Items[0].ContentValue.Body, "first middle")}}
	m2 := []Annotation{
		{ID: "a1", Action: ActionHighlight, Path: "/content/body", Range: rangeOn(original.Items[1].ContentValue.Body, "Žluťoučký")},
		{ID: "a2", Action: ActionHighlight},
	}
	annotated, err := NewCollection[msg](ct, []KeyedRecord{
		NewKeyedItem(ct, "m1", ts, original.Items[0].ContentValue, m1),
		NewKeyedItem(ct, "m2", ts, original.Items[1].ContentValue, m2),
	}, block)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateAnnotations(annotated); err != nil {
		t.Fatal(err)
	}
	data, err := EncodeRecord(annotated)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := registry.DecodeRecord(ct.Name(), data)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded.Annotations(), block) {
		t.Fatalf("block annotations not preserved: %+v", decoded.Annotations())
	}
	// Converting to a different typed view reconstructs the collection while
	// retaining both envelope and member annotations through construction.
	view, err := CollectionView[Content](decoded)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(view.Annotations(), block) || !reflect.DeepEqual(view.Items[0].Annotations(), m1) || !reflect.DeepEqual(view.Items[1].Annotations(), m2) {
		t.Fatalf("annotations not preserved in typed view: %+v / %+v / %+v", view.Annotations(), view.Items[0].Annotations(), view.Items[1].Annotations())
	}
	// Ordinary writes cannot assign annotations.
	if _, err := DecodeRecordInput("Test/Note", json.RawMessage(`{"content":{"text":"x"},"annotations":[]}`)); err == nil {
		t.Fatal("public input accepted annotations")
	}
	// Collection envelopes carry whole-block annotations only.
	bad := strings.Replace(string(data), `"annotations":[{"id":"block","action":"highlight"}]`,
		`"annotations":[{"id":"block","action":"highlight","path":"/content/body"}]`, 1)
	if _, err := registry.DecodeRecord(ct.Name(), json.RawMessage(bad)); err == nil {
		t.Fatal("source annotation on a collection envelope accepted")
	}
}

func TestAnnotationValidation(t *testing.T) {
	_, ct, record := newConversation(t)
	original, err := CollectionView[msg](record)
	if err != nil {
		t.Fatal(err)
	}
	body := original.Items[0].ContentValue.Body
	czech := original.Items[1].ContentValue.Body
	hl := func(id, path string, r *TextRange) Annotation {
		return Annotation{ID: id, Action: ActionHighlight, Path: path, Range: r}
	}
	hide := func(id, path string, r *TextRange) Annotation {
		a := hl(id, path, r)
		a.Action = ActionHide
		return a
	}
	split := rangeOn(body, "first middle last")
	split.End = split.Start + len("first ")
	tail := rangeOn(body, "last")
	for name, tc := range map[string]struct {
		block, m1, m2 []Annotation
		wantErr       string
	}{
		"split highlight around hidden word": {m1: []Annotation{
			hl("h", "/content/body", split), hide("x", "/content/body", rangeOn(body, "middle")), hl("h", "/content/body", tail),
		}},
		"whole source and same-action range": {m1: []Annotation{
			hl("w", "/content/attachments/@url:a", nil), hl("r", "/content/body", rangeOn(body, "Example")),
		}},
		"overlapping ranges of different IDs": {wantErr: "overlap", m1: []Annotation{
			hl("a", "/content/body", rangeOn(body, "first middle")), hl("b", "/content/body", rangeOn(body, "middle last")),
		}},
		"opposite range in highlighted member": {wantErr: "enclosing", m1: []Annotation{
			hl("m", "", nil), hide("x", "/content/body", rangeOn(body, "middle")),
		}},
		"opposite member in highlighted block": {wantErr: "enclosing",
			block: []Annotation{hl("b", "", nil)}, m2: []Annotation{hide("x", "", nil)},
		},
		"duplicate whole source": {wantErr: "same source", m1: []Annotation{
			hl("a", "/content/attachments/@url:a", nil), hide("b", "/content/attachments/@url:a", nil),
		}},
		"same attachment key in another member is independent": {
			m1: []Annotation{hl("a", "/content/attachments/@url:a", nil)}, m2: []Annotation{hide("b", "/content/attachments/@url:a", nil)},
		},
		"shared ID with different actions": {wantErr: "different actions",
			m1: []Annotation{hl("a", "", nil)}, m2: []Annotation{hide("a", "", nil)},
		},
		"range splitting a UTF-8 character": {wantErr: "UTF-8", m2: []Annotation{
			hl("a", "/content/body", &TextRange{Start: 0, End: 1, Fingerprint: SourceFingerprint(czech)}),
		}},
		"range beyond the source": {wantErr: "exceeds", m2: []Annotation{
			hl("a", "/content/body", &TextRange{Start: 0, End: 100, Fingerprint: SourceFingerprint(czech)}),
		}},
		"range covering the entire source": {wantErr: "whole-source", m2: []Annotation{
			hl("a", "/content/body", rangeOn(czech, czech)),
		}},
		"range on ambiguous duplicate attachments is outdated": {m1: []Annotation{
			hl("a", "/content/attachments/@url:a/details", rangeOn("first preview", "first")),
		}},
		"invalid ID": {wantErr: "id must match", m1: []Annotation{hl("a b", "", nil)}},
	} {
		t.Run(name, func(t *testing.T) {
			candidate, err := NewCollection[msg](ct, []KeyedRecord{
				NewKeyedItem(ct, "m1", ts, original.Items[0].ContentValue, tc.m1),
				NewKeyedItem(ct, "m2", ts, original.Items[1].ContentValue, tc.m2),
			}, tc.block)
			if err != nil {
				t.Fatal(err)
			}
			err = ValidateAnnotations(candidate)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			var validation *ValidationError
			if !errors.As(err, &validation) || validation.Stage != StageAnnotation || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected annotation error containing %q, got %v", tc.wantErr, err)
			}
		})
	}

	// Changing one member's body outdates only its ranges; whole-source
	// targets and unchanged members stay active, even for a shared ID.
	m1 := []Annotation{hl("a", "/content/body", rangeOn(body, "middle")), hl("w", "/content/attachments/@url:b", nil)}
	m2 := []Annotation{hl("a", "/content/body", rangeOn(czech, "kůň"))}
	first := NewKeyedItem(ct, "m1", ts, original.Items[0].ContentValue, m1)
	second := NewKeyedItem(ct, "m2", ts, original.Items[1].ContentValue, m2)
	changed, err := WithContent(first, msg{Body: body + " (edited)", Attachments: []msgAttachment{{Key: "url:b", Details: "refreshed"}}})
	if err != nil {
		t.Fatal(err)
	}
	refreshed, err := ct.NewCollection([]KeyedRecord{changed.(KeyedRecord), second}, nil)
	if err != nil {
		t.Fatal(err)
	}
	members := refreshed.KeyedItems()
	if !reflect.DeepEqual(members[0].Annotations(), m1) || !reflect.DeepEqual(members[1].Annotations(), m2) {
		t.Fatal("refresh lost stored annotations")
	}
	// Activity is validation-internal; stored annotations remain on each
	// member, including the outdated range.
	for n, member := range members {
		for i, annotation := range member.Annotations() {
			state, err := evaluateAnnotation(refreshed, MemberPath(member.Key()), annotation)
			wantActive := n != 0 || i != 0
			if err != nil || state.active != wantActive {
				t.Fatalf("member %q annotation %q: active=%t, want %t (%v)", member.Key(), annotation.ID, state.active, wantActive, err)
			}
		}
	}
}

func TestSourceMarkup(t *testing.T) {
	// Wrapping before list indentation must preserve both canonical source
	// bytes and marker-free layout, including empty edge lines and code.
	indent := func(text string) string {
		lines := strings.Split(text, "\n")
		for n, line := range lines {
			if line != "" {
				lines[n] = "  " + line
			}
		}
		return strings.Join(lines, "\n")
	}
	for _, text := range []string{"", "\n", "  ", "first\nsecond", "\nfirst\n\n", "line\n  ", "```\n  code\n```\n", "\n\ntext\n\n"} {
		markup := indent(Source(ContentPath(FieldSegment("text"))).Inline(text))
		spans, plain, err := ParseSourceMarkup(markup)
		if err != nil || len(spans) != 1 {
			t.Fatalf("parse indented source %q: %v", text, err)
		}
		if spans[0].Text != text || plain != indent(text) {
			t.Fatalf("source %q: got source %q, layout %q; want layout %q", text, spans[0].Text, plain, indent(text))
		}
	}
	body := "```\nunterminated </b>\n"
	markup := Source(MemberPath("m1")).Inline("**Alice**\n\n"+Source(MemberContentPath("m1", FieldSegment("body"))).Inline(body)) +
		"\n\n- " + AtomicSource(MemberContentPath("m1", FieldSegment("attachments"), KeySegment("url:a"))).Inline("[x](https://x)")
	spans, plain, err := ParseSourceMarkup(markup)
	if err != nil {
		t.Fatal(err)
	}
	if len(spans) != 2 || spans[0].Path != "/items/@m1" || len(spans[0].Children) != 1 ||
		spans[0].Children[0].Text != body || !spans[1].Atomic || spans[1].Text != "[x](https://x)" {
		t.Fatalf("unexpected spans %+v", spans)
	}
	if strings.Contains(plain, SourceElement) {
		t.Fatalf("markers left in %q", plain)
	}
	if _, _, err := ParseSourceMarkup("<infrapad-source path=\"/content\">open"); err == nil {
		t.Fatal("unterminated marker accepted")
	}
}
