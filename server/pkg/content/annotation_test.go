package content

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

const msgCUE = `
#Msg: close({body: string, note?: string, attachments?: [...close({key: string, details: string})]})
`

type msgAttachment struct {
	Key     string `json:"key"`
	Details string `json:"details"`
}

type msg struct {
	Body        string          `json:"body"`
	Note        string          `json:"note,omitempty"`
	Attachments []msgAttachment `json:"attachments,omitempty"`
}

// conversationType is a groupable test type with keyed nested attachments. Its
// presentation maps whole members, non-empty bodies, and atomic attachments (not notes),
// adjusted by opts; presents counts presentation derivations.
type conversationType struct {
	TypedMarkdownRenderer[GroupableCollection[msg]]
	opts     presentOpts
	presents int
}

type presentOpts struct {
	plain       bool   // no source markers at all
	noMembers   bool   // no whole-member markers
	atomicBody  bool   // bodies declared atomic
	markDetails bool   // separately mapped attachment details
	field       string // extra field value markup
	err         error
}

func (c *conversationType) Present(record Record) (Presentation, error) {
	c.presents++
	if c.opts.err != nil {
		return Presentation{}, c.opts.err
	}
	view, err := CollectionView[msg](record)
	if err != nil {
		return Presentation{}, err
	}
	wrap := func(marker SourceMarker, text string) string {
		if c.opts.plain {
			return text
		}
		return marker.Inline(text)
	}
	var markdown strings.Builder
	for _, item := range view.Items {
		key := item.Key()
		member := item.ContentValue.Body
		if member != "" { // empty bodies are unmapped: content-driven eligibility
			switch {
			case c.opts.plain:
			case c.opts.atomicBody:
				member = wrap(AtomicSource(MemberContentPath(key, FieldSegment("body"))), member)
			default:
				// Bodies are canonical strings: mapped with their fingerprints.
				marked, err := TextSource(record, MemberContentPath(key, FieldSegment("body"))).Inline(member)
				if err != nil {
					return Presentation{}, err
				}
				member = marked
			}
		}
		for _, attachment := range item.ContentValue.Attachments {
			path := MemberContentPath(key, FieldSegment("attachments"), KeySegment(attachment.Key))
			details := attachment.Details
			if c.opts.markDetails {
				details = wrap(Source(path.Append(FieldSegment("details"))), details)
			}
			member += "\n- " + wrap(AtomicSource(path), details)
		}
		if !c.opts.noMembers {
			member = wrap(Source(MemberPath(key)), member)
		}
		markdown.WriteString(member + "\n\n")
	}
	return Presentation{Cards: []Card{{Markdown: markdown.String(), Fields: []Field{{Label: "extra", Value: c.opts.field}}}}}, nil
}

func (*conversationType) Name() string          { return "Test/Conversation" }
func (*conversationType) ContentSchema() Schema { return Schema{[]byte(msgCUE), "#Msg"} }
func (*conversationType) DecodeJSON(data json.RawMessage) (Content, error) {
	return DecodeContent[msg](data)
}
func (c *conversationType) NewCollection(items []KeyedRecord, annotations []Annotation) (GroupableRecord, error) {
	return NewCollection[msg](c, items, annotations)
}

