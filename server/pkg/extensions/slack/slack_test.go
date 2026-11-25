package slack_test

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/infrapad/infrapad/server/internal/testutil"
	"github.com/infrapad/infrapad/server/pkg/content"
	"github.com/infrapad/infrapad/server/pkg/extensions/aiagent"
	"github.com/infrapad/infrapad/server/pkg/extensions/slack"
)

// threadURL is a Slack permalink of the payload's parent message
// (ts 1788873542.372739), with anonymized workspace and channel.
const threadURL = "https://workspace.example.test/archives/C0EXAMPLE/p1788873542372739"

// fence is a Slack inline triple-backtick code fence.
const fence = "```"

// workObjectPreview is a Work Object preview (e.g. an incident card)
// as a producer extracts it from the raw unfurl, with anonymized values.
var workObjectPreview = slack.AttachmentPreview{
	Title:       "[#123456] Example critical incident (1)",
	TitleLink:   "https://service.example.test/incidents/I0EXAMPLE",
	URL:         "https://service.example.test/incidents/I0EXAMPLE",
	EntityType:  "slack#/entities/incident",
	ProductName: "Example Service",
	Text:        "fallback text",
	UpdatedAt:   time.Unix(1793119327, 0).UTC(),
	Fields: []slack.PreviewField{
		{Label: "Status", Value: "Resolved"},
		{Label: "Urgency", Value: "High"},
		{Label: "Created", Value: "2026-09-08 13:03:43 UTC"},
	},
}

// plainPreview is an ordinary link-unfurl preview.
var plainPreview = slack.AttachmentPreview{
	Title:       "Classic unfurl",
	TitleLink:   "https://example.com/doc",
	ProductName: "Example",
	Text:        "A classic link preview",
	Fields:      []slack.PreviewField{{Label: "Kind", Value: "doc"}},
}

// fallbackPreview is a preview with only fallback text.
var fallbackPreview = slack.AttachmentPreview{
	ProductName: "Example",
	Text:        "Fallback only preview",
}

// threadPayload is the typed thread payload a producer submits: human
// and mapped-agent messages with microsecond timestamps, multiline text
// with a link and an inline code fence, and Work Object/plain/fallback
// attachment previews.
func threadPayload() slack.Payload {
	const multiline = "Hi <@U2>, see <https://example.com/doc|the doc> and run" + fence + "ps aux" + fence + "now"
	const readable = "Hi @Example Member, see <https://example.com/doc|the doc> and run" + fence + "ps aux" + fence + "now"
	return slack.Payload{
		Agents: map[string]string{"U3": "investigation-agent"},
		Messages: []slack.SourceMessage{
			{Ts: "1788873542.372739", User: "U1", Text: multiline, UserName: "Example Author", ReadableText: readable,
				Previews: []slack.AttachmentPreview{workObjectPreview, plainPreview}},
			{Ts: "1788873600.000100", User: "U2", Text: "done", UserName: "Example Member", ReadableText: "done",
				Previews: []slack.AttachmentPreview{fallbackPreview}},
			{Ts: "1788873700.000200", User: "U3", Text: "Node unhealthy.", UserName: "investigation-agent", ReadableText: "Node unhealthy."},
			{Ts: "1788873800.000300", User: "U4", Text: "Replacement started.", ReadableText: "Replacement started."},
		},
	}
}

