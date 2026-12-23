package scimtest_test

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shutthegoatup/scim"
	"github.com/shutthegoatup/scim/filter"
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

func TestRun(t *testing.T) {
	t.Run("everything", func(t *testing.T) {
		scimtest.Run(t, handler(t, scim.Config{Sort: true, ETag: true, MaxBulkOperations: 100, ResourceTypes: []scim.ResourceType{
			scim.Users(&scimtest.Store{Unique: "userName"}),
			scim.Groups(&scimtest.Store{}),
		}}))
	})
	t.Run("users with few attributes", func(t *testing.T) {
		users := scim.Users(&scimtest.Store{Unique: "userName"})
		users.Extensions = nil
		users.Schema.Attributes = slices.DeleteFunc(users.Schema.Attributes, func(a scim.Attribute) bool {
			return a.Name != "userName" && a.Name != "active"
		})
		scimtest.Run(t, handler(t, scim.Config{ResourceTypes: []scim.ResourceType{users}}))
	})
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

func (b broken) Update(ctx context.Context, id string, sel scim.Selection, apply func(scim.Resource) (scim.Resource, error)) (scim.Resource, error) {
	switch b.mistake {
	case "loads outside the transaction":
		current, err := b.Get(ctx, id, scim.Selection{})
		if err != nil {
			return nil, err
		}
		next, err := apply(current)
		if err != nil {
			return nil, err
		}
		// Others get to save in between.
		time.Sleep(20 * time.Millisecond)
		return b.Store.Update(ctx, id, sel, func(scim.Resource) (scim.Resource, error) { return next, nil })
	case "merges":
		return b.Store.Update(ctx, id, sel, func(current scim.Resource) (scim.Resource, error) {
			next, err := apply(current)
			for k, v := range current {
				if _, ok := next[k]; !ok && err == nil {
					next[k] = v
				}
			}
			return next, err
		})
	}
	return b.Store.Update(ctx, id, sel, apply)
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
	scimtest.Run(t, handler(t, scim.Config{Sort: true, ETag: true, MaxBulkOperations: 100, ResourceTypes: []scim.ResourceType{
		scim.Users(broken{&scimtest.Store{Unique: unique}, mistake}),
		scim.Groups(broken{&scimtest.Store{}, mistake}),
	}}))
}

func TestRunFindsMistakes(t *testing.T) {
	for mistake, test := range map[string]string{
		"allows duplicates":             "Create",
		"duplicate as a plain error":    "Create",
		"drops externalId":              "Create",
		"merges":                        "Replace",
		"does not delete":               "Delete",
		"ignores filters":               "List",
		"ignores CaseExact":             "List",
		"total of the page":             "List",
		"ignores sorting":               "Sort",
		"ignores IfMatch":               "ETag",
		"loads outside the transaction": "ConcurrentPatch",
	} {
		t.Run(mistake, func(t *testing.T) {
			t.Parallel()
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestBroken$")
			cmd.Env = append(os.Environ(), mistakeVar+"="+mistake)
			out, err := cmd.CombinedOutput()
			if _, ok := errors.AsType[*exec.ExitError](err); !ok {
				t.Fatalf("Run did not fail: %v\n%s", err, out)
			}
			if !strings.Contains(string(out), "--- FAIL: TestBroken/"+test) {
				t.Errorf("%s did not fail:\n%s", test, out)
			}
		})
	}
}
