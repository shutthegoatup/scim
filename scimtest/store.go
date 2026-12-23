package scimtest

import (
	"cmp"
	"context"
	"crypto/rand"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shutthegoatup/scim"
	"github.com/shutthegoatup/scim/filter"
)

// Store is a [scim.Store] in memory. The zero Store is empty and ready to use. It supports
// all that a store may: filters, sorting and versions.
type Store struct {
	// Unique names a string attribute of which no two resources may have the same value,
	// regardless of letter case, such as "userName".
	Unique string

	mu        sync.RWMutex
	resources []scim.Resource // in the order they were created
}

var _ scim.Store = (*Store)(nil)

// Create implements [scim.Store].
func (s *Store) Create(_ context.Context, r scim.Resource, _ scim.Selection) (scim.Resource, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkUnique(r, -1); err != nil {
		return nil, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	r = with(r, "id", rand.Text())
	r["meta"] = map[string]any{"created": now, "lastModified": now, "version": "1"}
	s.resources = append(s.resources, r)
	return visible(r), nil
}

// Get implements [scim.Store].
func (s *Store) Get(_ context.Context, id string, _ scim.Selection) (scim.Resource, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	i, err := s.find(id)
	if err != nil {
		return nil, err
	}
	return visible(s.resources[i]), nil
}

// List implements [scim.Store].
func (s *Store) List(_ context.Context, q scim.Query) (scim.Page, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var found []scim.Resource
	matches := filter.Matcher(q.Filter)
	for _, r := range s.resources {
		if matches(r) {
			found = append(found, visible(r))
		}
	}
	if q.SortBy != (filter.Attr{}) {
		slices.SortStableFunc(found, func(a, b scim.Resource) int {
			n := compare(sortKey(a, q.SortBy), sortKey(b, q.SortBy))
			if q.Descending {
				return -n
			}
			return n
		})
	}
	start := min(q.StartIndex-1, len(found))
	end := min(start+q.Count, len(found))
	return scim.Page{Resources: found[start:end], Total: len(found)}, nil
}

// Update implements [scim.Store].
func (s *Store) Update(_ context.Context, id string, _ scim.Selection, apply func(scim.Resource) (scim.Resource, error)) (scim.Resource, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i, err := s.find(id)
	if err != nil {
		return nil, err
	}
	stored := s.resources[i]
	current := visible(stored)
	next, err := apply(current)
	if err != nil {
		return nil, err
	}
	if next.Equal(current) {
		return current, nil
	}
	if err := s.checkUnique(next, i); err != nil {
		return nil, err
	}
	meta, _ := stored["meta"].(map[string]any)
	version, _ := meta["version"].(string)
	n, _ := strconv.Atoi(version)
	if _, set := next["password"]; !set && stored["password"] != nil {
		next = with(next, "password", stored["password"])
	}
	s.resources[i] = with(next, "meta", map[string]any{
		"created":      meta["created"],
		"lastModified": time.Now().UTC().Format(time.RFC3339Nano),
		"version":      strconv.Itoa(n + 1),
	})
	return visible(s.resources[i]), nil
}

// Delete implements [scim.Store].
func (s *Store) Delete(_ context.Context, id string, match scim.IfMatch) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i, err := s.find(id)
	if err != nil {
		return err
	}
	meta, _ := s.resources[i]["meta"].(map[string]any)
	version, _ := meta["version"].(string)
	if err := match.Check(version); err != nil {
		return err
	}
	s.resources = slices.Delete(s.resources, i, i+1)
	return nil
}

func (s *Store) find(id string) (int, error) {
	i := slices.IndexFunc(s.resources, func(r scim.Resource) bool { return r.ID() == id })
	if i < 0 {
		return 0, scim.NotFound(id)
	}
	return i, nil
}

// checkUnique refuses r if a resource other than the one at position self has its value.
func (s *Store) checkUnique(r scim.Resource, self int) error {
	value, ok := r[s.Unique].(string)
	if !ok {
		return nil
	}
	for i, other := range s.resources {
		if v, _ := other[s.Unique].(string); i != self && strings.EqualFold(v, value) {
			return scim.NotUnique(s.Unique)
		}
	}
	return nil
}

// with returns a copy of r with an attribute set.
func with(r scim.Resource, name string, value any) scim.Resource {
	out := scim.Resource{name: value}
	for k, v := range r {
		if k != name {
			out[k] = v
		}
	}
	return out
}

// visible returns a copy of r without its password, which a store cannot return.
func visible(r scim.Resource) scim.Resource {
	out := with(r, "password", nil)
	delete(out, "password")
	return out
}

// sortKey returns the value that a resource is sorted by.
func sortKey(r scim.Resource, a filter.Attr) any {
	values := map[string]any(r)
	if a.Schema != "" {
		values, _ = r[a.Schema].(map[string]any)
	}
	v := values[a.Name]
	if list, ok := v.([]any); ok && len(list) > 0 {
		v = list[0]
		for _, e := range list {
			if m, ok := e.(map[string]any); ok && m["primary"] == true {
				v = e
			}
		}
	}
	if m, ok := v.(map[string]any); ok {
		v = m[a.Sub]
	}
	return v
}

// compare orders sort keys, with those that have no value last.
func compare(a, b any) int {
	switch a := a.(type) {
	case nil:
		if b == nil {
			return 0
		}
		return 1
	case string:
		if b, ok := b.(string); ok {
			return strings.Compare(strings.ToLower(a), strings.ToLower(b))
		}
	case int64:
		if b, ok := b.(int64); ok {
			return cmp.Compare(a, b)
		}
	case float64:
		if b, ok := b.(float64); ok {
			return cmp.Compare(a, b)
		}
	case bool:
		if b, ok := b.(bool); ok {
			switch {
			case a == b:
				return 0
			case a:
				return 1
			}
		}
	}
	return -1
}