// TestThreadPayloadScenario exercises the Slack integration end to end
// through the registry: typed payload validation, expansion with
// an interleaved agent message, output validation, grouping (a minimal
// stand-in for the host's grouping engine), record round-trips, rendering,
// and presentation.
func TestThreadPayloadScenario(t *testing.T) {
	agent := aiagent.NewMessageType()
	registry, err := content.NewRegistry([]content.ContentType{agent}, slack.ContentTypes(agent))
	testutil.NoErr(t, err)

	thread, err := registry.Lookup(slack.ThreadTypeName)
	testutil.NoErr(t, err)
	root := content.NewItem(thread, at("10:00"), slack.ThreadReference{URL: threadURL}, nil)
	reloadedRoot := testutil.RoundTripRecord(t, registry, root)
	if reloadedRoot.ContentType() != thread || !reloadedRoot.Timestamp().Equal(root.Timestamp()) {
		t.Fatalf("root metadata not restored: %#v", reloadedRoot)
	}

	// The typed input includes the per-payload agent mapping;
	// expansion validates it strictly.
	payload, err := json.Marshal(threadPayload())
	testutil.NoErr(t, err)
	members, err := expand(registry, reloadedRoot, payload)
	testutil.NoErr(t, err)
	if len(members) != 4 {
		t.Fatalf("expected 4 emitted members, got %d", len(members))
	}

	blocks := group(t, members)
	var markdown []string
	for _, block := range blocks {
		reloaded := testutil.RoundTripRecord(t, registry, block)
		body, err := reloaded.ContentType().RenderMarkdown(reloaded)
		testutil.NoErr(t, err)
		markdown = append(markdown, reloaded.ContentType().Name()+"\n"+body)
	}

	// The human conversation renders with author, full UTC timestamp,
	// source link, normalized text, and appended readable previews.
	first := markdown[0]
	for _, want := range []string{
		"- **Example Author** · 2026-09-08 13:19:02 UTC · " +
			"[source](https://workspace.example.test/archives/C0EXAMPLE/p1788873542372739)  \n  Hi",
		"Hi @Example Member, see [the doc](https://example.com/doc) and run\n" +
			"  ```\n" +
			"  ps aux\n" +
			"  ```\n" +
			"  now",
		"  > Attachment: [\\[#123456\\] Example critical incident (1)]" +
			"(https://service.example.test/incidents/I0EXAMPLE)\n  >\n  > **Product:** Example Service\n",
		"  > **Status:** Resolved\n",
		"  > **Created:** 2026-09-08 13:03:43 UTC\n",
		"  > Attachment: [Classic unfurl](https://example.com/doc)\n",
		"- **Example Member** · 2026-09-08 13:20:00 UTC · " +
			"[source](https://workspace.example.test/archives/C0EXAMPLE/p1788873600000100)",
		"  done\n\n  > Attachment: **Example**\n  >\n  > Fallback only preview\n",
	} {
		if !strings.Contains(first, want) {
			t.Fatalf("conversation markdown missing %q:\n%s", want, first)
		}
	}
	want := []string{
		markdown[0],
		"AIAgent/Message\nNode unhealthy.",
		"Slack/Conversation\n",
	}
	if !strings.HasPrefix(markdown[2], want[2]) || markdown[1] != want[1] {
		t.Fatalf("unexpected rendering:\n%s", strings.Join(markdown, "\n---\n"))
	}
	if !strings.Contains(markdown[2], "- **U4** · 2026-09-08 13:23:20 UTC · [source](https://workspace.example.test/archives/C0EXAMPLE/p1788873800000300)  \n  Replacement started.") {
		t.Fatalf("unexpected trailing conversation:\n%s", markdown[2])
	}

	// The mapped agent message is a standalone AIAgent/Message record
	// with the source link and Slack identity metadata.
	agentItem, err := content.KeyedItemView[aiagent.Message](blocks[1])
	testutil.NoErr(t, err)
	if agentItem.Key() != slack.MessageKey("1788873700.000200") ||
		agentItem.ContentValue.Agent != "investigation-agent" ||
		agentItem.ContentValue.URL != "https://workspace.example.test/archives/C0EXAMPLE/p1788873700000200" ||
		agentItem.ContentValue.Extras["slack_user_id"] != "U3" ||
		agentItem.ContentValue.Extras["slack_ts"] != "1788873700.000200" {
		t.Fatalf("unexpected agent record: %#v", agentItem)
	}

	// Human messages keep the canonical body separate from structured,
	// URL-keyed attachments; previews without a URL stay in the body.
	firstView, err := content.CollectionView[slack.Message](blocks[0])
	testutil.NoErr(t, err)
	human := firstView.Items[0].ContentValue
	if strings.Contains(human.Body, "Attachment") || len(human.Attachments) != 2 ||
		human.Attachments[0].Key != slack.AttachmentKey("https://service.example.test/incidents/I0EXAMPLE") ||
		human.Attachments[1].Link != "[Classic unfurl](https://example.com/doc)" ||
		human.Attachments[1].Details != "**Product:** Example\n\nA classic link preview\n\n**Kind:** doc" {
		t.Fatalf("unexpected structured message: %#v", human)
	}
	if fallback := firstView.Items[1].ContentValue; len(fallback.Attachments) != 0 ||
		fallback.Body != "done\n\n> Attachment: **Example**\n>\n> Fallback only preview" {
		t.Fatalf("unexpected unlinked preview: %#v", fallback)
	}

	// Regroup the first conversation from stored constituents without the
	// original payload: dropping the first member moves the anchor.
	conversation := blocks[0].(content.GroupableRecord)
	rest, err := conversation.ContentType().(content.GroupableContentType).NewCollection(conversation.KeyedItems()[1:], conversation.Annotations())
	testutil.NoErr(t, err)
	if conversation.Key() != slack.MessageKey("1788873542.372739") ||
		rest.Key() != slack.MessageKey("1788873600.000100") ||
		!rest.Timestamp().Equal(time.Unix(1788873600, 100000).UTC()) {
		t.Fatalf("unexpected anchors: %s -> %s", conversation.Key(), rest.Key())
	}
	if len(conversation.KeyedItems()) != 2 {
		t.Fatal("regrouping modified the original collection")
	}

	presentation, err := conversation.ContentType().(content.Presenter).Present(conversation)
	testutil.NoErr(t, err)
	presentation, err = presentation.WithoutSources()
	testutil.NoErr(t, err)
	if len(presentation.Cards) != 1 || len(presentation.Cards[0].Fields) != 0 {
		t.Fatalf("unexpected presentation: %#v", presentation)
	}
	cardMarkdown := presentation.Cards[0].Markdown
	for _, want := range []string{
		"  - [\\[#123456\\] Example critical incident (1)](https://service.example.test/incidents/I0EXAMPLE)",
		"  - [Classic unfurl](https://example.com/doc)",
	} {
		if !strings.Contains(cardMarkdown, want) {
			t.Fatalf("presentation missing attachment link %q:\n%s", want, cardMarkdown)
		}
	}
	for _, unwanted := range []string{"Attachment: [", "**Status:**", "**Created:**", "**Updated:**", "**Product:**"} {
		if strings.Contains(cardMarkdown, unwanted) {
			t.Fatalf("presentation contains attachment metadata %q:\n%s", unwanted, cardMarkdown)
		}
	}

	// A generated (keyed) thread reference keeps its key through expansion.
	generated := content.NewKeyedItem(thread, "investigation-thread", at("10:00"), slack.ThreadReference{URL: threadURL}, nil)
	if _, err := expand(registry, testutil.RoundTripRecord(t, registry, generated), payload); err != nil {
		t.Fatal(err)
	}

	// Agent records must use the registered AIAgent/Message instance.
	unwired, err := content.NewRegistry(aiagent.ContentTypes(), slack.ContentTypes(aiagent.NewMessageType()))
	testutil.NoErr(t, err)
	thread, err = unwired.Lookup(slack.ThreadTypeName)
	testutil.NoErr(t, err)
	root = content.NewItem(thread, at("10:00"), slack.ThreadReference{URL: threadURL}, nil)
	if _, err := expand(unwired, root, payload); err == nil {
		t.Fatal("expected an unregistered emitted type instance to be rejected")
	}
}

