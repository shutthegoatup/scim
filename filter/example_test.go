package filter_test

import (
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/shutthegoatup/scim"
	"github.com/shutthegoatup/scim/filter"
	"github.com/shutthegoatup/scim/resources"
)

// columns are the attributes that the host stores in columns of its table of users, u, and
// tables those it has a table of values for.
var (
	columns = map[filter.Attr]string{
		{Name: "id"}:                        "u.id",
		{Name: "externalId"}:                "u.external_id",
		{Name: "userName"}:                  "u.user_name",
		{Name: "active"}:                    "u.active",
		{Name: "name", Sub: "familyName"}:   "u.family_name",
		{Name: "meta", Sub: "lastModified"}: "u.updated_at",
		{Schema: resources.EnterpriseUserSchemaID, Name: "department"}: "u.department",
	}
	tables = map[filter.Attr]valueTable{
		{Name: "emails"}: {
			from: "user_email v WHERE v.user_id = u.id",
			columns: map[filter.Attr]string{
				{Name: "value"}: "v.address",
				{Name: "type"}:  "v.type",
			},
		},
	}
)

type valueTable struct {
	from    string
	columns map[filter.Attr]string
}

// query collects the parameters of a query, so that no value from a client is in its text.
type query struct {
	args []any
}

func (q *query) arg(v any) string {
	q.args = append(q.args, v)
	return fmt.Sprintf("$%d", len(q.args))
}

// where translates a filter that package scim has checked to a condition on columns.
func (q *query) where(e filter.Expr, columns map[filter.Attr]string) (string, error) {
	switch e := e.(type) {
	case filter.And:
		return q.join(e, " AND ", columns)
	case filter.Or:
		return q.join(e, " OR ", columns)
	case filter.Not:
		cond, err := q.where(e.Expr, columns)
		// In SCIM a comparison with no value is false, not unknown.
		return "NOT coalesce(" + cond + ", false)", err
	case filter.Present:
		if t, ok := tables[e.Attr]; ok {
			return "EXISTS (SELECT 1 FROM " + t.from + ")", nil
		}
		col, err := column(e.Attr, columns)
		return col + " IS NOT NULL", err
	case filter.ValuePath:
		t, ok := tables[e.Attr]
		if !ok {
			return "", unsupported(e.Attr)
		}
		cond, err := q.where(e.Filter, t.columns)
		return "EXISTS (SELECT 1 FROM " + t.from + " AND " + cond + ")", err
	case filter.Compare:
		return q.compare(e, columns)
	}
	return "", fmt.Errorf("unexpected filter %T", e)
}

func (q *query) join(terms []filter.Expr, op string, columns map[filter.Attr]string) (string, error) {
	conds := make([]string, len(terms))
	for i, t := range terms {
		var err error
		if conds[i], err = q.where(t, columns); err != nil {
			return "", err
		}
	}
	return "(" + strings.Join(conds, op) + ")", nil
}

func (q *query) compare(c filter.Compare, columns map[filter.Attr]string) (string, error) {
	col, err := column(c.Attr, columns)
	if err != nil {
		return "", err
	}
	if s, ok := c.Value.(string); ok {
		pattern := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
		op := " LIKE "
		if !c.CaseExact {
			op = " ILIKE "
		}
		switch c.Op {
		case filter.Contains:
			return col + op + q.arg("%"+pattern+"%"), nil
		case filter.StartsWith:
			return col + op + q.arg(pattern+"%"), nil
		case filter.EndsWith:
			return col + op + q.arg("%"+pattern), nil
		}
		if !c.CaseExact {
			col, c.Value = "lower("+col+")", strings.ToLower(s)
		}
	}
	op, ok := map[filter.Op]string{
		filter.Equal: "=", filter.NotEqual: "IS DISTINCT FROM",
		filter.Greater: ">", filter.GreaterOrEqual: ">=", filter.Less: "<", filter.LessOrEqual: "<=",
	}[c.Op]
	if !ok {
		return "", fmt.Errorf("unexpected operator %s", c.Op)
	}
	return col + " " + op + " " + q.arg(c.Value), nil
}

func column(a filter.Attr, columns map[filter.Attr]string) (string, error) {
	if col, ok := columns[a]; ok {
		return col, nil
	}
	return "", unsupported(a)
}

// unsupported is for attributes that are in the schemas but that this host cannot search.
func unsupported(a filter.Attr) error {
	return &scim.Error{
		Status: http.StatusBadRequest,
		Type:   scim.TypeInvalidFilter,
		Detail: "Filtering by " + a.String() + " is not supported",
	}
}

// A store's List translates Query.Filter to SQL, here for PostgreSQL, with a type switch.
func Example_sql() {
	users := resources.Users(nil)
	for _, s := range []string{
		`USERNAME eq "BJensen"`,
		`externalId eq "701984"`,
		`emails.type ne "work"`,
		`emails[type eq "work" and value co "100%"]`,
		`meta.lastModified gt "2011-05-13T04:42:34Z" and not (active eq false)`,
		`urn:ietf:params:scim:schemas:extension:enterprise:2.0:User:department pr or name.familyName ne "O'Malley"`,
		`nickName eq "Babs"`,
	} {
		// In a store, this is what Query.Filter holds already.
		e, err := users.ParseFilter(s)
		if err != nil {
			log.Fatal(err)
		}
		var q query
		cond, err := q.where(e, columns)
		if err != nil {
			fmt.Println(err)
			continue
		}
		fmt.Println(cond)
		for _, arg := range q.args {
			if t, ok := arg.(time.Time); ok {
				arg = t.Format(time.RFC3339)
			}
			fmt.Printf("  %v\n", arg)
		}
	}
	// Output:
	// lower(u.user_name) = $1
	//   bjensen
	// u.external_id = $1
	//   701984
	// (NOT coalesce(EXISTS (SELECT 1 FROM user_email v WHERE v.user_id = u.id), false) OR EXISTS (SELECT 1 FROM user_email v WHERE v.user_id = u.id AND lower(v.type) IS DISTINCT FROM $1))
	//   work
	// EXISTS (SELECT 1 FROM user_email v WHERE v.user_id = u.id AND (lower(v.type) = $1 AND v.address ILIKE $2))
	//   work
	//   %100\%%
	// (u.updated_at > $1 AND NOT coalesce(u.active = $2, false))
	//   2011-05-13T04:42:34Z
	//   false
	// (u.department IS NOT NULL OR lower(u.family_name) IS DISTINCT FROM $1)
	//   o'malley
	// scim: 400 invalidFilter: Filtering by nickName is not supported
}
