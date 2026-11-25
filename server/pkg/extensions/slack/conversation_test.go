package slack_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/infrapad/infrapad/server/internal/testutil"
	"github.com/infrapad/infrapad/server/pkg/content"
	"github.com/infrapad/infrapad/server/pkg/extensions/aiagent"
	"github.com/infrapad/infrapad/server/pkg/extensions/slack"
)

func TestConversationPresentationGroupsConsecutiveAuthors(t *testing.T) {
	conversation := slack.NewConversationType()
	messages := []slack.Message{
		{Author: "Alice", Body: "First line\nSecond line", URL: threadURL},
		{Author: "Alice", Body: "Follow-up\n\n- A detail"},
		{Author: "Alice", Body: "Another follow-up"},
		{Author: "Bob", Body: "Reply"},
		{Author: "Alice", Body: "Back again"},
	}
	items := make([]content.KeyedRecord, len(messages))
	for i, message := range messages {
		items[i] = content.NewKeyedItem(conversation, fmt.Sprint(i), at(fmt.Sprintf("10:%02d", i)), message, nil)
	}
	collection, err := conversation.NewCollection(items, nil)
	testutil.NoErr(t, err)
	before, err := json.Marshal(collection)
	testutil.NoErr(t, err)
	markdown, err := conversation.RenderMarkdown(collection)
	testutil.NoErr(t, err)

	presentation, err := conversation.Present(collection)
	testutil.NoErr(t, err)
	testutil.SourceSpans(t, collection, presentation.Cards[0].Markdown)
	presentation, err = presentation.WithoutSources()
	testutil.NoErr(t, err)
	want := "- **Alice** · 2026-10-25 10:00:00 UTC · [source](" + threadURL + ")  \n" +
		"  First line\n  Second line\n\n  Follow-up\n\n  - A detail\n\n  Another follow-up\n" +
		"- **Bob** · 2026-10-25 10:03:00 UTC  \n  Reply\n" +
		"- **Alice** · 2026-10-25 10:04:00 UTC  \n  Back again\n"
	if len(presentation.Cards) != 1 || presentation.Cards[0].Markdown != want {
		t.Fatalf("unexpected grouped presentation: %#v, want %q", presentation, want)
	}
	if len(presentation.Cards[0].Fields) != 0 {
		t.Fatalf("unexpected conversation fields: %#v", presentation.Cards[0].Fields)
	}
	// Grouping is presentation-only: exports retain every message header,
	// and the record (including all individual messages) is untouched.
	if strings.Count(markdown, "- **Alice**") != 4 || strings.Count(markdown, "- **Bob**") != 1 {
		t.Fatalf("export lost individual message headers: %q", markdown)
	}
	after, err := json.Marshal(collection)
	testutil.NoErr(t, err)
	if string(before) != string(after) || len(collection.KeyedItems()) != 5 {
		t.Fatal("presentation changed the record")
	}
}

func TestConversationPresentationAuthorIdentity(t *testing.T) {
	withID := func(author, id string) slack.Message {
		return slack.Message{Author: author, Body: "Message", Extras: map[string]any{"slack_user_id": id}}
	}
	for _, tc := range []struct {
		name     string
		previous slack.Message
		current  slack.Message
		groups   int
	}{
		{"same ID", withID("Alice", "U1"), withID("Alice renamed", "U1"), 1},
		{"different IDs, same name", withID("Alice", "U1"), withID("Alice", "U2"), 2},
		{"missing ID", withID("Alice", "U1"), slack.Message{Author: "Alice", Body: "Message"}, 2},
		{"names only", slack.Message{Author: "Alice", Body: "Message"}, slack.Message{Author: "Alice", Body: "Message"}, 1},
		{"unknown authors", slack.Message{Author: "Unknown author", Body: "Message"}, slack.Message{Author: "Unknown author", Body: "Message"}, 2},
		{"empty authors", slack.Message{Body: "Message"}, slack.Message{Body: "Message"}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conversation := slack.NewConversationType()
			collection, err := conversation.NewCollection([]content.KeyedRecord{
				content.NewKeyedItem(conversation, "first", at("10:00"), tc.previous, nil),
				content.NewKeyedItem(conversation, "second", at("10:01"), tc.current, nil),
			}, nil)
			testutil.NoErr(t, err)
			presentation, err := conversation.Present(collection)
			testutil.NoErr(t, err)
			if got := strings.Count(presentation.Cards[0].Markdown, "- **"); got != tc.groups {
				t.Fatalf("got %d author groups, want %d: %q", got, tc.groups, presentation.Cards[0].Markdown)
			}
		})
	}
}