// TestConversationMessageLineBreaks keeps each body below its header, with
// or without a source link, while preserving multiline text and grouping.
func TestConversationMessageLineBreaks(t *testing.T) {
	conversation := slack.NewConversationType()
	collection, err := conversation.NewCollection([]content.KeyedRecord{
		content.NewKeyedItem(conversation, "first", at("10:00"), slack.Message{
			Author: "Alice", Body: "First line\nSecond line", URL: threadURL,
		}, nil),

		content.NewKeyedItem(conversation, "second", at("10:01"), slack.Message{
			Author: "Bob", Body: "Reply without a source link",
		}, nil),
	}, nil)
	testutil.NoErr(t, err)
	want := "- **Alice** · 2026-10-25 10:00:00 UTC · [source](" + threadURL + ")  \n" +
		"  First line\n  Second line\n" +
		"- **Bob** · 2026-10-25 10:01:00 UTC  \n" +
		"  Reply without a source link\n"
	markdown, err := conversation.RenderMarkdown(collection)
	testutil.NoErr(t, err)
	if markdown != want {
		t.Fatalf("conversation markdown: got %q, want %q", markdown, want)
	}
	presentation, err := conversation.Present(collection)
	testutil.NoErr(t, err)
	presentation, err = presentation.WithoutSources()
	testutil.NoErr(t, err)
	if len(presentation.Cards) != 1 || presentation.Cards[0].Markdown != want {
		t.Fatalf("unexpected presentation: %#v", presentation)
	}
}

