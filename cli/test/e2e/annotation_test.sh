#!/usr/bin/env bash
#
# E2E test for single-segment annotation operations via the infrapad CLI:
# create/list/edit/remove, annotation-only writes keeping content revision
# numbers, conflicts, and document-wide logical removal.
#
# Prerequisites: see incident_investigation_test.sh.
#
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
source "${SCRIPT_DIR}/_lib.sh"

echo "=== Annotation E2E Test ==="
echo ""

TEXT="alpha beta gamma"
FINGERPRINT="sha256:$(printf '%s' "$TEXT" | sha256sum | cut -d' ' -f1)"
range_segment() {
  local id="$1" start="$2" end="$3"
  echo "{\"id\":\"${id}\",\"action\":\"highlight\",\"path\":\"/content/text\",\"range\":{\"start\":${start},\"end\":${end},\"fingerprint\":\"${FINGERPRINT}\"}}"
}

echo "Setup: document with an AI message (revision 2) and a Markdown block"
DOC_ID=$(table_cell "$($CLI document create --title "Annotated handover" --namespace payments)" "ID")
$CLI block add --document "$DOC_ID" --type AIAgent/Message \
  --content '{"agent": "investigation-agent", "text": "alpha beta"}' > /dev/null
$CLI block update --document "$DOC_ID" --block-number 1 --type AIAgent/Message \
  --content "{\"agent\": \"investigation-agent\", \"text\": \"${TEXT}\"}" > /dev/null
$CLI block add --document "$DOC_ID" --type Core/Markdown \
  --content '{"text": "hypothesis: stale volume attachments"}' > /dev/null
echo ""

echo "Step 1: Create whole-block and range annotations"
$CLI annotation create --document "$DOC_ID" --block-number 1 \
  --annotation '{"id": "handover", "action": "highlight"}' > /dev/null
CREATE_OUT=$($CLI annotation create --document "$DOC_ID" --block-number 1 \
  --annotation "$(range_segment beta 6 10)")
echo "$CREATE_OUT"
assert_equals "first segment is the whole block" "$(table_cell "$CREATE_OUT" "ID" 1)" "handover"
assert_equals "second segment id" "$(table_cell "$CREATE_OUT" "ID" 2)" "beta"
assert_equals "second segment range" "$(table_cell "$CREATE_OUT" "RANGE" 2)" "6-10"
assert_equals "second segment path" "$(table_cell "$CREATE_OUT" "PATH" 2)" "/content/text"
echo ""

echo "Step 2: Annotation-only writes keep the content revision"
GET_OUT=$($CLI block get --document "$DOC_ID" --block-number 1)
assert_equals "block 1 stays at revision 2" "$(table_cell "$GET_OUT" "REV")" "2"
LIST_JSON=$($CLI annotation list -o json --document "$DOC_ID" --block-number 1)
assert_contains "list exposes the fingerprint" "$LIST_JSON" "$FINGERPRINT"
assert_contains "list exposes the location" "$LIST_JSON" '"block_number"'
echo ""

echo "Step 3: Strict validation rejects ineligible and stale targets"
BAD_OUT=$($CLI annotation create --document "$DOC_ID" --block-number 1 \
  --annotation '{"id": "agent", "action": "highlight", "path": "/content/agent"}' 2>&1) && BAD_RC=0 || BAD_RC=$?
assert_not_contains "ineligible target fails" "_${BAD_RC}_" "_0_"
assert_contains "ineligible target is invalid argument" "$BAD_OUT" "HTTP 400"
assert_contains "ineligible target reason" "$BAD_OUT" "INELIGIBLE_ANNOTATION_TARGET"
STALE_OUT=$($CLI annotation create --document "$DOC_ID" --block-number 1 \
  --annotation '{"id": "s", "action": "highlight", "path": "/content/text", "range": {"start": 0, "end": 5, "fingerprint": "sha256:0000000000000000000000000000000000000000000000000000000000000000"}}' 2>&1) && STALE_RC=0 || STALE_RC=$?
assert_not_contains "stale range fails" "_${STALE_RC}_" "_0_"
assert_contains "stale range conflicts" "$STALE_OUT" "HTTP 409"
echo ""

echo "Step 4: Edit the range with its expected stored value"
EDIT_OUT=$($CLI annotation edit --document "$DOC_ID" --block-number 1 \
  --expected "$(range_segment beta 6 10)" --annotation "$(range_segment beta 11 16)")
echo "$EDIT_OUT"
assert_equals "edited range" "$(table_cell "$EDIT_OUT" "RANGE" 2)" "11-16"
CONFLICT_OUT=$($CLI annotation edit --document "$DOC_ID" --block-number 1 \
  --expected "$(range_segment beta 6 10)" --annotation "$(range_segment beta 0 5)" 2>&1) && CONFLICT_RC=0 || CONFLICT_RC=$?
assert_not_contains "outdated expectation fails" "_${CONFLICT_RC}_" "_0_"
assert_contains "outdated expectation conflicts" "$CONFLICT_OUT" "HTTP 409"
assert_contains "outdated expectation reason" "$CONFLICT_OUT" "ANNOTATION_MISMATCH"
echo ""

echo "Step 5: Remove one segment"
REMOVE_OUT=$($CLI annotation remove --document "$DOC_ID" --block-number 1 \
  --expected "$(range_segment beta 11 16)")
echo "$REMOVE_OUT"
assert_not_contains "range segment removed" "$REMOVE_OUT" "beta"
assert_contains "whole-block segment kept" "$REMOVE_OUT" "handover"
echo ""

echo "Step 6: Logical removal across blocks"
SHARED_OUT=$($CLI annotation create --document "$DOC_ID" --block-number 2 \
  --annotation '{"id": "handover", "action": "highlight"}')
echo "$SHARED_OUT"
assert_equals "shared ID on block 2" "$(table_cell "$SHARED_OUT" "BLOCK" 2)" "2"
LOGICAL_OUT=$($CLI annotation remove --document "$DOC_ID" --id handover)
assert_equals "no segments remain" "$(table_data_rows "$LOGICAL_OUT")" ""
NOOP_OUT=$($CLI annotation remove --document "$DOC_ID" --id handover 2>&1) && NOOP_RC=0 || NOOP_RC=$?
assert_equals "removing an absent ID succeeds" "$NOOP_RC" "0"
assert_equals "block 1 still at revision 2" "$(table_cell "$($CLI block get --document "$DOC_ID" --block-number 1)" "REV")" "2"
assert_equals "block 2 still at revision 1" "$(table_cell "$($CLI block get --document "$DOC_ID" --block-number 2)" "REV")" "1"

print_summary
