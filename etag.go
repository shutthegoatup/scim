package scim

import (
	"net/http"
	"strings"
)

// IfMatch is a request's condition on the version of the resource it changes, from an
// If-Match header or a bulk operation's version. The zero IfMatch sets no condition.
type IfMatch struct {
	tags string
}

// Check returns an error, for the client, unless a resource whose meta.version is version
// meets the condition.
func (m IfMatch) Check(version string) error {
	if m.tags == "" || matchTag(m.tags, etag(version)) {
		return nil
	}
	return &Error{Status: http.StatusPreconditionFailed, Detail: "The resource has changed: its version is not the one in the request"}
}

// etag makes a version that is not an entity tag already into a weak one.
func etag(version string) string {
	if version == "" {
		return ""
	}
	if t := strings.TrimPrefix(version, "W/"); len(t) >= 2 && t[0] == '"' && t[len(t)-1] == '"' {
		return version
	}
	return `W/"` + version + `"`
}

// matchTag reports whether tag is in a list from an If-Match or If-None-Match header. It
// compares weakly even for If-Match, since SCIM's examples use weak tags there.
func matchTag(list, tag string) bool {
	if strings.TrimSpace(list) == "*" {
		return true
	}
	if tag == "" {
		return false
	}
	tag = strings.TrimPrefix(tag, "W/")
	for list != "" {
		list = strings.TrimLeft(list, " \t,")
		list = strings.TrimPrefix(list, "W/")
		// Without its closing quote the rest is one malformed tag, which matches nothing.
		end := strings.IndexByte(strings.TrimPrefix(list, `"`), '"') + 2
		if len(list) < 2 || list[0] != '"' || end < 2 {
			return false
		}
		if list[:end] == tag {
			return true
		}
		list = list[end:]
	}
	return false
}