// TestThreadPayloadEdges covers the focused rejection and fallback cases:
// malformed and duplicate timestamps, invalid thread references, explicit
// empty payloads, missing message arrays, unreadable-message fallback,
// and invalid agent mappings.
func TestThreadPayloadEdges(t *testing.T) {
	agent := aiagent.NewMessageType()
	registry, err := content.NewRegistry([]content.ContentType{agent}, slack.ContentTypes(agent))
	testutil.NoErr(t, err)
	thread, err := registry.Lookup(slack.ThreadTypeName)
	testutil.NoErr(t, err)
	threadType := slack.ContentTypes(agent)[0].(*slack.ThreadType)
	root := content.NewItem(thread, at("10:00"), slack.ThreadReference{URL: threadURL}, nil)
	makePayload := func(messages ...slack.SourceMessage) json.RawMessage {
		payload, err := json.Marshal(slack.Payload{Messages: messages})
		testutil.NoErr(t, err)
		return payload
	}

	// An explicit empty payload is valid and means no desired children.
	members, err := expand(registry, root, json.RawMessage(`{"messages":[]}`))
	testutil.NoErr(t, err)
	if len(members) != 0 {
		t.Fatalf("expected no members, got %d", len(members))
	}

	// Missing and null message arrays are errors, not empty payloads.
	for _, payload := range []json.RawMessage{json.RawMessage(`{}`), json.RawMessage(`{"messages":null}`)} {
		_, err = expand(registry, root, payload)
		expectField(t, err, content.StagePayload, "messages")
	}

	// Malformed and duplicate timestamps are rejected with the offending
	// message location.
	_, err = expand(registry, root, makePayload(slack.SourceMessage{Ts: "yesterday"}))
	expectField(t, err, content.StagePayload, "messages.0.ts")
	_, err = expand(registry, root, makePayload(
		slack.SourceMessage{Ts: "1788873542.000000"},
		slack.SourceMessage{Ts: "1788873542.000000"},
	))
	expectField(t, err, content.StagePayload, "messages.1.ts")

	// Invalid thread references are rejected through the content schema
	// and by the expander itself.
	_, err = registry.DecodeRecord(slack.ThreadTypeName, json.RawMessage(
		`{"timestamp":"2026-10-25T10:00:00Z","content":{"url":"https://workspace.example.test/x"}}`))
	expectField(t, err, content.StageContent, "url")
	_, err = threadType.Expand(context.Background(),
		content.NewItem(thread, at("10:00"), slack.ThreadReference{URL: "https://workspace.example.test/x"}, nil),
		makePayload())
	expectField(t, err, content.StageContent, "url")

	// An entirely unreadable message keeps its identity with a visible
	// placeholder instead of failing the payload.
	members, err = expand(registry, root, makePayload(slack.SourceMessage{Ts: "1788873542.000000"}))
	testutil.NoErr(t, err)
	if len(members) != 1 {
		t.Fatalf("expected 1 member, got %d", len(members))
	}
	view, err := content.KeyedItemView[slack.Message](members[0])
	testutil.NoErr(t, err)
	if view.ContentValue.Author != "Unknown author" || view.ContentValue.Body != "No readable message content" {
		t.Fatalf("unexpected fallback content: %#v", view.ContentValue)
	}

	// Blank agent-map keys and values are rejected.
	_, err = expand(registry, root, json.RawMessage(`{"messages":[],"agents":{"U1":" "}}`))
	expectField(t, err, content.StagePayload, "agents.U1")
}