func newConversation(t *testing.T) (*Registry, *conversationType, Record) {
	t.Helper()
	ct := &conversationType{}
	registry, err := NewRegistry([]ContentType{ct})
	if err != nil {
		t.Fatal(err)
	}
	record, err := ct.NewCollection([]KeyedRecord{
		NewKeyedItem(ct, "m1", ts, msg{Body: "Example: first middle last", Note: "internal", Attachments: []msgAttachment{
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
	_, conversationType, record := newConversation(t)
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
	member := hide("m", "", nil) // an active opposite member reveals active nested targets
	attachmentB := "/content/attachments/@url:b"
	for name, testCase := range map[string]struct {
		opts          presentOpts
		block, m1, m2 []Annotation
		wantErr       string
	}{
		"unmapped field is inactive": {m1: []Annotation{
			member, hl("n", "/content/note", nil), hl("r", "/content/note", rangeOn("internal", "inter")),
		}},
		"whole atomic attachment is active": {wantErr: "enclosing", m1: []Annotation{member, hl("a", attachmentB, nil)}},
		"range on atomic source is inactive": {opts: presentOpts{atomicBody: true}, m1: []Annotation{
			member, hl("r", "/content/body", rangeOn(body, "middle")),
		}},
		"whole atomic source is active": {opts: presentOpts{atomicBody: true}, wantErr: "enclosing", m1: []Annotation{
			member, hl("w", "/content/body", nil),
		}},
		"atomic descendant is inactive": {m1: []Annotation{member, hl("d", attachmentB+"/details", nil)}},
		"separately mapped atomic descendant is inactive": {opts: presentOpts{markDetails: true}, m1: []Annotation{
			member, hl("d", attachmentB+"/details", nil), hl("r", attachmentB+"/details", rangeOn("other", "oth")),
		}},
		"whole member requires member mapping": {opts: presentOpts{noMembers: true},
			block: []Annotation{hl("b", "", nil)}, m2: []Annotation{hide("x", "", nil)},
		},
		"lost mapping makes retained segments inactive": {opts: presentOpts{plain: true}, m1: []Annotation{
			hl("a", "/content/body", rangeOn(body, "first middle")), hl("b", "/content/body", rangeOn(body, "middle last")),
		}},
		"inactive segments keep shared-ID action consistency": {opts: presentOpts{plain: true}, wantErr: "different actions",
			m1: []Annotation{hl("a", "/content/body", rangeOn(body, "middle"))}, m2: []Annotation{hide("a", "", nil)},
		},
		"consistent repeated mapping": {opts: presentOpts{field: Source(MemberContentPath("m1", FieldSegment("body"))).Inline(body)},
			m1: []Annotation{hl("r", "/content/body", rangeOn(body, "middle"))},
		},
		"contradictory atomic declarations": {opts: presentOpts{field: AtomicSource(MemberContentPath("m1", FieldSegment("body"))).Inline(body)},
			wantErr: "contradictory", m1: []Annotation{hl("r", "/content/body", rangeOn(body, "middle"))},
		},
		"malformed source path": {opts: presentOpts{field: `<infrapad-source path="body">x</infrapad-source>`},
			wantErr: "derive annotation sources", m1: []Annotation{hl("m", "", nil)},
		},
		"presentation failure": {opts: presentOpts{err: errors.New("boom")}, wantErr: "presentation failed",
			m1: []Annotation{hl("a", attachmentB, nil)},
		},
		"whole-block only ignores presentation failure": {opts: presentOpts{err: errors.New("boom")},
			block: []Annotation{hl("b", "", nil)},
		},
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
			conversationType.opts = testCase.opts
			defer func() { conversationType.opts = presentOpts{} }()
			candidate, err := NewCollection[msg](conversationType, []KeyedRecord{
				NewKeyedItem(conversationType, "m1", ts, original.Items[0].ContentValue, testCase.m1),
				NewKeyedItem(conversationType, "m2", ts, original.Items[1].ContentValue, testCase.m2),
			}, testCase.block)
			if err != nil {
				t.Fatal(err)
			}
			err = ValidateAnnotations(candidate)
			if testCase.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			var validation *ValidationError
			if !errors.As(err, &validation) || validation.Stage != StageAnnotation || !strings.Contains(err.Error(), testCase.wantErr) {
				t.Fatalf("expected annotation error containing %q, got %v", testCase.wantErr, err)
			}
		})
	}

	// Changing one member's body outdates only its ranges; whole-source
	// targets and unchanged members stay active, even for a shared ID.
	m1 := []Annotation{hl("a", "/content/body", rangeOn(body, "middle")), hl("w", "/content/attachments/@url:b", nil)}
	m2 := []Annotation{hl("a", "/content/body", rangeOn(czech, "kůň"))}
	first := NewKeyedItem(conversationType, "m1", ts, original.Items[0].ContentValue, m1)
	second := NewKeyedItem(conversationType, "m2", ts, original.Items[1].ContentValue, m2)
	changed, err := WithContent(first, msg{Body: body + " (edited)", Attachments: []msgAttachment{{Key: "url:b", Details: "refreshed"}}})
	if err != nil {
		t.Fatal(err)
	}
	refreshed, err := conversationType.NewCollection([]KeyedRecord{changed.(KeyedRecord), second}, nil)
	if err != nil {
		t.Fatal(err)
	}
	members := refreshed.KeyedItems()
	if !reflect.DeepEqual(members[0].Annotations(), m1) || !reflect.DeepEqual(members[1].Annotations(), m2) {
		t.Fatal("refresh lost stored annotations")
	}
	// Activity is validation-internal; stored annotations remain on each
	// member, including the outdated range.
	sources, err := extractSourceContract(refreshed)
	if err != nil {
		t.Fatal(err)
	}
	for n, member := range members {
		for i, annotation := range member.Annotations() {
			localPath, _ := ParseSourcePath(annotation.Path)
			state, err := evaluateAnnotation(refreshed, sources, annotation, MemberPath(member.Key()).Append(localPath...))
			wantActive := n != 0 || i != 0
			if err != nil || state.active != wantActive {
				t.Fatalf("member %q annotation %q: active=%t, want %t (%v)", member.Key(), annotation.ID, state.active, wantActive, err)
			}
		}
	}
}

// TestAnnotationMutationValidation covers strict validation of one introduced
// segment on top of the shared evaluator: it must be active, while retained
// inactive segments stay permitted.
func TestAnnotationMutationValidation(t *testing.T) {
	_, ct, record := newConversation(t)
	view, err := CollectionView[msg](record)
	if err != nil {
		t.Fatal(err)
	}
	body := view.Items[0].ContentValue.Body
	hl := func(id, path string, r *TextRange) Annotation {
		return Annotation{ID: id, Action: ActionHighlight, Path: path, Range: r}
	}
	retained := hl("old", "/content/note", nil) // unmapped: inactive
	attachment := "/content/attachments/@url:b"
	for name, tc := range map[string]struct {
		opts       presentOpts
		introduced Annotation
		others     []Annotation
		want       error
	}{
		"mapped range":                {introduced: hl("r", "/content/body", rangeOn(body, "middle"))},
		"whole atomic attachment":     {introduced: hl("a", attachment, nil)},
		"unmapped field":              {introduced: hl("n", "/content/note", nil), want: ErrIneligibleAnnotationTarget},
		"atomic descendant":           {introduced: hl("d", attachment+"/details", nil), want: ErrIneligibleAnnotationTarget},
		"range on atomic source":      {opts: presentOpts{atomicBody: true}, introduced: hl("r", "/content/body", rangeOn(body, "middle")), want: ErrIneligibleAnnotationTarget},
		"stale range":                 {introduced: hl("r", "/content/body", rangeOn("older body", "older")), want: ErrStaleAnnotationSource},
		"overlap with existing range": {introduced: hl("r", "/content/body", rangeOn(body, "middle")), others: []Annotation{hl("o", "/content/body", rangeOn(body, "first middle"))}, want: ErrConflictingAnnotations},
		"presentation failure":        {opts: presentOpts{err: errors.New("boom")}, introduced: hl("a", attachment, nil), want: ErrAnnotationSources},
	} {
		t.Run(name, func(t *testing.T) {
			ct.opts = tc.opts
			defer func() { ct.opts = presentOpts{} }()
			m1 := append([]Annotation{retained, tc.introduced}, tc.others...)
			candidate, err := NewCollection[msg](ct, []KeyedRecord{
				NewKeyedItem(ct, "m1", ts, view.Items[0].ContentValue, m1),
				NewKeyedItem(ct, "m2", ts, view.Items[1].ContentValue, nil),
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			err = ValidateAnnotationMutation(candidate, []IntroducedAnnotation{{MemberKey: "m1", Annotation: tc.introduced}})
			if tc.want == nil && err != nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			// Without an introduced segment (removals), only the shared rules apply.
			if tc.want == ErrIneligibleAnnotationTarget || tc.want == ErrStaleAnnotationSource {
				if err := ValidateAnnotationMutation(candidate, nil); err != nil {
					t.Fatalf("retained inactive segments rejected: %v", err)
				}
			}
		})
	}
}

// TestAnnotationMutationValidationMultiple checks that every introduced
// segment of one candidate is strictly validated, with failures attributed
// to the introduced segment's index.
func TestAnnotationMutationValidationMultiple(t *testing.T) {
	_, ct, record := newConversation(t)
	view, err := CollectionView[msg](record)
	if err != nil {
		t.Fatal(err)
	}
	body := view.Items[0].ContentValue.Body
	valid := Annotation{ID: "x", Action: ActionHide, Path: "/content/body", Range: rangeOn(body, "middle")}
	stale := Annotation{ID: "x", Action: ActionHide, Path: "/content/body", Range: rangeOn("older body", "older")}
	candidate, err := NewCollection[msg](ct, []KeyedRecord{
		NewKeyedItem(ct, "m1", ts, view.Items[0].ContentValue, []Annotation{valid}),
		NewKeyedItem(ct, "m2", ts, view.Items[1].ContentValue, []Annotation{stale}),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateAnnotationMutation(candidate, []IntroducedAnnotation{{MemberKey: "m1", Annotation: valid}}); err != nil {
		t.Fatalf("retained stale segment rejected: %v", err)
	}
	err = ValidateAnnotationMutation(candidate, []IntroducedAnnotation{{MemberKey: "m1", Annotation: valid}, {MemberKey: "m2", Annotation: stale}})
	var introduced *IntroducedAnnotationError
	if !errors.Is(err, ErrStaleAnnotationSource) || !errors.As(err, &introduced) || introduced.Index != 1 {
		t.Fatalf("got %v, want stale failure of introduced segment 1", err)
	}
}

func TestAnnotationSourceDerivation(t *testing.T) {
	_, ct, record := newConversation(t)
	view, err := CollectionView[msg](record)
	if err != nil {
		t.Fatal(err)
	}
	body := view.Items[0].ContentValue.Body
	annotate := func(block, m1, m2 []Annotation) Record {
		t.Helper()
		candidate, err := NewCollection[msg](ct, []KeyedRecord{
			NewKeyedItem(ct, "m1", ts, view.Items[0].ContentValue, m1),
			NewKeyedItem(ct, "m2", ts, view.Items[1].ContentValue, m2),
		}, block)
		if err != nil {
			t.Fatal(err)
		}
		return candidate
	}
	// Whole-block-only validation does not generate the presentation.
	ct.presents = 0
	if err := ValidateAnnotations(annotate([]Annotation{{ID: "b", Action: ActionHighlight}}, nil, nil)); err != nil || ct.presents != 0 {
		t.Fatalf("whole-block validation: presents=%d (%v)", ct.presents, err)
	}
	// Several source targets across members share one derivation.
	candidate := annotate(nil,
		[]Annotation{{ID: "m", Action: ActionHighlight}, {ID: "r", Action: ActionHighlight, Path: "/content/body", Range: rangeOn(body, "middle")}},
		[]Annotation{{ID: "a", Action: ActionHide, Path: "/content/attachments/@url:a"}})
	if err := ValidateAnnotations(candidate); err != nil || ct.presents != 1 {
		t.Fatalf("source validation: presents=%d (%v)", ct.presents, err)
	}

	// Without a presenter, only whole-block targets are eligible: the
	// opposite source annotation is retained but inactive.
	n, _, _ := newTypes()
	standalone := NewItem(n, ts, text{Text: "plain text"}, []Annotation{
		{ID: "b", Action: ActionHide}, {ID: "s", Action: ActionHighlight, Path: "/content/text"},
	})
	if err := ValidateAnnotations(standalone); err != nil {
		t.Fatalf("source target without presenter must be inactive: %v", err)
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
	fingerprint := ` fingerprint="sha256:` + strings.Repeat("a", 64) + `"`
	markup := Source(MemberPath("m1")).Inline("**Alice**\n\n"+
		`<infrapad-source path="/items/@m1/content/body"`+fingerprint+`>`+body+`</infrapad-source>`) +
		"\n\n- " + AtomicSource(MemberContentPath("m1", FieldSegment("attachments"), KeySegment("url:a"))).Inline("[x](https://x)")
	spans, plain, err := ParseSourceMarkup(markup)
	if err != nil {
		t.Fatal(err)
	}
	if len(spans) != 2 || spans[0].Path != "/items/@m1" || spans[0].Fingerprint != "" || len(spans[0].Children) != 1 ||
		spans[0].Children[0].Text != body || spans[0].Children[0].Fingerprint != "sha256:"+strings.Repeat("a", 64) ||
		!spans[1].Atomic || spans[1].Fingerprint != "" || spans[1].Text != "[x](https://x)" {
		t.Fatalf("unexpected spans %+v", spans)
	}
	if strings.Contains(plain, SourceElement) {
		t.Fatalf("markers left in %q", plain)
	}
	if _, _, err := ParseSourceMarkup("<infrapad-source path=\"/content\">open"); err == nil {
		t.Fatal("unterminated marker accepted")
	}
}

// TestTextSource covers the canonical-text marker helper: Inline emits the
// SourceFingerprint of the complete canonical string (including Unicode and
// multiline text) and rejects missing, ambiguous, non-string, or differing
// sources instead of trimming or normalizing either string.
func TestTextSource(t *testing.T) {
	ct := &conversationType{}
	multiline := "line one\nline two Žluťoučký kůň 😀"
	record, err := ct.NewCollection([]KeyedRecord{
		NewKeyedItem(ct, "m1", ts, msg{Body: multiline, Attachments: []msgAttachment{
			{Key: "url:a", Details: "first preview"}, {Key: "url:a", Details: "second preview"},
		}}, nil),
		NewKeyedItem(ct, "m2", ts, msg{Body: "plain"}, nil),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	body := MemberContentPath("m1", FieldSegment("body"))
	markup, err := TextSource(record, body).Inline(multiline)
	if err != nil {
		t.Fatal(err)
	}
	want := `<infrapad-source path="/items/@m1/content/body" fingerprint="` + SourceFingerprint(multiline) + `">` + multiline + `</infrapad-source>`
	if markup != want {
		t.Fatalf("got %q, want %q", markup, want)
	}
	spans, plain, err := ParseSourceMarkup(markup)
	if err != nil || len(spans) != 1 {
		t.Fatalf("parse fingerprinted markup: %v (%d spans)", err, len(spans))
	}
	if spans[0].Fingerprint != SourceFingerprint(multiline) || spans[0].Text != multiline || plain != multiline {
		t.Fatalf("unexpected span %+v, plain %q", spans[0], plain)
	}
	for name, testCase := range map[string]struct {
		path SourcePath
		text string
	}{
		"differing text":      {body, multiline + " tail"},
		"missing source":      {MemberContentPath("m1", FieldSegment("note")), "note"},
		"ambiguous source":    {body.Append(FieldSegment("attachments"), KeySegment("url:a"), FieldSegment("details")), "first preview"},
		"non-string source":   {body.Append(FieldSegment("attachments")), "not an array"},
		"text of wrong shape": {MemberContentPath("m1"), "not an object"},
	} {
		t.Run(name, func(t *testing.T) {
			if markup, err := TextSource(record, testCase.path).Inline(testCase.text); err == nil {
				t.Fatalf("TextSource accepted %q: %q", testCase.path, markup)
			}
		})
	}
}

// TestPruneAnnotations covers content-write pruning: segments that no longer
// apply to the candidate are removed, applicable ones are retained unchanged,
// and candidate errors are never resolved by pruning.
func TestPruneAnnotations(t *testing.T) {
	_, ct, record := newConversation(t)
	view, err := CollectionView[msg](record)
	if err != nil {
		t.Fatal(err)
	}
	first, second := view.Items[0].ContentValue, view.Items[1].ContentValue
	body := first.Body
	middle := Annotation{ID: "r", Action: ActionHighlight, Path: "/content/body", Range: rangeOn(body, "middle")}
	wholeBody := Annotation{ID: "w", Action: ActionHighlight, Path: "/content/body"}
	attachmentB := Annotation{ID: "a", Action: ActionHighlight, Path: "/content/attachments/@url:b"}
	neighbor := Annotation{ID: "r", Action: ActionHighlight, Path: "/content/body", Range: rangeOn(second.Body, "kůň")}
	block := []Annotation{{ID: "b", Action: ActionHighlight}}
	build := func(m1 msg, m1Annotations, m2Annotations []Annotation) Record {
		t.Helper()
		candidate, err := NewCollection[msg](ct, []KeyedRecord{
			NewKeyedItem(ct, "m1", ts, m1, m1Annotations),
			NewKeyedItem(ct, "m2", ts, second, m2Annotations),
		}, block)
		if err != nil {
			t.Fatal(err)
		}
		return candidate
	}
	changed, withoutB, empty := first, first, first
	changed.Body = "Example: first changed last"
	withoutB.Attachments = first.Attachments[:2]
	empty.Body = ""
	for _, tc := range []struct {
		name   string
		m1     msg
		m1Want []Annotation
	}{
		{"unchanged content keeps everything", first, []Annotation{middle, wholeBody, attachmentB}},
		{"changed range source", changed, []Annotation{wholeBody, attachmentB}},
		{"disappearing whole target", withoutB, []Annotation{middle, wholeBody}},
		{"content-driven eligibility loss", empty, []Annotation{attachmentB}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate := build(tc.m1, []Annotation{middle, wholeBody, attachmentB}, []Annotation{neighbor})
			got, pruned, err := PruneAnnotations(candidate)
			if err != nil {
				t.Fatal(err)
			}
			if pruned != (len(tc.m1Want) < 3) {
				t.Fatalf("pruned %t", pruned)
			}
			if !pruned && got != candidate {
				t.Fatal("unpruned candidate was rebuilt")
			}
			if !EqualRecords(got, candidate) {
				t.Fatal("pruning changed the content")
			}
			members := got.(GroupableRecord).KeyedItems()
			// The block segment and the shared-ID segment on the unchanged
			// neighbor survive independently.
			if !reflect.DeepEqual(got.Annotations(), block) || !reflect.DeepEqual(members[1].Annotations(), []Annotation{neighbor}) {
				t.Fatalf("unexpected retained annotations %+v / %+v", got.Annotations(), members[1].Annotations())
			}
			if m1 := members[0].Annotations(); !(len(m1) == 0 && len(tc.m1Want) == 0) && !reflect.DeepEqual(m1, tc.m1Want) {
				t.Fatalf("expected %+v, got %+v", tc.m1Want, m1)
			}
		})
	}

	// Conflicts among applicable segments are errors, not pruned away.
	conflicting := build(first, []Annotation{{ID: "h", Action: ActionHide, Path: "/content/body"}, middle}, nil)
	if _, _, err := PruneAnnotations(conflicting); err == nil || !errors.Is(err, ErrConflictingAnnotations) {
		t.Fatalf("expected a conflict, got %v", err)
	}
	ct.opts.err = errors.New("boom")
	if _, _, err := PruneAnnotations(build(changed, []Annotation{middle}, nil)); err == nil || !errors.Is(err, ErrAnnotationSources) {
		t.Fatalf("expected a source-contract failure, got %v", err)
	}
}
