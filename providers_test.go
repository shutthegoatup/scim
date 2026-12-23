package scim_test

import (
	"encoding/json/v2"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type exchange struct {
	Name   string         `json:"name"`
	Source string         `json:"source"`
	Method string         `json:"method"`
	Path   string         `json:"path"`
	Body   any            `json:"body"`
	Status int            `json:"status"`
	Want   map[string]any `json:"want"`
	// Save names the variable that the response's id is kept in.
	Save string `json:"save"`
}

func TestProviders(t *testing.T) {
	files, err := filepath.Glob("testdata/providers/*.json")
	if err != nil || len(files) != 3 {
		t.Fatalf("found %v, %v", files, err)
	}
	for _, file := range files {
		t.Run(strings.TrimSuffix(filepath.Base(file), ".json"), func(t *testing.T) {
			b, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			runExchanges(t, b)
		})
	}
}

func runExchanges(t *testing.T, file []byte) {
	h := newServer(t)
	ids := map[string]string{}
	expand := func(s string) string {
		for name, id := range ids {
			s = strings.ReplaceAll(s, "{{"+name+"}}", id)
		}
		return s
	}
	var exchanges []exchange
	if err := json.Unmarshal(file, &exchanges); err != nil {
		t.Fatal(err)
	}
	for _, x := range exchanges {
		t.Run(x.Name, func(t *testing.T) {
			body := ""
			if x.Body != nil {
				b, err := json.Marshal(x.Body)
				if err != nil {
					t.Fatal(err)
				}
				body = expand(string(b))
			}
			target := strings.NewReplacer(" ", "%20", `"`, "%22").Replace(expand(x.Path))
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(x.Method, target, strings.NewReader(body)))
			if w.Code != x.Status {
				t.Fatalf("status %d, want %d\n%s\nsee %s", w.Code, x.Status, w.Body, x.Source)
			}
			if x.Want == nil {
				return
			}
			var got map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if x.Save != "" {
				ids[x.Save], _ = got["id"].(string)
			}
			b, err := json.Marshal(x.Want)
			if err != nil {
				t.Fatal(err)
			}
			var want any
			if err := json.Unmarshal([]byte(expand(string(b))), &want); err != nil {
				t.Fatal(err)
			}
			if diff := partial(got, want, ""); diff != "" {
				t.Errorf("%s\n%s\nsee %s", diff, w.Body, x.Source)
			}
		})
	}
}

// partial describes a difference between got and want, or returns "" if there is none.
// Objects in got may have more members than want lists.
func partial(got, want any, path string) string {
	switch want := want.(type) {
	case map[string]any:
		m, ok := got.(map[string]any)
		if !ok {
			return fmt.Sprintf("%s is %v, want an object", path, got)
		}
		for k, v := range want {
			if diff := partial(m[k], v, path+"/"+k); diff != "" {
				return diff
			}
		}
		return ""
	case []any:
		l, ok := got.([]any)
		if !ok || len(l) != len(want) {
			return fmt.Sprintf("%s is %v, want %v", path, got, want)
		}
		for i, v := range want {
			if diff := partial(l[i], v, fmt.Sprintf("%s/%d", path, i)); diff != "" {
				return diff
			}
		}
		return ""
	}
	if got != want {
		return fmt.Sprintf("%s is %v, want %v", path, got, want)
	}
	return ""
}
