# Writing content extensions

This guide is for developers who add a new content type to the InfraPad
server. It describes the contracts in `server/pkg/content` and uses the
built-in extensions as examples:

| Package | Types | Shows |
|---------|-------|-------|
| `server/pkg/extensions/core` | `Core/Markdown` | Ordinary editable block: body and header editing. |
| `server/pkg/extensions/prometheus` | `Prometheus/AlertsMatcher`, `Prometheus/TimeSeriesChart` | AlertsMatcher is a structured header-only block with an empty body and an expander without children that stores submitted `query_results` in the primary record only. TimeSeriesChart (like `Loki/Logs`) stores a query with an optional results snapshot uploaded through ordinary block writes, with an editable Markdown `text` description body (`MarkdownUpdater`), semantic validation (`ContentValidator`) and in-place result refreshes (`RevisionPolicy`). |
| `server/pkg/extensions/aiagent` | `AIAgent/Message` | Shared type emitted by other extensions, presentation, companion schema constraints. |
| `server/pkg/extensions/slack` | `Slack/Thread`, `Slack/Conversation` | Expandable primary with a transient payload, a groupable type, and output of another extension's type. |
| `server/pkg/extensions/pagerduty` | `PagerDuty/Incident`, `PagerDuty/Timeline` | Read-only generated Markdown `text` body, header reference locked after enrichment, open JSON inside a strict payload; emits the registered `Prometheus/AlertsMatcher` type (injected via `ContentTypes(matcherType)`). |
| `server/pkg/extensions/cora` | `Cora/Report` | Minimal expandable reference emitting one shared `AIAgent/Message` per payload (injected via `ContentTypes(agentType)`), source timestamp applied to the primary, header reference immutable after creation. |

This guide is for changing the InfraPad server itself. If you're writing an external
producer that submits content to a running server through its
REST API, see [content-producers.md](content-producers.md) instead. For the
Markdown representation, see [markdown-format.md](markdown-format.md).

## Who owns what

An extension owns:

- **Inner content**: a plain Go struct per type (e.g. `aiagent.Message`),
  encoded with ordinary JSON tags. It has no host-owned keys or block
  metadata; a type may define its own timestamp field.
- **Transient payload types** for expandable types (e.g. `slack.Payload`).
  Payloads are validated, passed to the extension, and then discarded. They
  are never stored.
- **Schemas** generated from those Go types, plus optional handwritten
  constraints.
- **Behavior**: Markdown rendering, optional Markdown editing, optional
  presentation, and expansion into generated output.

The host (the server) owns the **record** around the content:

- Block numbers, revisions, authors, and the `parent` relationship
  (provenance).
- Event timestamps, which order the document chronologically. Ordinary
  blocks default to their creation time; types implementing
  `content.EventTimestamper` derive them from content.
- Generated keys, which are stable identities scoped to the generating
  parent, and the membership of grouped blocks. Keys use the shared
  identity-key alphabet `[A-Za-z0-9._:-]+` (`content.IdentityKeyPattern`),
  also required for extension-owned identity keys such as Slack attachment
  keys, so keys embed verbatim in source paths.
