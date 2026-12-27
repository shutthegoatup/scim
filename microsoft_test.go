package scim_test

import (
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/shutthegoatup/scim"
	"github.com/shutthegoatup/scim/resources"
	"github.com/shutthegoatup/scim/scimtest"
)

func newServer(t testing.TB) http.Handler {
	t.Helper()
	return newHandler(t, scim.Config{Sort: true, ETag: true, MaxBulkOperations: 1000, ResourceTypes: []scim.ResourceType{
		resources.Users(&scimtest.Store{Unique: "userName"}),
		resources.Groups(&scimtest.Store{}),
	}})
}

func newHandler(t testing.TB, cfg scim.Config) http.Handler {
	t.Helper()
	h, err := scim.NewHandler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// TestMicrosoftCollections runs the Postman collections of Microsoft's reference with their
// own assertions. A script line that the test does not understand fails it, so none is
// skipped unnoticed.
func TestMicrosoftCollections(t *testing.T) {
	mux := http.NewServeMux()
	mux.Handle("/scim/", http.StripPrefix("/scim", newServer(t)))
	// Tokens are the host's business.
	mux.HandleFunc("GET /scim/Token", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"token": "secret"}`)
	})
	p := &postman{handler: mux, vars: map[string]string{
		"Protocol": "https", "Server": "localhost", "Port": "", "Api": "scim", "endpoint": "localhost",
	}}

	// Both answers to a PATCH are the RFC's. The handler returns the resource.
	var asserted204 int
	p.differs = func(method string, got, want int) bool {
		if method == "PATCH" && got == 200 && want == 204 {
			asserted204++
			return true
		}
		return false
	}

	p.run(t, "testdata/microsoft/PostmanCollection.json")
	if asserted204 != 4 {
		t.Errorf("%d PATCH requests assert 204, want 4", asserted204)
	}
	// The second collection expects a user in id1, which the first has deleted.
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("POST", "/scim/Users", strings.NewReader(`{"userName": "id1", "active": true}`)))
	var user resources.User
	if err := json.Unmarshal(w.Body.Bytes(), &user); err != nil {
		t.Fatal(err)
	}
	p.vars["id1"] = user.ID
	p.run(t, "testdata/microsoft/SCIMInbound.json")
	t.Logf("%d requests, %d assertions, of which %d want 204 for a PATCH answered 200", p.requests, p.assertions, asserted204)
}

type postmanItem struct {
	Name    string        `json:"name"`
	Item    []postmanItem `json:"item"`
	Event   []postmanEvent
	Request struct {
		Method string `json:"method"`
		Header []struct {
			Key, Value string
			Disabled   bool
		} `json:"header"`
		Body struct {
			Raw string `json:"raw"`
		} `json:"body"`
		URL struct {
			Raw string `json:"raw"`
		} `json:"url"`
	} `json:"request"`
}

type postmanEvent struct {
	Listen string
	Script struct {
		Exec []string
	}
}

type postman struct {
	handler              http.Handler
	vars                 map[string]string
	differs              func(method string, got, want int) bool
	random               int
	requests, assertions int
}

func (p *postman) run(t *testing.T, file string) {
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var c postmanItem
	if err := json.Unmarshal(b, &c, json.MatchCaseInsensitiveNames(true)); err != nil {
		t.Fatal(err)
	}
	p.runItems(t, c.Item)
}

func (p *postman) runItems(t *testing.T, items []postmanItem) {
	for _, item := range items {
		if item.Item != nil {
			p.runItems(t, item.Item)
			continue
		}
		if strings.Contains(item.Request.URL.Raw, "login.microsoftonline.com") {
			continue
		}
		t.Run(item.Name, func(t *testing.T) { p.send(t, item) })
	}
}

func (p *postman) send(t *testing.T, item postmanItem) {
	p.requests++
	p.script(t, item, "prerequest", nil)
	target := strings.NewReplacer(" ", "%20", `"`, "%22").Replace(p.expand(item.Request.URL.Raw))
	if !strings.Contains(target, "://") {
		target = "https://" + target
	}
	r := httptest.NewRequest(item.Request.Method, target, strings.NewReader(p.expand(item.Request.Body.Raw)))
	for _, h := range item.Request.Header {
		if !h.Disabled {
			r.Header.Set(h.Key, p.expand(h.Value))
		}
	}
	w := httptest.NewRecorder()
	p.handler.ServeHTTP(w, r)
	if before := p.assertions; !p.script(t, item, "test", w) || p.assertions == before {
		// These requests have no assertions. They must at least succeed.
		if w.Code >= 300 {
			t.Errorf("status %d", w.Code)
		}
	}
	if t.Failed() {
		t.Logf("%s %s\n%s\n%d %s", r.Method, r.URL, p.expand(item.Request.Body.Raw), w.Code, w.Body)
	}
}

var variable = regexp.MustCompile(`{{([^}]*)}}`)

func (p *postman) expand(s string) string {
	return variable.ReplaceAllStringFunc(s, func(m string) string {
		name := strings.Trim(m, "{}")
		if name == "$isoTimestamp" {
			return time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
		}
		if strings.HasPrefix(name, "$") {
			p.random++
			return fmt.Sprintf("Random%d", p.random)
		}
		return p.vars[name]
	})
}

var (
	ignored = regexp.MustCompile(`^(console\.log\(.*|pm\.test\(.*function \(\) {|}\);|}|pm\.environment\.get\("token"\);|if \(pm\.response\.code == 200\){|)$`)
	declare = regexp.MustCompile(`^var jsonData = (pm\.response\.json\(\)|JSON\.parse\(responseBody\));$`)
	getID   = regexp.MustCompile(`^var id = pm\.environment\.get\("(\w+)"\);?$`)
	set     = regexp.MustCompile(`^(?:pm\.\w+\.set|postman\.setEnvironmentVariable)\(['"](\w+)['"], (.*)\);$`)
	status  = regexp.MustCompile(`^pm\.response\.to\.have\.status\((\d+)\);$`)
	field   = regexp.MustCompile(`^pm\.expect\(jsonData\.([\w.\[\]]+)\)\.to\.eql\((.*)\);$`)
	text    = regexp.MustCompile(`^pm\.expect\(pm\.response\.text\(\)\)\.to\.(not\.)?include\((.*)\);$`)
	get     = regexp.MustCompile(`pm\.variables\.get\('(\w+)'`)
	replace = regexp.MustCompile(`^pm\.variables\.replaceIn\("(.*)"\)$`)
)

// script runs the lines of an item's scripts. It reports whether there were any.
func (p *postman) script(t *testing.T, item postmanItem, listen string, w *httptest.ResponseRecorder) bool {
	ran := false
	var data any
	var id string
	literal := func(s string) any {
		if s == "id" {
			return id
		}
		var v any
		if err := json.Unmarshal([]byte(s), &v); err != nil {
			t.Fatalf("not understood: %s", s)
		}
		return v
	}
	for _, e := range item.Event {
		if e.Listen != listen {
			continue
		}
		for _, line := range e.Script.Exec {
			line = strings.TrimSpace(line)
			if ignored.MatchString(line) {
				continue
			}
			ran = true
			if declare.MatchString(line) {
				if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil {
					t.Error(err)
				}
			} else if m := getID.FindStringSubmatch(line); m != nil {
				if id = p.vars[m[1]]; id == "" {
					t.Errorf("no %s", m[1])
				}
			} else if m := set.FindStringSubmatch(line); m != nil {
				p.vars[m[1]] = p.eval(t, m[2], data)
			} else if m := status.FindStringSubmatch(line); m != nil {
				p.assertions++
				want, _ := strconv.Atoi(m[1])
				if w.Code != want && !p.differs(item.Request.Method, w.Code, want) {
					t.Errorf("status %d, want %d", w.Code, want)
				}
			} else if m := field.FindStringSubmatch(line); m != nil {
				p.assertions++
				if got, want := lookup(data, m[1]), literal(m[2]); fmt.Sprint(got) != fmt.Sprint(want) || got == nil {
					t.Errorf("%s is %v, want %v", m[1], got, want)
				}
			} else if m := text.FindStringSubmatch(line); m != nil {
				p.assertions++
				if s := fmt.Sprint(literal(m[2])); strings.Contains(w.Body.String(), s) == (m[1] != "") {
					t.Errorf("failed: %s", line)
				}
			} else {
				t.Fatalf("not understood: %s", line)
			}
		}
	}
	return ran
}

// eval evaluates the few expressions that the scripts set variables to.
func (p *postman) eval(t *testing.T, expr string, data any) string {
	if name, ok := strings.CutPrefix(expr, "jsonData."); ok {
		s, _ := lookup(data, name).(string)
		if s == "" {
			t.Errorf("no %s in the response", name)
		}
		return s
	}
	if m := replace.FindStringSubmatch(expr); m != nil {
		return p.expand(m[1])
	}
	inner, lower := strings.CutSuffix(expr, ".toLowerCase()")
	var b strings.Builder
	for term := range strings.SplitSeq(strings.Trim(inner, "()"), " + ") {
		if m := get.FindStringSubmatch(term); m != nil {
			b.WriteString(p.vars[m[1]])
		} else {
			b.WriteString(strings.Trim(term, `"`))
		}
	}
	if lower {
		return strings.ToLower(b.String())
	}
	return b.String()
}

// lookup finds a value by a path such as Resources[0].endpoint.
func lookup(v any, path string) any {
	for name := range strings.SplitSeq(strings.ReplaceAll(path, "[0]", ".0"), ".") {
		switch x := v.(type) {
		case map[string]any:
			v = x[name]
		case []any:
			if len(x) == 0 {
				return nil
			}
			v = x[0]
		default:
			return nil
		}
	}
	return v
}
