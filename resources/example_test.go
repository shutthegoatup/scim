package resources_test

import (
	"fmt"
	"log"
	"net/http/httptest"
	"slices"
	"strings"

	"github.com/shutthegoatup/scim"
	"github.com/shutthegoatup/scim/resources"
	"github.com/shutthegoatup/scim/scimtest"
)

// A host whose store has no passwords or photos leaves them out of the schema, so that clients
// do not send them.
func ExampleUsers() {
	users := resources.Users(&scimtest.Store{Unique: "userName"})
	users.Schema.Attributes = slices.DeleteFunc(users.Schema.Attributes, func(a scim.Attribute) bool {
		return a.Name == "password" || a.Name == "photos"
	})
	h, err := scim.NewHandler(scim.Config{ResourceTypes: []scim.ResourceType{users}})
	if err != nil {
		log.Fatal(err)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/Schemas/"+resources.UserSchemaID, nil))
	fmt.Println(w.Code, strings.Contains(w.Body.String(), `"userName"`), strings.Contains(w.Body.String(), `"photos"`))
	// Output: 200 true false
}
