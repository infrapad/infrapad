package slack

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/infrapad/infrapad/server/pkg/content"
)

// ConversationType implements Slack/Conversation, a groupable type whose
// records are host-selected collections of keyed Slack messages.
type ConversationType struct {
	content.TypedMarkdownRenderer[content.GroupableCollection[Message]]
}

func NewConversationType() *ConversationType {
	return &ConversationType{TypedMarkdownRenderer: content.CollectionMarkdown(renderConversation)}
}

func (*ConversationType) Name() string { return ConversationTypeName }

// ContentSchema describes a single message, not the collection.
func (*ConversationType) ContentSchema() content.Schema {
	return content.Schema{Source: schemaCUE, Definition: "#Message"}
}

// DecodeJSON reads legacy messages, which stored the body with appended
// attachment previews in "text", as Body verbatim without extracting
// attachments; a later payload refresh produces the structured form.
func (*ConversationType) DecodeJSON(data json.RawMessage) (content.Content, error) {
	var stored struct {
		Message
		Text string `json:"text"`
	}
	if err := json.Unmarshal(data, &stored); err != nil {
		return nil, err
	}
	message := stored.Message
	if stored.Text != "" {
		if message.Body != "" || len(message.Attachments) > 0 {
			return nil, fmt.Errorf("legacy text cannot be combined with body or attachments")
		}
		message.Body = stored.Text
	}
	return message, nil
}

func (t *ConversationType) NewCollection(items []content.KeyedRecord, annotations []content.Annotation) (content.GroupableRecord, error) {
	return content.NewCollection[Message](t, items, annotations)
}

// conversationTimestampFormat is the full UTC event timestamp rendered in
// each conversation member header.
const conversationTimestampFormat = "2006-01-02 15:04:05 MST"

// Present maps each message as a whole-member source wrapping its
// header (omitted for consecutive messages of one author), the exact
// canonical body (/items/@key/content/body), and atomic attachments
// (/items/@key/content/attachments/@attachment-key) shown by their links.
func (*ConversationType) Present(record content.Record) (content.Presentation, error) {
	collection, err := content.CollectionView[Message](record)
	if err != nil {
		return content.Presentation{}, err
	}
	markdown, err := renderConversationMarkdown(record, collection, true)
	if err != nil {
		return content.Presentation{}, err
	}
	return content.Presentation{Cards: []content.Card{{
		Title:    "Slack conversation",
		Markdown: markdown,
	}}}, nil
}

// renderConversation preserves each message's attribution in Markdown exports.
func renderConversation(collection content.GroupableCollection[Message]) (string, error) {
	return renderConversationMarkdown(nil, collection, false)
}

// renderConversationMarkdown groups consecutive authors and shows only
// attachment links for display. Exports retain the complete attachment
// details. Presentations map the canonical bodies with their complete-source
// fingerprints; record is then the exact record being presented.
func renderConversationMarkdown(record content.Record, collection content.GroupableCollection[Message], forPresentation bool) (string, error) {
	var out strings.Builder
	for i, item := range collection.Items {
		message := item.ContentValue
		var member strings.Builder
		if forPresentation && i > 0 && sameConversationAuthor(collection.Items[i-1].ContentValue, message) {
			member.WriteString("\n")
		} else {
			header := fmt.Sprintf("- **%s** · %s", message.Author, item.Timestamp().UTC().Format(conversationTimestampFormat))
			if message.URL != "" {
				header += fmt.Sprintf(" · [source](%s)", message.URL)
			}
			member.WriteString(header)
			// A soft newline is collapsed into a space by Markdown renderers.
			member.WriteString("  \n")
		}
		body := messageMarkdown(message.Body, message.Attachments)
		if forPresentation {
			var err error
			body, err = presentMessage(record, item.Key(), message)
			if err != nil {
				return "", err
			}
		}
		for _, line := range strings.Split(body, "\n") {
			if line != "" {
				member.WriteString("  ")
				member.WriteString(line)
			}
			member.WriteString("\n")
		}
		if forPresentation {
			out.WriteString(content.Source(content.MemberPath(item.Key())).Inline(member.String()))
		} else {
			out.WriteString(member.String())
		}
	}
	return out.String(), nil
}

// presentMessage composes the canonical body with a compact list of
// attachment links, omitting attachment details. The body carries its
// complete-source fingerprint; attachment links stay atomic mappings without
// one (they display only the link, not the complete unit).
func presentMessage(record content.Record, key string, message Message) (string, error) {
	var parts []string
	if message.Body != "" {
		body, err := content.TextSource(record, content.MemberContentPath(key, content.FieldSegment("body"))).Inline(message.Body)
		if err != nil {
			return "", err
		}
		parts = append(parts, body)
	}
	if len(message.Attachments) > 0 {
		links := make([]string, len(message.Attachments))
		for i, attachment := range message.Attachments {
			path := content.MemberContentPath(key, content.FieldSegment("attachments"), content.KeySegment(attachment.Key))
			links[i] = "- " + content.AtomicSource(path).Inline(attachment.Link)
		}
		parts = append(parts, strings.Join(links, "\n"))
	}
	return strings.Join(parts, "\n\n"), nil
}

// Prefer Slack identity over display names so users with the same name are
// not merged. Older records without identity metadata fall back to the name.
func sameConversationAuthor(previous, current Message) bool {
	previousID, _ := previous.Extras["slack_user_id"].(string)
	currentID, _ := current.Extras["slack_user_id"].(string)
	if previousID != "" || currentID != "" {
		return previousID != "" && previousID == currentID
	}
	return previous.Author != "" && previous.Author != "Unknown author" && previous.Author == current.Author
}
