package provider

import (
	"context"
	"regexp"
	"strings"

	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// Invitation IDs are treated as secrets, so they must not reach logs or error
// messages. Everything in this file redacts them without changing any other
// part of the request, log line or error.
const (
	redactedInvitationValue       = "[REDACTED]"
	organizationInvitationsPrefix = "/organization_invitations/"
)

// invitationIDPattern matches the ID prefix Anyscale gives invitations,
// including the underscore JSON-escaped as \u005f or \u005F, for values that
// arrive without a request path to take the id from (a response body naming
// another invitation, for example).
var invitationIDPattern = regexp.MustCompile(`orginv(?:\\u005[fF]|_)[A-Za-z0-9]+`)

// invitationIDInPath returns the invitation id segment of path, or "" when
// path names no invitation. The list path ends at the slash and has no id.
// The id is taken from the path as-is, so the exact-match redaction does not
// depend on the orginv_ prefix.
func invitationIDInPath(path string) string {
	i := strings.Index(path, organizationInvitationsPrefix)
	if i < 0 {
		return ""
	}
	rest := path[i+len(organizationInvitationsPrefix):]
	if j := strings.IndexAny(rest, "/?#"); j >= 0 {
		rest = rest[:j]
	}
	return rest
}

// redactInvitationPath replaces the segment after /organization_invitations/
// with [REDACTED], leaving the rest of the path intact.
func redactInvitationPath(path string) string {
	i := strings.Index(path, organizationInvitationsPrefix)
	if i < 0 {
		return path
	}
	start := i + len(organizationInvitationsPrefix)
	rest := path[start:]
	end := len(rest)
	if j := strings.IndexAny(rest, "/?#"); j >= 0 {
		end = j
	}
	if end == 0 {
		return path
	}
	return path[:start] + redactedInvitationValue + rest[end:]
}

// redactInvitationIDsInBody removes invitation ids from a response body. The
// id from requestPath is replaced literally whatever its format, then
// anything shaped like an Anyscale invitation id is replaced.
func redactInvitationIDsInBody(body, requestPath string) string {
	if id := invitationIDInPath(requestPath); id != "" {
		body = strings.ReplaceAll(body, id, redactedInvitationValue)
	}
	return invitationIDPattern.ReplaceAllString(body, redactedInvitationValue)
}

// RedactInvitationIDs replaces invitation ids in text with [REDACTED]. It is
// for logs and messages outside the provider that may quote a response body,
// such as sweepers and acceptance-test diagnostics.
func RedactInvitationIDs(text string) string {
	return invitationIDPattern.ReplaceAllString(text, redactedInvitationValue)
}

// RedactInvitationPath replaces an invitation id segment in a request path
// with [REDACTED].
func RedactInvitationPath(path string) string {
	return redactInvitationPath(path)
}

// maskInvitationLogs masks invitation ids in the logs a resource operation
// writes: the invitation_id and previous_invitation_id fields by key, and the
// orginv_ pattern in any message or field value.
func maskInvitationLogs(ctx context.Context) context.Context {
	ctx = tflog.MaskFieldValuesWithFieldKeys(ctx, "invitation_id", "previous_invitation_id")
	return tflog.MaskLogRegexes(ctx, invitationIDPattern)
}
