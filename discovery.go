package scim

import (
	"net/http"
	"slices"
	"strings"
)

const (
	serviceProviderConfigURN = "urn:ietf:params:scim:schemas:core:2.0:ServiceProviderConfig"
	resourceTypeURN          = "urn:ietf:params:scim:schemas:core:2.0:ResourceType"
	schemaURN                = "urn:ietf:params:scim:schemas:core:2.0:Schema"
)

// AuthenticationScheme tells clients of a way to authenticate. See RFC 7643 §5.
type AuthenticationScheme struct {
	// Type is "oauthbearertoken", "oauth2", "oauth", "httpbasic" or "httpdigest".
	Type             string `json:"type"`
	Name             string `json:"name"`
	Description      string `json:"description"`
	SpecURI          string `json:"specUri,omitempty"`
	DocumentationURI string `json:"documentationUri,omitempty"`
	Primary          bool   `json:"primary,omitzero"`
}

func (h *handler) serviceProviderConfig(w http.ResponseWriter, r *http.Request) error {
	supported := func(yes bool) map[string]any { return map[string]any{"supported": yes} }
	changePassword := slices.ContainsFunc(h.ResourceTypes, func(t ResourceType) bool {
		a := find(t.Schema.Attributes, "password")
		return a != nil && a.Mutability != ReadOnly
	})
	schemes := h.AuthenticationSchemes
	if schemes == nil {
		schemes = []AuthenticationScheme{}
	}
	maxPayloadSize := h.MaxBodySize
	if h.MaxBulkOperations == 0 {
		maxPayloadSize = 0
	}
	location := h.baseURL(r) + "/ServiceProviderConfig"
	doc := map[string]any{
		"schemas": []any{serviceProviderConfigURN},
		"patch":   supported(true),
		"bulk": map[string]any{
			"supported":      h.MaxBulkOperations > 0,
			"maxOperations":  h.MaxBulkOperations,
			"maxPayloadSize": maxPayloadSize,
		},
		"filter":                map[string]any{"supported": true, "maxResults": h.MaxResults},
		"changePassword":        supported(changePassword),
		"sort":                  supported(h.Sort),
		"etag":                  supported(h.ETag),
		"authenticationSchemes": schemes,
		"meta":                  map[string]any{"resourceType": "ServiceProviderConfig", "location": location},
	}
	if h.DocumentationURI != "" {
		doc["documentationUri"] = h.DocumentationURI
	}
	return writeJSON(w, http.StatusOK, doc, "Location", location)
}

func (t *ResourceType) document(base string) map[string]any {
	doc := map[string]any{
		"schemas":  []any{resourceTypeURN},
		"id":       t.Name,
		"name":     t.Name,
		"endpoint": t.Endpoint,
		"schema":   t.Schema.ID,
		"meta":     map[string]any{"resourceType": "ResourceType", "location": base + "/ResourceTypes/" + t.Name},
	}
	if t.Description != "" {
		doc["description"] = t.Description
	}
	if len(t.Extensions) > 0 {
		extensions := make([]any, len(t.Extensions))
		for i, e := range t.Extensions {
			extensions[i] = map[string]any{"schema": e.Schema.ID, "required": e.Required}
		}
		doc["schemaExtensions"] = extensions
	}
	return doc
}

func (s *Schema) document(base string) map[string]any {
	doc := map[string]any{
		"schemas":    []any{schemaURN},
		"id":         s.ID,
		"attributes": s.Attributes,
		"meta":       map[string]any{"resourceType": "Schema", "location": base + "/Schemas/" + s.ID},
	}
	if s.Name != "" {
		doc["name"] = s.Name
	}
	if s.Description != "" {
		doc["description"] = s.Description
	}
	return doc
}

func (h *handler) resourceTypes(base string) []any {
	docs := make([]any, len(h.ResourceTypes))
	for i := range h.ResourceTypes {
		docs[i] = h.ResourceTypes[i].document(base)
	}
	return docs
}

// schemas lists each schema once, though resource types may share an extension.
func (h *handler) schemas(base string) []any {
	var docs []any
	seen := map[string]bool{}
	add := func(s *Schema) {
		if id := strings.ToLower(s.ID); !seen[id] {
			seen[id] = true
			docs = append(docs, s.document(base))
		}
	}
	for i := range h.ResourceTypes {
		t := &h.ResourceTypes[i]
		add(&t.Schema)
		for j := range t.Extensions {
			add(&t.Extensions[j].Schema)
		}
	}
	return docs
}

func (h *handler) listResourceTypes(w http.ResponseWriter, r *http.Request) error {
	return writeDocuments(w, r, h.resourceTypes(h.baseURL(r)))
}

func (h *handler) getResourceType(w http.ResponseWriter, r *http.Request) error {
	return writeDocument(w, r, h.resourceTypes(h.baseURL(r)))
}

func (h *handler) listSchemas(w http.ResponseWriter, r *http.Request) error {
	return writeDocuments(w, r, h.schemas(h.baseURL(r)))
}

func (h *handler) getSchema(w http.ResponseWriter, r *http.Request) error {
	return writeDocument(w, r, h.schemas(h.baseURL(r)))
}

// writeDocuments refuses filters, so that a client does not take the answer for a filtered
// one: RFC 7644 §4.
func writeDocuments(w http.ResponseWriter, r *http.Request, docs []any) error {
	if param(r.URL.Query(), "filter") != nil {
		return &Error{Status: http.StatusForbidden, Detail: "This endpoint cannot be filtered"}
	}
	return writeJSON(w, http.StatusOK, listResponse(docs, len(docs), 1))
}

func writeDocument(w http.ResponseWriter, r *http.Request, docs []any) error {
	id := r.PathValue("id")
	for _, doc := range docs {
		if m, _ := doc.(map[string]any); strings.EqualFold(m["id"].(string), id) {
			return writeJSON(w, http.StatusOK, m)
		}
	}
	return NotFound(id)
}
