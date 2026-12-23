//go:build !race

// The race detector slows some work more than other, so CI runs this without it.

package scim_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/shutthegoatup/scim"
)

// TestWorkGrowsWithTheRequest checks that sixteen times as much takes about sixteen times as
// long, and at most 64. If each of the values were compared with each, it would be 256.
func TestWorkGrowsWithTheRequest(t *testing.T) {
	const members = `{"value": "m%d"}`
	newLimits := func(t *testing.T) http.Handler {
		return newHandler(t, scim.Config{
			MaxPatchOperations: 1_000_000, MaxBulkOperations: 1_000_000, MaxBodySize: 1 << 30,
			ResourceTypes: resourceTypes(),
		})
	}
	group := func(t *testing.T, h http.Handler, n int) string {
		return create(t, h, "/Groups", `{"displayName": "G", "members": [`+repeat(n, object(members))+`]}`)
	}
	user := func(t *testing.T, h http.Handler, n int) string {
		return create(t, h, "/Users", `{"userName": "u", "emails": [`+repeat(n, object(`{"value": "m%d", "display": "d%[1]d"}`))+`]}`)
	}
	// Each returns the request to time.
	for name, prepare := range map[string]func(t *testing.T, h http.Handler, n int) (method, path, body string){
		"create members": func(_ *testing.T, _ http.Handler, n int) (string, string, string) {
			return "POST", "/Groups", `{"displayName": "G", "members": [` + repeat(n, object(members)) + `]}`
		},
		"create emails that differ in type": func(_ *testing.T, _ http.Handler, n int) (string, string, string) {
			return "POST", "/Users", `{"userName": "u", "emails": [` + repeat(n, object(`{"value": "same", "type": "t%d"}`)) + `]}`
		},
		"add members": func(t *testing.T, h http.Handler, n int) (string, string, string) {
			return "PATCH", group(t, h, n), patchOps(`{"op": "add", "path": "members", "value": [` + repeat(n, object(`{"value": "%d"}`)) + `]}`)
		},
		"add members one by one": func(t *testing.T, h http.Handler, n int) (string, string, string) {
			return "PATCH", group(t, h, n), patchOps(repeat(n, object(`{"op": "add", "path": "members", "value": "%d"}`)))
		},
		"remove members": func(t *testing.T, h http.Handler, n int) (string, string, string) {
			return "PATCH", group(t, h, n), patchOps(`{"op": "remove", "path": "members", "value": [` + repeat(n, object(members)) + `]}`)
		},
		"remove members one by one": func(t *testing.T, h http.Handler, n int) (string, string, string) {
			return "PATCH", group(t, h, n), patchOps(repeat(n, object(`{"op": "remove", "path": "members[value eq \"m%d\"]"}`)))
		},
		"remove emails by display": func(t *testing.T, h http.Handler, n int) (string, string, string) {
			return "PATCH", user(t, h, n), patchOps(`{"op": "remove", "path": "emails", "value": [` + repeat(n, object(`{"display": "d%d"}`)) + `]}`)
		},
		"replace emails": func(t *testing.T, h http.Handler, n int) (string, string, string) {
			return "PUT", user(t, h, n), `{"userName": "u", "emails": [` + repeat(n, object(`{"value": "m%d"}`)) + `]}`
		},
		"unknown attributes": func(t *testing.T, h http.Handler, n int) (string, string, string) {
			return "PATCH", user(t, h, 1), patchOps(`{"op": "add", "value": {` + repeat(n, object(`"x%d": 1`)) + `, "title": "T"}}`)
		},
		"paths in a value": func(t *testing.T, h http.Handler, n int) (string, string, string) {
			return "POST", "/Users", `{"userName": "u", ` + repeat(n, object(`"emails[type eq \"%d\"].value": "x"`)) + `}`
		},
		"bulk references": func(_ *testing.T, _ http.Handler, n int) (string, string, string) {
			n /= 10
			return "POST", "/Bulk", `{"Operations": [` + repeat(n, func(i int) string {
				return fmt.Sprintf(`{"method": "POST", "path": "/Groups", "bulkId": "g%d", "data": {"displayName": "G", "members": [{"value": "bulkId:g%d"}]}}`, i, i+1)
			}) + `, {"method": "POST", "path": "/Groups", "bulkId": "g` + fmt.Sprint(n) + `", "data": {"displayName": "G"}}]}`
		},
	} {
		t.Run(name, func(t *testing.T) {
			run := func(n int) time.Duration {
				h := newLimits(t)
				method, path, body := prepare(t, h, n)
				start := time.Now()
				w := send(t, h, method, path, body)
				took := time.Since(start)
				if w.Code >= 300 || strings.Contains(w.Body.String(), `"response"`) {
					t.Fatalf("status %d\n%.300s", w.Code, w.Body)
				}
				return took
			}
			const n = 1000
			var small, large time.Duration
			// Whatever else the machine does can spoil one comparison, but hardly five in a row.
			for range 5 {
				if small, large = run(n), run(16*n); large <= 64*small {
					return
				}
			}
			t.Errorf("%d took %v, but %d took %v", n, small, 16*n, large)
		})
	}
}
