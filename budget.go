package scim

import (
	"context"

	"github.com/shutthegoatup/scim/filter"
)

// budget is the work that a request may still cause, up to the point where a change is saved.
// Most requests take time in proportion to their size and to that of one resource. A few can
// multiply the two, such as a PATCH of many filters on a group with many members, and are
// refused when they go too far.
type budget int

// newBudget returns a budget for about a second's work, counted as [size] does.
func newBudget() *budget {
	b := budget(8_000_000)
	return &b
}

// spend takes n from the budget. It returns an error if there is not enough left, or if the
// request is cancelled.
func (b *budget) spend(ctx context.Context, n int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if *b < budget(n) {
		return badRequest(TypeTooMany, "The request takes too much work: send less of it at a time")
	}
	*b -= budget(n)
	return nil
}

// owe takes n from the budget for work that is done already, however much was left.
func (b *budget) owe(n int) { *b -= budget(n) }

// size measures a value of a resource by the time it takes to walk and compare it.
func size(v any) int {
	n := 1
	switch v := v.(type) {
	case string:
		n += len(v) / 32
	case []any:
		for _, e := range v {
			n += size(e)
		}
	case map[string]any:
		for _, e := range v {
			n += size(e)
		}
	}
	return n
}

// terms counts the comparisons in a filter.
func terms(e filter.Expr) int {
	n := 0
	switch e := e.(type) {
	case filter.And:
		for _, t := range e {
			n += terms(t)
		}
	case filter.Or:
		for _, t := range e {
			n += terms(t)
		}
	case filter.Not:
		n = terms(e.Expr)
	case filter.ValuePath:
		n = terms(e.Filter)
	default:
		n = 1
	}
	return n
}