// TestConversationAttachments covers the canonical body/attachment shape:
// URL-derived keys that are stable across preview detail and order changes
// and intentionally shared by duplicate URLs, compact presentation versus
// complete export evidence, and verbatim legacy "text" decoding.
func TestConversationAttachments(t *testing.T) {
	agent := aiagent.NewMessageType()
	registry, err := content.NewRegistry([]content.ContentType{agent}, slack.ContentTypes(agent))
	testutil.NoErr(t, err)
	thread, err := registry.Lookup(slack.ThreadTypeName)
	testutil.NoErr(t, err)
	root := content.NewItem(thread, at("10:00"), slack.ThreadReference{URL: threadURL}, nil)

	// Attachments shaped after the PagerDuty incident unfurl of data/4.json.
	const incidentURL = "https://redhat.pagerduty.com/incidents/Q388WQASEWQZYC"
	incident := slack.AttachmentPreview{
		Title: "[#3255254] API SLO Burn", TitleLink: incidentURL, URL: incidentURL, ProductName: "PagerDuty",
		Text: "Incident in PagerDuty", Fields: []slack.PreviewField{{Label: "Status", Value: "Triggered"}},
	}
	docs := slack.AttachmentPreview{Title: "Troubleshooting", TitleLink: "https://docs.example.com/troubleshooting"}
	expandMessage := func(previews ...slack.AttachmentPreview) slack.Message {
		t.Helper()
		payload, err := json.Marshal(slack.Payload{Messages: []slack.SourceMessage{
			{Ts: "1794576255.355919", Text: "Related PD Alert - <" + incidentURL + ">", Previews: previews},
		}})
		testutil.NoErr(t, err)
		members, err := expand(registry, root, payload)
		testutil.NoErr(t, err)
		view, err := content.KeyedItemView[slack.Message](members[0])
		testutil.NoErr(t, err)
		return view.ContentValue
	}

	first := expandMessage(incident, docs)
	if first.Body != "Related PD Alert - <"+incidentURL+">" || len(first.Attachments) != 2 {
		t.Fatalf("unexpected canonical message: %#v", first)
	}
	wantIncident := slack.Attachment{
		Key:     slack.AttachmentKey(incidentURL),
		Link:    "[\\[#3255254\\] API SLO Burn](" + incidentURL + ")",
		Details: "**Product:** PagerDuty\n\nIncident in PagerDuty\n\n**Status:** Triggered",
	}
	if first.Attachments[0] != wantIncident {
		t.Fatalf("incident attachment = %#v, want %#v", first.Attachments[0], wantIncident)
	}

	// Refreshed details and reordering keep keys; duplicate URLs share one.
	resolved := incident
	resolved.Fields = []slack.PreviewField{{Label: "Status", Value: "Resolved"}}
	second := expandMessage(docs, resolved, incident)
	if second.Attachments[0].Key != first.Attachments[1].Key ||
		second.Attachments[1].Key != wantIncident.Key || second.Attachments[2].Key != wantIncident.Key ||
		second.Attachments[1].Details == second.Attachments[2].Details {
		t.Fatalf("unstable attachment keys: %#v vs %#v", first.Attachments, second.Attachments)
	}

	// Presentation shows only links; exports keep complete details.
	conversation := slack.NewConversationType()
	collection, err := conversation.NewCollection([]content.KeyedRecord{
		content.NewKeyedItem(conversation, "m", at("10:00"), first, nil),
	}, nil)
	testutil.NoErr(t, err)
	reloaded := testutil.RoundTripRecord(t, registry, collection)
	presentation, err := reloaded.ContentType().(content.Presenter).Present(reloaded)
	testutil.NoErr(t, err)
	presentation, err = presentation.WithoutSources()
	testutil.NoErr(t, err)
	wantBody := "  Related PD Alert - <" + incidentURL + ">\n\n"
	if got := presentation.Cards[0].Markdown; !strings.HasSuffix(got, wantBody+
		"  - "+wantIncident.Link+"\n  - [Troubleshooting](https://docs.example.com/troubleshooting)\n") {
		t.Fatalf("unexpected presentation: %q", got)
	}
	markdown, err := reloaded.ContentType().RenderMarkdown(reloaded)
	testutil.NoErr(t, err)
	if !strings.HasSuffix(markdown, wantBody+
		"  > Attachment: "+wantIncident.Link+"\n  >\n  > **Product:** PagerDuty\n  >\n  > Incident in PagerDuty\n  >\n  > **Status:** Triggered\n\n"+
		"  > Attachment: [Troubleshooting](https://docs.example.com/troubleshooting)\n") {
		t.Fatalf("export lost attachment evidence: %q", markdown)
	}

	// Legacy "text" is read verbatim as the body, without extracting
	// previews, and is re-encoded in the new shape.
	legacyText := "Investigating\n\n> Attachment: **[Incident](" + incidentURL + ")** · PagerDuty\n> **Status:** Resolved"
	legacy, err := registry.DecodeRecord(slack.ConversationTypeName, json.RawMessage(
		`{"items":[{"key":"slack-message:1","timestamp":"2026-11-13T13:24:15Z","content":{"author":"A","text":`+
			string(must(json.Marshal(legacyText)))+`}}]}`))
	testutil.NoErr(t, err)
	legacyView, err := content.CollectionView[slack.Message](legacy)
	testutil.NoErr(t, err)
	if message := legacyView.Items[0].ContentValue; message.Body != legacyText || len(message.Attachments) != 0 {
		t.Fatalf("legacy message not read verbatim: %#v", message)
	}
	if encoded := string(must(json.Marshal(legacy))); strings.Contains(encoded, `"text"`) || !strings.Contains(encoded, `"body"`) {
		t.Fatalf("legacy message re-encoded in old shape: %s", encoded)
	}
	_, err = registry.DecodeRecord(slack.ConversationTypeName, json.RawMessage(
		`{"items":[{"key":"k","timestamp":"2026-11-13T13:24:15Z","content":{"author":"A","text":"x","body":"y"}}]}`))
	if err == nil {
		t.Fatal("expected legacy text combined with body to be rejected")
	}
}

