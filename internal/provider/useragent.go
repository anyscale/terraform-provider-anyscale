package provider

import (
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"unicode/utf8"
)

const (
	userAgentProduct      = "terraform-provider-anyscale"
	frameworkModulePath   = "github.com/hashicorp/terraform-plugin-framework"
	appendUserAgentEnvVar = "TF_APPEND_USER_AGENT"

	// maxAppendedUserAgentLen bounds TF_APPEND_USER_AGENT after sanitising. The
	// value rides on every request; keeping it small keeps the header well
	// inside any intermediary's limit, and a stray very long value cannot bloat
	// every request.
	maxAppendedUserAgentLen = 256
)

// frameworkVersion is the terraform-plugin-framework version this binary was
// built against, read from the compiled-in build info so it needs no ldflags.
var frameworkVersion = sync.OnceValue(func() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	for _, dep := range info.Deps {
		if dep.Path != frameworkModulePath {
			continue
		}
		if dep.Replace != nil && dep.Replace.Version != "" {
			return strings.TrimPrefix(dep.Replace.Version, "v")
		}
		return strings.TrimPrefix(dep.Version, "v")
	}
	return "unknown"
})

// buildUserAgent returns the User-Agent every Anyscale API request carries:
//
//	Terraform/<core> terraform-provider-anyscale/<provider> (terraform-plugin-framework/<fw>; terraform/<core>)
//
// with the leading Terraform/<core> and the terraform/<core> comment both
// omitted when the caller has no Core version (a client built outside
// Configure), and a sanitised TF_APPEND_USER_AGENT appended when set.
//
// The generated part carries versions only: no organization, user, token or
// host. The appended part is whatever the user chose to send, capped and
// sanitised but otherwise passed through.
func buildUserAgent(providerVersion, terraformVersion string) string {
	if providerVersion == "" {
		providerVersion = "unknown"
	}
	comment := []string{"terraform-plugin-framework/" + frameworkVersion()}
	if terraformVersion != "" {
		comment = append(comment, "terraform/"+terraformVersion)
	}
	ua := userAgentProduct + "/" + providerVersion + " (" + strings.Join(comment, "; ") + ")"
	if terraformVersion != "" {
		ua = "Terraform/" + terraformVersion + " " + ua
	}
	if add := truncateUserAgentToken(sanitizeUserAgentToken(os.Getenv(appendUserAgentEnvVar))); add != "" {
		ua += " " + add
	}
	return ua
}

// sanitizeUserAgentToken maps control characters to spaces and collapses
// whitespace. Every request sets this value as a header, and Go's transport
// refuses a header value containing CR or LF, so an unsanitised
// TF_APPEND_USER_AGENT would fail every request rather than only mislabel it.
func sanitizeUserAgentToken(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// truncateUserAgentToken caps s at maxAppendedUserAgentLen bytes without
// splitting a UTF-8 sequence, and drops any trailing space the cut leaves.
func truncateUserAgentToken(s string) string {
	if len(s) <= maxAppendedUserAgentLen {
		return s
	}
	cut := maxAppendedUserAgentLen
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimRight(s[:cut], " ")
}