// TestThreadValidation checks the runtime schema boundaries with the Slack
// and agent types: actionable failures on raw input and cross-extension
// output, and open nested extras.
func TestThreadValidation(t *testing.T) {
	agent := aiagent.NewMessageType()
	registry, err := content.NewRegistry([]content.ContentType{agent}, slack.ContentTypes(agent))
	testutil.NoErr(t, err)
	thread, err := registry.Lookup(slack.ThreadTypeName)
	testutil.NoErr(t, err)
	root := content.NewItem(thread, at("10:00"), slack.ThreadReference{URL: threadURL}, nil)

	// Nested unknown payload fields are rejected before invocation.
	payload := json.RawMessage(`{"messages":[{"ts":"1788873542.000000","text":"b","channel":"C1"}]}`)
	_, err = expand(registry, root, payload)
	expectField(t, err, content.StagePayload, "messages.0.channel")

	// Unknown stored fields do not disappear through Go decoding.
	_, err = registry.DecodeRecord(slack.ThreadTypeName, json.RawMessage(
		`{"timestamp":"2026-10-25T10:00:00Z","content":{"url":"`+threadURL+`","channel":"C1"}}`))
	expectField(t, err, content.StageContent, "channel")

	// Arbitrary nested metadata is allowed inside declared extras.
	_, err = registry.DecodeRecord(aiagent.MessageTypeName, json.RawMessage(`{"timestamp":"2026-10-25T10:00:00Z","key":"k","content":{"agent":"a","text":"b","extras":{"slack":{"ids":[1,"2"],"thread":{"ts":"1.2"}}}}}`))
	testutil.NoErr(t, err)

	// Cross-extension output with the wrong inner value is rejected with
	// its emitted location.
	result := content.ExpansionResult{Record: root, Blocks: []content.EmittedBlock{
		{Record: content.NewKeyedItem(agent, "k", at("10:00"), slack.Message{Author: "a", Body: "b"}, nil)},
	}}
	err = registry.ValidateExpansion(root, result)
	validation := expectField(t, err, content.StageContent, "")
	if validation.ContentType != aiagent.MessageTypeName || validation.Location.String() != "block 0" {
		t.Fatalf("unexpected location: %v", validation)
	}
}

// TestThreadTimestamp covers the payload-inferred primary timestamp: the
// earliest message of each non-empty payload (unordered, fractional,
// agent messages included) is authoritative, empty payloads keep the
// current timestamp, the input is unchanged, and explicit content
// timestamps are rejected.
func TestThreadTimestamp(t *testing.T) {
	agent := aiagent.NewMessageType()
	registry, err := content.NewRegistry([]content.ContentType{agent}, slack.ContentTypes(agent))
	testutil.NoErr(t, err)
	thread, err := registry.Lookup(slack.ThreadTypeName)
	testutil.NoErr(t, err)
	expander := thread.(content.Expander)
	primary := func(existing content.Record, payload string) content.Record {
		t.Helper()
		result, err := expander.Expand(context.Background(), existing, json.RawMessage(payload))
		testutil.NoErr(t, err)
		testutil.NoErr(t, registry.ValidateExpansion(existing, result))
		return result.Record
	}

	// The minimum wins regardless of array order, including the mapped
	// agent message, with microsecond precision; type, key, and content
	// are kept and the input is not mutated.
	existing := content.NewKeyedItem(thread, "investigation-thread", at("10:00"), slack.ThreadReference{URL: threadURL}, nil)
	got := primary(existing, `{"agents":{"U3":"a"},"messages":[
		{"ts":"1788873600.000100","user":"U1","text":"reply"},
		{"ts":"1788873542.372739","user":"U3","text":"parent"}]}`)
	want := time.Unix(1788873542, 372739000).UTC()
	view, err := content.KeyedItemView[slack.ThreadReference](got)
	testutil.NoErr(t, err)
	if !got.Timestamp().Equal(want) || got.ContentType() != thread || view.Key() != "investigation-thread" ||
		view.ContentValue.URL != threadURL || !existing.Timestamp().Equal(at("10:00")) {
		t.Fatalf("unexpected primary %#v (timestamp %v)", got, got.Timestamp())
	}

	// Refreshes are authoritative: a payload without the parent moves the
	// timestamp later; a later payload with an earlier message moves it back.
	got = primary(got, `{"messages":[{"ts":"1788873600.000100","text":"reply"}]}`)
	if want := time.Unix(1788873600, 100000).UTC(); !got.Timestamp().Equal(want) {
		t.Fatalf("timestamp %v, want %v", got.Timestamp(), want)
	}
	got = primary(got, `{"messages":[{"ts":"1788873500.000001","text":"earlier"}]}`)
	if want := time.Unix(1788873500, 1000).UTC(); !got.Timestamp().Equal(want) {
		t.Fatalf("timestamp %v, want %v", got.Timestamp(), want)
	}

	// An empty payload keeps the current timestamp.
	if empty := primary(got, `{"messages":[]}`); !empty.Timestamp().Equal(got.Timestamp()) {
		t.Fatalf("empty payload changed the timestamp to %v", empty.Timestamp())
	}

	// The explicit content timestamp is no longer part of the schema.
	_, err = registry.DecodeContent(slack.ThreadTypeName,
		json.RawMessage(`{"url":"`+threadURL+`","timestamp":"2026-09-08T13:03:43Z"}`))
	expectField(t, err, content.StageContent, "timestamp")
}

