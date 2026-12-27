package scimtest_test

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shutthegoatup/scim"
	"github.com/shutthegoatup/scim/filter"
	"github.com/shutthegoatup/scim/resources"
	"github.com/shutthegoatup/scim/scimtest"
)

func handler(t *testing.T, cfg scim.Config) http.Handler {
	t.Helper()
	h, err := scim.NewHandler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func everything(t *testing.T, users, groups scim.Store) http.Handler {
	return handler(t, scim.Config{Sort: true, ETag: true, MaxBulkOperations: 100, ResourceTypes: []scim.ResourceType{
		resources.Users(users), resources.Groups(groups),
	}})
}

func TestRun(t *testing.T) {
	t.Run("everything", func(t *testing.T) {
		scimtest.Run(t, everything(t, &scimtest.Store{Unique: "userName"}, &scimtest.Store{}), scimtest.Options{})
	})
	t.Run("Patcher", func(t *testing.T) {
		scimtest.Run(t, everything(t, newPatcher(t, "userName", ""), newPatcher(t, "", "")), scimtest.Options{})
	})
	t.Run("users with few attributes", func(t *testing.T) {
		users := resources.Users(&scimtest.Store{Unique: "userName"})
		users.Extensions = nil
		users.Schema.Attributes = slices.DeleteFunc(users.Schema.Attributes, func(a scim.Attribute) bool {
			return a.Name != "userName" && a.Name != "active"
		})
		scimtest.Run(t, handler(t, scim.Config{ResourceTypes: []scim.ResourceType{users}}), scimtest.Options{})
	})
	t.Run("rules of the host's own", func(t *testing.T) {
		users := &strict{Store: scimtest.Store{Unique: "userName"}, addresses: map[string]string{}}
		h := handler(t, scim.Config{Sort: true, ETag: true, ResourceTypes: []scim.ResourceType{resources.Users(users), resources.Groups(&busy{})}})
		n := 0
		scimtest.Run(t, h, scimtest.Options{NewUser: func() scim.Resource {
			n++
			return scim.Resource{
				"userName": fmt.Sprintf("Person%d", n),
				"userType": "staff",
				"emails":   []resources.Value{{Value: fmt.Sprintf("person%d@corp.example", n)}},
			}
		}})
		// The defaults suit a host which has no rules on what names look like.
		users.anyone = true
		scimtest.Run(t, h, scimtest.Options{})
	})
}

// patcher is a [scim.Patcher] over a store: it sends the operations to a handler without one.
type patcher struct {
	*scimtest.Store
	handler http.Handler
	mistake string
}

func newPatcher(t *testing.T, unique, mistake string) *patcher {
	store := &scimtest.Store{Unique: unique}
	return &patcher{store, everything(t, store, store), mistake}
}

func (p *patcher) Patch(ctx context.Context, id string, ops []scim.Operation, match scim.IfMatch, _ scim.Selection) (scim.Resource, error) {
	endpoint := "/Users/"
	if p.Unique == "" {
		endpoint = "/Groups/"
	}
	if p.mistake != "patches whatever the version" {
		current, err := p.Get(ctx, id, scim.Selection{})
		if err != nil {
			return nil, err
		}
		version, _ := current["meta"].(map[string]any)["version"].(string)
		if err := match.Check(version); err != nil {
			return nil, err
		}
	}
	send := func(ops ...any) error {
		body, err := json.Marshal(map[string]any{"Operations": ops})
		if err != nil {
			return err
		}
		r := httptest.NewRequest("PATCH", endpoint+id, bytes.NewReader(body))
		w := httptest.NewRecorder()
		p.handler.ServeHTTP(w, r)
		if w.Code == 200 {
			return nil
		}
		var e struct {
			Type   scim.ErrorType `json:"scimType"`
			Detail string         `json:"detail"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil {
			return err
		}
		return &scim.Error{Status: w.Code, Type: e.Type, Detail: e.Detail}
	}
	var all []any
	for _, o := range ops {
		if p.mistake == "adds members in place of the others" && o.Path.String() == "members" && o.Op == scim.Add {
			o.Op = scim.Replace
		}
		if p.mistake == "ignores filters in paths" {
			o.Path.Filter = nil
		}
		op := map[string]any{"op": o.Op, "path": o.Path.String()}
		if o.Op != scim.Remove {
			op["value"] = o.Value
		}
		if strings.HasPrefix(p.mistake, "saves each") {
			if err := send(op); err != nil {
				return nil, err
			}
			continue
		}
		all = append(all, op)
	}
	if len(all) == 0 {
		return nil, nil
	}
	return nil, send(all...)
}

// strict is a store of a host where addresses belong to people, who stay when their user is
// deleted, and where every user has a primary address.
type strict struct {
	scimtest.Store
	anyone    bool
	mu        sync.Mutex
	addresses map[string]string // to the externalId of whose it is
}

func (s *strict) claim(r scim.Resource, owner any) (scim.Resource, error) {
	r = maps.Clone(r)
	if r["userType"] == nil && !s.anyone {
		return nil, &scim.Error{Status: 400, Type: scim.TypeInvalidValue, Detail: "userType is required"}
	}
	emails, _ := r["emails"].([]any)
	if len(emails) == 0 {
		emails = []any{map[string]any{"value": r["userName"]}}
	}
	isPrimary := func(e any) bool { return e.(map[string]any)["primary"] == true }
	marked := slices.ContainsFunc(emails, isPrimary)
	var out []any
	for i, e := range emails {
		m := maps.Clone(e.(map[string]any))
		m["primary"] = isPrimary(e) || !marked && i == 0
		out = append(out, m)

		s.mu.Lock()
		address := strings.ToLower(fmt.Sprint(m["value"]))
		if r["emails"] != nil && !s.anyone && !strings.HasSuffix(address, "@corp.example") {
			s.mu.Unlock()
			return nil, &scim.Error{Status: 400, Type: scim.TypeInvalidValue, Detail: "Not an address of ours: " + address}
		}
		had, taken := s.addresses[address]
		s.addresses[address] = fmt.Sprint(owner)
		s.mu.Unlock()
		if taken && had != fmt.Sprint(owner) {
			return nil, scim.NotUnique("emails")
		}
	}
	r["emails"] = out
	return r, nil
}

func (s *strict) Create(ctx context.Context, r scim.Resource, sel scim.Selection) (scim.Resource, error) {
	next, err := s.claim(r, r["externalId"])
	if err != nil {
		return nil, err
	}
	return s.Store.Create(ctx, next, sel)
}

func (s *strict) Update(ctx context.Context, id string, change scim.Change) (scim.Resource, error) {
	apply := change.Apply
	change.Apply = func(current scim.Resource) (scim.Resource, error) {
		next, err := apply(current)
		if err != nil {
			return nil, err
		}
		return s.claim(next, current["externalId"])
	}
	return s.Store.Update(ctx, id, change)
}

// busy is a store that has every other change tried again.
type busy struct {
	scimtest.Store
	calls atomic.Int64
}

func (s *busy) Update(ctx context.Context, id string, change scim.Change) (scim.Resource, error) {
	r, err := s.Get(ctx, id, change.Selection)
	if members, _ := r["members"].([]any); err == nil && len(members) > 2 && s.calls.Add(1)%2 == 0 {
		return nil, &scim.Error{Status: 409, Detail: "Try again"}
	}
	return s.Store.Update(ctx, id, change)
}

// broken is a store with one mistake.
type broken struct {
	*scimtest.Store
	mistake string
}

func (b broken) Create(ctx context.Context, r scim.Resource, sel scim.Selection) (scim.Resource, error) {
	r, err := b.Store.Create(ctx, r, sel)
	if b.mistake == "duplicate as a plain error" && err != nil {
		return nil, errors.New("duplicate key")
	}
	if b.mistake == "drops externalId" && err == nil {
		delete(r, "externalId")
	}
	return r, err
}

func (b broken) Get(ctx context.Context, id string, sel scim.Selection) (scim.Resource, error) {
	r, err := b.Store.Get(ctx, id, sel)
	if b.mistake == "not found as a plain error" && err != nil {
		return nil, errors.New("no rows")
	}
	return r, err
}

func (b broken) List(ctx context.Context, q scim.Query) (scim.Page, error) {
	switch b.mistake {
	case "ignores filters":
		q.Filter = nil
	case "ignores CaseExact":
		if c, ok := q.Filter.(filter.Compare); ok {
			c.CaseExact = false
			q.Filter = c
		}
	}
	page, err := b.Store.List(ctx, q)
	switch b.mistake {
	case "total of the page":
		page.Total = len(page.Resources)
	case "ignores sorting":
		q.SortBy = filter.Attr{}
		page, err = b.Store.List(ctx, q)
	}
	return page, err
}

func (b broken) Update(ctx context.Context, id string, change scim.Change) (scim.Resource, error) {
	switch b.mistake {
	case "saves a user that did not change", "saves a group that did not change":
		apply := change.Apply
		change.Apply = func(current scim.Resource) (scim.Resource, error) {
			next, err := apply(current)
			if err == nil {
				next = maps.Clone(next)
				next["saved"] = time.Now().String()
			}
			return next, err
		}
		return b.Store.Update(ctx, id, change)
	case "loads outside the transaction":
		current, err := b.Get(ctx, id, scim.Selection{})
		if err != nil {
			return nil, err
		}
		next, err := change.Apply(current)
		if err != nil {
			return nil, err
		}
		// Others get to save in between.
		time.Sleep(20 * time.Millisecond)
		change.Apply = func(scim.Resource) (scim.Resource, error) { return next, nil }
	case "merges":
		apply := change.Apply
		change.Apply = func(current scim.Resource) (scim.Resource, error) {
			next, err := apply(current)
			for k, v := range current {
				if _, ok := next[k]; !ok && err == nil {
					next[k] = v
				}
			}
			return next, err
		}
		return b.Store.Update(ctx, id, change)
	}
	return b.Store.Update(ctx, id, change)
}

func (b broken) Delete(ctx context.Context, id string, match scim.IfMatch) error {
	if b.mistake == "ignores IfMatch" {
		match = scim.IfMatch{}
	}
	if b.mistake == "does not delete" {
		return nil
	}
	return b.Store.Delete(ctx, id, match)
}

const mistakeVar = "SCIMTEST_MISTAKE"

// TestBroken is run by TestRunFindsMistakes, in a process of its own since it fails.
func TestBroken(t *testing.T) {
	mistake := os.Getenv(mistakeVar)
	if mistake == "" {
		t.Skip("run by TestRunFindsMistakes")
	}
	unique := "userName"
	if mistake == "allows duplicates" {
		unique = ""
	}
	var users, groups scim.Store = broken{&scimtest.Store{Unique: unique}, mistake}, broken{&scimtest.Store{}, mistake}
	switch mistake {
	case "ignores filters in paths", "saves each operation":
		users = newPatcher(t, unique, mistake)
	case "adds members in place of the others", "patches whatever the version", "saves each group operation":
		groups = newPatcher(t, "", mistake)
	}
	h := everything(t, users, groups)
	scimtest.Run(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case mistake == "answers any path" && r.URL.Path == "/none":
			r.URL.Path = "/Schemas"
		case mistake == "does nothing in bulk" && r.URL.Path == "/Bulk":
			fmt.Fprint(w, `{"Operations": [{"status": "201"}, {"status": "200"}, {"status": "204"}, {"status": "409"}]}`)
			return
		}
		h.ServeHTTP(w, r)
	}), scimtest.Options{})
}

func TestRunFindsMistakes(t *testing.T) {
	for mistake, test := range map[string]string{
		"answers any path":                    "Discovery",
		"not found as a plain error":          "Get",
		"ignores filters in paths":            "Patch",
		"saves each operation":                "PatchRefused",
		"saves each group operation":          "Groups/refused",
		"saves a user that did not change":    "Patch/nothing_new",
		"saves a group that did not change":   "Groups/a_member_who_is_there_already",
		"adds members in place of the others": "Groups",
		"patches whatever the version":        "ETag",
		"does nothing in bulk":                "Bulk",
		"allows duplicates":                   "Create",
		"duplicate as a plain error":          "Create",
		"drops externalId":                    "Create",
		"merges":                              "Replace",
		"does not delete":                     "Delete",
		"ignores filters":                     "List",
		"ignores CaseExact":                   "List",
		"total of the page":                   "List",
		"ignores sorting":                     "Sort",
		"ignores IfMatch":                     "ETag",
		"loads outside the transaction":       "ConcurrentPatch",
	} {
		t.Run(mistake, func(t *testing.T) {
			t.Parallel()
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestBroken$")
			cmd.Env = append(os.Environ(), mistakeVar+"="+mistake)
			out, err := cmd.CombinedOutput()
			if _, ok := errors.AsType[*exec.ExitError](err); !ok {
				t.Fatalf("Run did not fail: %v\n%s", err, out)
			}
			if !strings.Contains(string(out), "--- FAIL: TestBroken/"+test+" ") {
				t.Errorf("%s did not fail:\n%s", test, out)
			}
		})
	}
}
