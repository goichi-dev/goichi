package graphql

import (
	"context"
	"errors"
	"time"

	gql "github.com/99designs/gqlgen/graphql"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/gqlerror"
	"github.com/vektah/gqlparser/v2/parser"
)

const (
	maxTokens          = 10000
	maxFields          = 1000
	maxCachedQuery     = 16 << 10
	maxSelections      = 50000
	introspectionDepth = 20
)

// smallCache leaves out long queries, so clients cannot fill the memory with
// them.
type smallCache[T any] struct {
	gql.Cache[T]
	size func(key string, value T) int
}

func (c smallCache[T]) Add(ctx context.Context, key string, value T) {
	if c.size(key, value) <= maxCachedQuery {
		c.Cache.Add(ctx, key, value)
	}
}

// fieldLimit refuses a query with too many fields before it is validated:
// validation compares fields with each other, which takes the square of their
// number.
type fieldLimit struct{ parsed gql.Cache[*ast.QueryDocument] }

var _ interface {
	gql.HandlerExtension
	gql.OperationParameterMutator
} = fieldLimit{}

func (fieldLimit) ExtensionName() string               { return "GoichiFieldLimit" }
func (fieldLimit) Validate(gql.ExecutableSchema) error { return nil }

func (l fieldLimit) MutateOperationParameters(ctx context.Context, req *gql.RawParams) *gqlerror.Error {
	if len(req.Query) <= 2*maxFields {
		return nil
	}
	if _, ok := l.parsed.Get(ctx, req.Query); ok {
		return nil
	}
	doc, err := parser.ParseQueryWithTokenLimit(&ast.Source{Input: req.Query}, maxTokens)
	if err != nil {
		return nil
	}
	n := 0
	for _, op := range doc.Operations {
		n += selections(op.SelectionSet)
	}
	for _, f := range doc.Fragments {
		n += selections(f.SelectionSet)
	}
	if n > maxFields {
		return gqlerror.Errorf("query has %d fields, the limit is %d", n, maxFields)
	}
	return nil
}

func selections(set ast.SelectionSet) int {
	n := len(set)
	for _, sel := range set {
		switch sel := sel.(type) {
		case *ast.Field:
			n += selections(sel.SelectionSet)
		case *ast.InlineFragment:
			n += selections(sel.SelectionSet)
		}
	}
	return n
}

// shapeLimit refuses a query that nests deeper than depth, or that fragments
// used many times over unfold into a huge one. It runs before the complexity
// limit, which walks the unfolded query.
type shapeLimit struct{ depth int }

type shape struct{ depth, meta, size int }

var _ interface {
	gql.HandlerExtension
	gql.OperationContextMutator
} = shapeLimit{}

func (shapeLimit) ExtensionName() string               { return "GoichiShapeLimit" }
func (shapeLimit) Validate(gql.ExecutableSchema) error { return nil }

func (l shapeLimit) MutateOperationContext(_ context.Context, op *gql.OperationContext) *gqlerror.Error {
	got := measure(op.Operation.SelectionSet, map[*ast.FragmentDefinition]shape{})
	if got.size > maxSelections {
		return gqlerror.Errorf("query is too large")
	}
	if l.depth > 0 && got.depth > l.depth {
		return gqlerror.Errorf("query is nested %d levels deep, the limit is %d", got.depth, l.depth)
	}
	if l.depth > 0 && got.meta > max(l.depth, introspectionDepth) {
		return gqlerror.Errorf("introspection query is nested too deep")
	}
	return nil
}

// timeLimit ends the context of a query or mutation after its duration. A
// subscription lives for as long as its client.
type timeLimit time.Duration

var _ interface {
	gql.HandlerExtension
	gql.OperationInterceptor
} = timeLimit(0)

func (timeLimit) ExtensionName() string               { return "GoichiTimeLimit" }
func (timeLimit) Validate(gql.ExecutableSchema) error { return nil }

func (l timeLimit) InterceptOperation(ctx context.Context, next gql.OperationHandler) gql.ResponseHandler {
	if gql.GetOperationContext(ctx).Operation.Operation == ast.Subscription {
		return next(ctx)
	}
	limited, cancel := context.WithTimeout(ctx, time.Duration(l))
	responses := next(limited)
	ended := false
	return func(ctx context.Context) *gql.Response {
		if ended {
			return nil
		}
		res := responses(ctx)
		ended = res == nil || res.HasNext == nil || !*res.HasNext
		if res == nil && errors.Is(limited.Err(), context.DeadlineExceeded) {
			res = &gql.Response{Errors: gqlerror.List{gqlerror.Errorf("query timed out")}}
		}
		if ended {
			cancel()
		}
		return res
	}
}

func measure(set ast.SelectionSet, seen map[*ast.FragmentDefinition]shape) shape {
	var total shape
	for _, sel := range set {
		var s shape
		switch sel := sel.(type) {
		case *ast.Field:
			s = measure(sel.SelectionSet, seen)
			s.size++
			if sel.Name == "__schema" || sel.Name == "__type" {
				s.meta = s.depth + 1
				s.depth = 0
			} else {
				s.depth++
			}
		case *ast.InlineFragment:
			s = measure(sel.SelectionSet, seen)
		case *ast.FragmentSpread:
			if sel.Definition == nil {
				continue
			}
			known, ok := seen[sel.Definition]
			if !ok {
				known = measure(sel.Definition.SelectionSet, seen)
				seen[sel.Definition] = known
			}
			s = known
			s.size++
		}
		total.depth = max(total.depth, s.depth)
		total.meta = max(total.meta, s.meta)
		total.size = min(total.size+s.size, maxSelections+1)
	}
	return total
}