- Annotations (highlight/hide), stored in the record envelopes beside the
  content, never inside it (see [Annotations](#annotations-and-source-aware-presentation)).
- Validation, reconciliation of generated output, ownership rules (generated
  blocks can't be edited directly), Markdown framing, and API transport.

Extensions never see or produce the stored record envelope. They work with
`content.Record` values through the helpers in `server/pkg/content/codec.go`
(`ItemView`, `CollectionView`, `WithContent`, `NewItem`, `NewKeyedItem`,
`NewCollection`). `NewItem(ct, ts, value, annotations)`,
`NewKeyedItem(ct, key, ts, value, annotations)`, and
`NewCollection(ct, members, annotations)` take envelope annotations explicitly:
pass `nil` for new records, or the existing annotations when copying a record.
`GroupableContentType.NewCollection(members, annotations)` follows the same
convention; member annotations are preserved from the supplied members,
independently of collection-envelope annotations.

## The `ContentType` contract

Every type implements `content.ContentType`
(`server/pkg/content/content_type.go`):

```go
type ContentType interface {
	Name() string                                // canonical "Namespace/Name"
	ContentSchema() Schema                       // CUE artifact + definition selector
	DecodeJSON(json.RawMessage) (Content, error) // usually content.DecodeContent[T]
	RenderMarkdown(Record) (string, error)       // Markdown body only
}
```

- `Name` must match `Namespace/Name` (letters and digits). Pick a namespace
  per extension (`Slack/...`).
- `ContentSchema` describes **one** inner content value, even for groupable
  types. Host metadata is never part of it.
- `RenderMarkdown` returns only the body. The host adds the directive, the
  structured header, and block separators. Embed
  `content.ItemMarkdown(render)` (individual records) or
  `content.CollectionMarkdown(render)` (groupable collections) instead of
  decoding records by hand.

`core.MarkdownType` is a complete minimal example.

## Optional capabilities

Implement these small interfaces only when the type needs them. The registry
checks for them with type assertions.

| Interface | Purpose | Example |
|-----------|---------|---------|
| `content.MarkdownHeader` | Project selected fields into the `yaml infrapad` header, and apply edited header fields. | `Core/Markdown`, `Prometheus/AlertsMatcher`, `Slack/Thread`… |
| `content.MarkdownUpdater` | Apply an edited Markdown body (`UpdateMarkdown(existing, body)`). | `Core/Markdown`, `AIAgent/Message`, `Prometheus/TimeSeriesChart`, `Loki/Logs` |
| `content.Presenter` | Fixed UI cards: title, Markdown, labeled fields, labeled links. | `AIAgent/Message`, `Slack/Trhead`… |
| `content.Expander` | Turn a transient payload into the complete desired generated output and/or updated primary state. | `Slack/Thread`, `Prometheus/AlertsMatcher` |
| `content.GroupableContentType` | Store multiple keyed items in one block that the host groups. | `Slack/Conversation` |
| `content.RevisionPolicy` | Decide whether an inner-content change creates a revision or replaces the latest revision in place. | `Prometheus/TimeSeriesChart`, `Loki/Logs`, `Test/Snapshot` (tests) |
| `content.ContentValidator` | Semantic checks of inner content that the schema cannot express (ordering, bounds, URL shapes), run on every write. | `Prometheus/TimeSeriesChart`, `Loki/Logs` |
| `content.EventTimestamper` | Select the event timestamp from validated content (e.g. a snapshot's explicit placement time) on public JSON/Markdown writes. | `Prometheus/TimeSeriesChart`, `Loki/Logs` |

### Markdown header and body

- The header is a **projection** that the extension chooses, not a dump of
  the record. Use `content.ItemMarkdownHeader(project, apply)` with a small
  header struct. `omitempty` fields are left out of the header, and edited
  headers are decoded strictly.
- Header updates replace the projected fields (omitted optional fields are
  removed). Body-owned fields and host metadata must be preserved.
- `UpdateMarkdown` receives only the body. It never sees the header and
  doesn't interpret YAML fences in the body. Return
  `content.WithContent(existing, newValue)` so that the type, timestamp, and
  key are preserved. Both header and body callbacks must also preserve
  annotations; changing or dropping them is rejected as invalid extension
  output, including introducing annotations on a new block's empty seed.
- Neither method may mutate `existing` argument.
- Without an updater, body edits are rejected (`UNSUPPORTED_EDIT`). Without a
  header capability, header edits are rejected. The alert matcher has an
  editable header but no body updater.
- Having these capabilities never makes generated blocks editable. The
  host's ownership policy rejects direct edits of any block with a parent.

#### The `text` field, Markdown bodies, and editing

- By convention, a type whose content has a Markdown body stores it in a
  `text` field (`Core/Markdown`, `AIAgent/Message`, `PagerDuty/Incident`).
  The host doesn't interpret `text`; it's an ordinary content field.
  `Slack/Conversation` messages instead keep a canonical Markdown `body`
  separate from structured `attachments` (URL-derived `key`, Markdown
  `link`, and `details`); legacy stored `text` is read as `body`.
- Keep body text out of the structured header: the header projects only
  structured fields (e.g. PagerDuty's `id`/`url`), the body carries `text`.
- Rendering still belongs to the extension: `RenderMarkdown` decides what
  the body is. Storing `text` doesn't make it editable by itself.
- Editing authority comes only from the capabilities above and the host
  ownership rules. `Core/Markdown` implements `MarkdownUpdater`;
  `PagerDuty/Incident` deliberately doesn't, because its `text` is a
  summary generated from the last payload and is replaced on refresh.
- A header updater may reject edits based on the current state. PagerDuty
  allows changing the `id`/`url` reference only while `text` is absent
  (before the first successful payload submission); afterward it accepts
  only an unchanged header, so Markdown round-trips still work. It implements
  `UpdateMarkdownHeader` itself, around `content.ItemMarkdownHeader`.

### Revision policy: in-place updates

By default every content change appends a block revision. A type storing
refreshable data (e.g. a query snapshot) can opt out for selected changes:

```go
type RevisionPolicy interface {
	ShouldCreateRevision(previous, next Record) (bool, error)
}
```

- Both arguments are complete, validated records of the type (including
  content hidden from Markdown). Don't mutate them.
- `true` appends a new revision. `false` stores `next` in the **latest**
  revision in place: revision number, author, and revision creation time
  stay unchanged. It never discards the change. An error rejects the whole
  mutation (nothing is written).
- The host decides first and consults the policy only for inner-content
  changes:
  - semantically equal records (`content.EqualRecords`) write nothing and
    the policy isn't called;
  - status/lifecycle changes (including deletion/restoration) and
    host-owned structural changes (event timestamps, keys,
    individual/collection shape, collection membership and order) always
    append revisions.
- It applies to every write path: direct JSON updates, Markdown edits,
  payload reconciliation of the primary record, and matched generated
  output. It never relaxes validation or ownership (generated blocks stay
  non-editable through public APIs).
- Earlier revisions are never rewritten: each keeps the last data stored
  before the next revision was created.
- Markdown stale-revision checks are unchanged. In-place refreshes don't
  advance the revision number, so header/body edits apply to the currently
  stored record (keep refreshed data unless the edit should clear it).

### Content-derived event timestamps

```go
type EventTimestamper interface {
	EventTimestamp(value Content) (time.Time, error)
}
```

- The host calls it on ordinary public writes (JSON creation/update,
  Markdown creation/edit) after validation and after checking submitted
  timestamp echoes against the stored record, then applies the result
  through `content.ApplyEventTimestamp`. The zero time requests the
  original block creation time (revision 1's `CreatedAt`, not the latest
  revision time). During creation the controller finalizes this fallback
  after insertion, using the actual stored creation time.
- Producers still can't assign timestamps directly; they only influence
  them through content.
- A changed timestamp is a structural change: it always creates a revision,
  even when the `RevisionPolicy` would refresh in place.
- `Loki/Logs` and `Prometheus/TimeSeriesChart` support an optional RFC3339
  `content.timestamp`: **explicit timestamp → original server creation time**.
  Query bounds and results never infer placement.
  The explicit timestamp may be outside the query window; entry/sample
  timestamps are unchanged. Other types retain their own timestamp rules.
- For example, an ordinary JSON write can submit
  `{"record":{"content":{"timestamp":"2026-11-13T12:00:00Z","query":{…}}}}`.
  This content field is separate from the read-only `record.timestamp`.
  In Markdown, set `timestamp` inside the fenced `content:` header, not
  in the `::infrapad_block` directive.
- Keep `content.timestamp` in subsequent JSON refreshes to retain explicit
  placement. Omit it or set it to `null` to restore creation time (JSON and
  Markdown headers have replacement semantics). Markdown round-trips,
  title edits and query edits preserve it when present; only query edits
  clear results.
- Setting, changing or removing an explicit timestamp is metadata-worthy
  and creates a revision, even when the effective event time is unchanged.
  Results-only refreshes stay in place, with or without an explicit time.

### Presentation

`Present` returns a `content.Presentation` with fixed cards. The UI
sanitizes the Markdown and accepts only HTTP(S) and relative links. Don't
include host metadata such as timestamps or block numbers; the UI already
shows them. Types without `Presenter` are shown through their sanitized
Markdown body. If presentation fails, the UI also falls back to the Markdown
body.

### Annotations and source-aware presentation

Annotations are host-owned shared document state (`server/pkg/content/annotation.go`).
Collection envelopes carry whole-block annotations, members carry their
member/source annotations, and standalone records carry both. A segment has
a logical `id` (shared by all its segments), an `action` (`highlight` or
`hide`), and a target relative to its envelope: the whole envelope (no
`path`), a whole source (`path` such as `/content/attachments/@url:…`), or
a `range` of a source string (half-open UTF-8 byte offsets plus a
`sha256:` fingerprint of the complete string). Paths are key-aware: `/`
separates fields and `@key` selects array members by their `key`; array
positions are never used.

To make text annotatable, wrap mapped text inside the existing `Present`
implementation in `<infrapad-source path="…">` elements with record-rooted
paths (`content.Source(path).Inline(text)`, also for multiline Markdown).
There is one presentation interface and generation path. Extract markers
before Markdown parsing with `content.ParseSourceMarkup`; it recovers exact
leaf source strings by removing enclosing list indentation from continuation
lines, while preserving the layout in marker-free Markdown. Wrap whole members around
their header and fields to enable whole-item actions, and use
`content.AtomicSource` for units that are annotatable only as a whole
(Slack attachments shown by their link). Unmapped text (headings, generated
labels) isn't annotatable.

These markers are also the backend source contract: `content.ValidateAnnotations`
derives them once per candidate record from the same `Present` output (card
Markdown and field values) and enforces them. Whole-block annotations are
always eligible and never trigger presentation. Every other target, including
a whole member, needs a marker for that exact record-rooted path; mapping a
parent does not expose its descendants. An atomic source permits only its
whole unit: no ranges on it and no targets below it, even separately mapped
ones. Content writes remove segments that are not (or no longer) eligible
from the current revision (see below).
Presentation failures, malformed markers or paths, and contradictory
`atomic-annotation` declarations for one path fail validation of source
targets; types without `Presenter` expose no sources. Do not add separate
eligibility allowlists. Check the mapping in tests with
`testutil.SourceSpans`. The transport passes tagged presentations through
unchanged; the web UI extracts the markers (`ui/packages/ui/src/sourceMarkup.ts`)
and renders annotations through the shared Markdown pipeline, so presenters
must keep mapped text inside the card Markdown or field values.

Extensions never manage annotations. Direct content updates preserve them
through `WithContent`; Markdown callbacks must preserve them as host metadata
or the edit is rejected. Expansion/reconciliation carries annotations from
stored live state, ignoring annotations on returned records: members keep
theirs by key across regrouping, and a split copies a collection's whole-block
annotations (same IDs) to every fragment. Every annotation on the current
revision applies to its content: when a content write invalidates an inherited
segment (a changed range source, a disappeared target, or a target that is no
longer eligible), the host prunes it (`content.PruneAnnotations`) and appends a
new revision even if the `RevisionPolicy` asks for an in-place update, so the
previous revision keeps the segment with its evidence. Whole-source targets
survive content changes while they remain eligible and resolvable; ranges are
never relocated, and reverting content does not restore pruned segments.

### Expansion: generated output

Some content types are **references** to external content, such as a
`Slack/Thread` pointing at a Slack permalink. Their blocks store only the
reference. When a producer submits a transient payload for the reference
(a complete Slack thread), the server asks the type's `Expander` to
compute the **generated child blocks** that should exist for it: the
conversation and agent messages. This computation is *expansion*. Its output
is owned by the reference block and can't be edited directly. Refresh is achieved
by resubmitting a new payload. Expansion can cascade: if the output itself
contains another expandable reference, the host expands that too, using a
transient payload supplied with it. The host persists only the final records,
never the payloads.

An `Expander` declares a `PayloadSchema()` and implements:

```go
Expand(ctx, existing Record, payload json.RawMessage) (ExpansionResult, error)
```

- **Complete desired output.** Return every block that should exist for
  this payload, not a delta. The host compares it with the stored output.
  It keeps block numbers, revises only changed blocks, adds new blocks,
  deletes output that is no longer returned, and creates no revisions for
  identical submissions. An explicit empty result removes all generated
  output.
- **Stable keys.** Every emitted record is keyed
  (`content.NewKeyedItem(ct, key, ts, value, nil)`). Derive keys from source
  identities, for example `slack.MessageKey(ts)`. Keys must be unique within
  the generating parent.
- **Event timestamps.** Use the source event time. The host orders all
  blocks in the document by timestamp, so output from different integrations
  interleaves.
- **Grouping.** Groupable records are emitted as one collection
  (`NewCollection`). The emitted boundaries are only a suggestion: the host
  splits groups around interleaved content and preserves existing
  boundaries. A type can't be both groupable and an expander.
- **Cross-extension output.** Records of another extension's type are
  allowed. Use the instance registered in the registry: `slack.NewThreadType`
  receives the registered `*aiagent.MessageType`. Use `extras` for
  source-specific metadata (Slack emits `slack_ts`/`slack_user_id` in agent
  messages).
- **Downstream expansion.** An emitted record of an expandable type is
  expanded too, using `EmittedBlock.ExpansionPayload` as its transient
  payload. The host expands depth-first, rejects cycles and trees deeper
  than eight levels, and commits the whole tree atomically. See the
  test-only `Test/Ref` in `server/internal/testext`. PagerDuty forwards
  its optional `query_results` to the generated `Prometheus/AlertsMatcher`
  this way, reusing `prometheus.QueryResults` and its `Validate(path)`.
- **Primary state.** `ExpansionResult.Record` is the resulting primary
  record. Return `existing` when the primary doesn't change. An expander
  may emit no children and only update the primary:
  `Prometheus/AlertsMatcher` replaces its retained `query_results` (kept
  out of the Markdown header). Its header updater preserves them only
  while the labels matchers and incident bounds are unchanged.
- **Primary timestamps.** An expander may also move the primary's event
  timestamp (PagerDuty/Incident and Cora/Report do it on every valid
  payload, Slack/Thread on every non-empty one): return the updated record
  through `ExpansionResult.Record` rather than adding a host capability.
  Copy records with the shared helpers instead of rebuilding them:
  `content.WithContent(existing, value)` replaces the inner value while
  preserving type, timestamp, and key, and `content.WithTimestamp(existing,
  ts)` replaces the timestamp while preserving content and key. Neither
  mutates the input, and the host permits timestamp changes to the primary
  on reconciliation.
- **Errors.** Return `*content.ValidationError` (with `StagePayload` and
  field paths) for semantic payload problems that the schema can't express.
  Any error rejects the whole submission, and the document stays unchanged.

The extension doesn't persist anything, assign block numbers, or match
stored blocks. Reconciliation is entirely the host's job.

## Schemas and validation

The registry validates every payload and every inner content value against
the compiled CUE definitions, including output emitted by other
extensions. Unknown fields are rejected everywhere except inside an `extras`
field (`map[string]any`), which accepts arbitrary metadata. Host record
metadata is checked separately.

A `json.RawMessage` field generates CUE's `_` constraint, meaning “any
value”: an object, array, string, number, boolean, or null. Schema validation
still requires valid JSON, but imposes no structure on that field or its
nested values. PagerDuty uses this for transient alert `details`, whose
shape varies by integration. For example, `"details": {"custom": [1, "x"]}`
is allowed, but an unknown field alongside `details` in the alert is still
rejected. This exception applies only inside `details`; the surrounding
objects remain strict. Matcher code validates recognized detail formats
separately.

Schemas are generated from Go types (see [server/README.md](../server/README.md#extension-cue-schemas)):

- `<pkg>/schema/<name>_go_gen.cue`: raw `cue get go` output (generated).
- `<pkg>/schema/*_patch.cue`: optional handwritten constraints, such as
  nonblank strings or URL patterns. See `aiagent/schema/message_patch.cue`
  and `slack/schema/constraints_patch.cue`.
- `<pkg>/schema.cue`: the self-contained artifact embedded with
  `//go:embed schema.cue` (generated).

Reference definitions from Go with selectors, for example
`content.Schema{Source: schemaCUE, Definition: "#Message"}`.

Rules the schema can't express (ordering, cross-field bounds, URL shapes)
belong in `content.ContentValidator`:

```go
type ContentValidator interface {
	ValidateContent(value Content) []FieldError
}
```

`Registry.ValidateRecord` calls it after the schema accepts each inner value,
so it applies to every write path (JSON ingestion, Markdown header/body
edits and Markdown creation, expansion output) and reports field paths in
the content JSON layout. Decoding stored records doesn't call it, and it
doesn't depend on revision-policy invocation (creation never consults the
policy). Payload checks inside `Expand` remain the expander's job.

## Author checklist

1. Create `server/pkg/extensions/<name>` with the inner content Go types
   (plus payload types for expanders). Add `Extras map[string]any
   \`json:"extras,omitempty"\`` where unanticipated metadata is useful.
2. Implement `content.ContentType` and the capabilities you need. Expose a
   `ContentTypes(...) []content.ContentType` constructor.
3. Add the package to `INPUTS` in `server/scripts/extension-schemas.sh`, add
   optional `schema/*_patch.cue` constraints, and run
   `task server:extensions:schema:generate`. CI-style checks use
   `task server:extensions:schema:check`.
4. Embed `schema.cue` and return the selectors from `ContentSchema` (and
   `PayloadSchema`).
5. Register the types in the explicit registry in `server/cmd/start.go`
   (`content.NewRegistry(...)`). Registration fails at startup for invalid
   names, duplicates, groupable expanders, or schema selectors that don't
   resolve.
6. Verify through the registry in package tests: build a registry with your
   types (and any types you emit), then call `ValidatePayload`, `Expand`, and
   `ValidateExpansion`. Also check Markdown rendering and presentation. See
   `slack/slack_test.go` (`expand`) and `aiagent/aiagent_test.go`.
7. Rebuild and restart the server, then try the type through the REST API
   and Markdown workflow (see [content-producers.md](content-producers.md)).
   No CLI or UI changes are needed for types that use the existing
   presentation primitives.
