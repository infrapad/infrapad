// Companion constraints for the generated schema/*_go_gen.cue
// definitions, unified during schema assembly (see server/README.md).

package pagerduty

// _url is an absolute HTTP(S) URL with a host; the hostname is not fixed.
_url: string & =~"^(?i)https?://[^/\\s][^\\s]*$"

// _nonblank is a string with at least one non-space character.
_nonblank: string & =~"\\S"

#Incident: {
	id:  _nonblank
	url: _url
	// Omitted before the first successful payload submission; nonblank afterward.
	text?: _nonblank
}

#TimelineEntry: {
	author:      _nonblank
	kind:        #TimelineKindNote | #TimelineKindLogEntry
	entry_type?: _nonblank
	url:         _url
}

#SourceIncident: {
	id:  _nonblank
	url: _url
}

#SourceAlert: id: _nonblank
// _identityKey is the shared identity-key alphabet (content.IdentityKeyPattern);
// note and log-entry IDs are embedded in generated member keys.
_identityKey: string & =~"^[A-Za-z0-9._:-]+$"

#SourceNote: id:     _nonblank & _identityKey
#SourceLogEntry: id: _nonblank & _identityKey