// expand runs the host sequence around a direct expander invocation:
// validate the existing record and the payload, invoke the expander, then
// check the result. It returns the emitted constituents.
func expand(registry *content.Registry, existing content.Record, payload json.RawMessage) ([]content.KeyedRecord, error) {
	if err := registry.ValidateRecord(existing); err != nil {
		return nil, err
	}
	name := existing.ContentType().Name()
	if err := registry.ValidatePayload(name, payload); err != nil {
		return nil, err
	}
	expander, err := registry.Lookup(name)
	if err != nil {
		return nil, err
	}
	result, err := expander.(content.Expander).Expand(context.Background(), existing, payload)
	if err != nil {
		return nil, err
	}
	if err := registry.ValidateExpansion(existing, result); err != nil {
		return nil, err
	}
	return result.Members(), nil
}

// expectField asserts a structured validation error of the given stage
// that reports path among its field errors (any field when path is empty).
func expectField(t *testing.T, err error, stage content.ValidationStage, path string) *content.ValidationError {
	t.Helper()
	var validation *content.ValidationError
	if !errors.As(err, &validation) || validation.Stage != stage || len(validation.Fields) == 0 {
		t.Fatalf("expected a %s validation error, got %v", stage, err)
	}
	t.Log(validation)
	for _, field := range validation.Fields {
		if path == "" || field.Path == path {
			return validation
		}
	}
	t.Fatalf("expected field %q in %v", path, validation)
	return nil
}

// group orders constituents chronologically and groups adjacent members of
// the same groupable type. It is a test stand-in, not the host algorithm.
func group(t *testing.T, members []content.KeyedRecord) []content.KeyedRecord {
	t.Helper()
	sort.SliceStable(members, func(i, j int) bool { return members[i].Timestamp().Before(members[j].Timestamp()) })
	var groups [][]content.KeyedRecord
	for _, member := range members {
		_, groupable := member.ContentType().(content.GroupableContentType)
		if n := len(groups); groupable && n > 0 && groups[n-1][0].ContentType() == member.ContentType() {
			groups[n-1] = append(groups[n-1], member)
			continue
		}
		groups = append(groups, []content.KeyedRecord{member})
	}
	var blocks []content.KeyedRecord
	for _, items := range groups {
		if groupable, ok := items[0].ContentType().(content.GroupableContentType); ok {
			collection, err := groupable.NewCollection(items, nil)
			testutil.NoErr(t, err)
			blocks = append(blocks, collection)
			continue
		}
		blocks = append(blocks, items[0])
	}
	return blocks
}

func at(clock string) time.Time {
	value, err := time.Parse(time.RFC3339, "2026-10-25T"+clock+":00Z")
	if err != nil {
		panic(err)
	}
	return value
}