func must[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}

// TestConversationSourcePresentation checks the source-aware presentation
// contract: whole-member sources, exact canonical bodies (also with code),
// and atomic attachments whose duplicate keys within a message share one
// target, which annotations then address member-scoped.
func TestConversationSourcePresentation(t *testing.T) {
	agent := aiagent.NewMessageType()
	registry, err := content.NewRegistry([]content.ContentType{agent}, slack.ContentTypes(agent))
	testutil.NoErr(t, err)
	conversation := slack.NewConversationType()
	incident := slack.Attachment{Key: slack.AttachmentKey("https://pd.example/i/1"), Link: "[Incident](https://pd.example/i/1)", Details: "Triggered"}
	refreshed := incident
	refreshed.Details = "Resolved"
	alice := map[string]any{"slack_user_id": "U1"}
	collection, err := conversation.NewCollection([]content.KeyedRecord{
		content.NewKeyedItem(conversation, slack.MessageKey("1.1"), at("10:00"), slack.Message{
			Author: "Alice", Extras: alice, Body: "Look:\n\n```\nkubectl get va\n```", Attachments: []slack.Attachment{incident, refreshed},
		}, nil),

		content.NewKeyedItem(conversation, slack.MessageKey("1.2"), at("10:01"), slack.Message{
			Author: "Alice", Extras: alice, Body: "first middle last",
		}, nil),
	}, nil)
	testutil.NoErr(t, err)

	presentation, err := conversation.Present(collection)
	testutil.NoErr(t, err)
	markup := presentation.Cards[0].Markdown
	spans := testutil.SourceSpans(t, collection, markup)
	var paths []string
	for _, span := range spans {
		paths = append(paths, fmt.Sprintf("%s atomic=%t", span.Path, span.Atomic))
	}
	attachment := "/items/@slack-message:1.1/content/attachments/@" + incident.Key
	want := []string{
		"/items/@slack-message:1.1 atomic=false",
		"/items/@slack-message:1.1/content/body atomic=false",
		attachment + " atomic=true",
		attachment + " atomic=true",
		"/items/@slack-message:1.2 atomic=false",
		"/items/@slack-message:1.2/content/body atomic=false",
	}
	if strings.Join(paths, "\n") != strings.Join(want, "\n") {
		t.Fatalf("unexpected source spans:\n%s", strings.Join(paths, "\n"))
	}
	if strings.Count(markup, "**Alice**") != 1 {
		t.Fatalf("consecutive author header not grouped: %q", markup)
	}

	// Annotate the duplicated attachment atomically and a range in the
	// neighbouring message. Store paths relative to the carrying member,
	// removing the /items/@key prefix from presentation paths.
	attachmentPath, err := content.ParseSourcePath(attachment)
	testutil.NoErr(t, err)
	bodyPath, err := content.ParseSourcePath(spans[5].Path)
	testutil.NoErr(t, err)
	body := spans[5].Text
	view, err := content.CollectionView[slack.Message](collection)
	testutil.NoErr(t, err)
	if !attachmentPath.HasPrefix(content.MemberPath(view.Items[0].Key())) || !bodyPath.HasPrefix(content.MemberPath(view.Items[1].Key())) {
		t.Fatal("source mappings address the wrong members")
	}
	attachmentAnnotations := []content.Annotation{{ID: "a1", Action: content.ActionHide, Path: attachmentPath[2:].String()}}
	bodyAnnotations := []content.Annotation{{ID: "a2", Action: content.ActionHighlight, Path: bodyPath[2:].String(),
		Range: &content.TextRange{Start: len("first "), End: len("first middle"), Fingerprint: content.SourceFingerprint(body)}}}
	annotated, err := conversation.NewCollection([]content.KeyedRecord{
		content.NewKeyedItem(conversation, view.Items[0].Key(), view.Items[0].Timestamp(), view.Items[0].ContentValue, attachmentAnnotations),
		content.NewKeyedItem(conversation, view.Items[1].Key(), view.Items[1].Timestamp(), view.Items[1].ContentValue, bodyAnnotations),
	}, nil)
	testutil.NoErr(t, err)
	testutil.NoErr(t, content.ValidateAnnotations(annotated))
	reloaded := testutil.RoundTripRecord(t, registry, annotated)
	members := reloaded.(content.GroupableRecord).KeyedItems()
	if len(reloaded.Annotations()) != 0 || !reflect.DeepEqual(members[0].Annotations(), attachmentAnnotations) || !reflect.DeepEqual(members[1].Annotations(), bodyAnnotations) {
		t.Fatalf("annotations lost or attached to the wrong envelope: %+v / %+v / %+v", reloaded.Annotations(), members[0].Annotations(), members[1].Annotations())
	}
	// The host strips mappings from this same presentation until the UI
	// supports them. There is no second renderer.
	plain, err := presentation.WithoutSources()
	testutil.NoErr(t, err)
	if strings.Contains(plain.Cards[0].Markdown, content.SourceElement) {
		t.Fatalf("host output contains source markers: %q", plain.Cards[0].Markdown)
	}
}
