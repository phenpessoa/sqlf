package printer

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/phenpessoa/sqlf/internal/pgparse"

	pg "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// forcesBreak walks common nodes by hand. It must agree with the walk that
// visits every field.
func TestForcesBreakMatchesReflection(t *testing.T) {
	srcs := []string{
		"select a::numeric(10, 2), f(case when a then b end), g(a order by (select 1)), sum(a) filter (where exists (select 1))",
		"select count(*) over (partition by case when a then 1 end), array[(select 1)], (select 1) is null, a in (1, (select 2))",
		"select coalesce(a, case a when 1 then 2 end), row(1, (select 1)), not a, a[(select 1)], greatest(a, (select 2))",
	}
	paths, _ := filepath.Glob("../format/testdata/*/input.sql")
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		srcs = append(srcs, strings.TrimPrefix(string(b), "\xef\xbb\xbf"))
	}
	broken, plain := 0, 0
	var visit func(m protoreflect.Message)
	visit = func(m protoreflect.Message) {
		if n, ok := m.Interface().(*pg.Node); ok {
			got, want := forcesBreak(n), holdsBreak(m)
			if got != want {
				t.Errorf("forcesBreak = %v, want %v for %v", got, want, n)
			}
			if want {
				broken++
			} else {
				plain++
			}
		}
		m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
			switch {
			case fd.IsList() && fd.Message() != nil:
				for i := range v.List().Len() {
					visit(v.List().Get(i).Message())
				}
			case fd.Message() != nil:
				visit(v.Message())
			}
			return true
		})
	}
	for _, src := range srcs {
		stmts, err := pgparse.Parse(src)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range stmts {
			visit(s.ProtoReflect())
		}
	}
	if broken < 20 || plain < 100 {
		t.Fatalf("too few nodes checked: %d and %d", broken, plain)
	}
}

// Nested expressions too long for one line used to take time exponential in
// their depth.
func TestDeepNestingIsFast(t *testing.T) {
	e := "some_quite_long_column_name"
	for i := range 40 {
		e = fmt.Sprintf("another_long_column_name_%d + third_long_operand_name * (%s - fourth_long_name_%d)", i, e, i)
	}
	stmts, err := pgparse.Parse("select " + e)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := Print(Stmt{Node: stmts[0].Stmt})
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("still printing after 20 seconds")
	}
}
