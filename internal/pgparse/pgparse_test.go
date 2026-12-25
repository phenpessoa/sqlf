package pgparse

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	pg "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/proto"
)

func corpus(t *testing.T) []string {
	t.Helper()
	paths, err := filepath.Glob("../format/testdata/*/*.sql")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no testdata: %v", err)
	}
	var out []string
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, strings.TrimPrefix(string(b), "\xef\xbb\xbf"))
	}
	return out
}

// The hand-written decoders must agree with the protobuf library.
func TestDecodersMatchProtobuf(t *testing.T) {
	for _, src := range corpus(t) {
		b, err := scanToProtobuf(src)
		if err != nil {
			t.Fatal(err)
		}
		var want pg.ScanResult
		if err := proto.Unmarshal(b, &want); err != nil {
			t.Fatal(err)
		}
		tree, got, err := ParseAndScan(src)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(want.Tokens) {
			t.Fatalf("%d tokens, want %d", len(got), len(want.Tokens))
		}
		for i, w := range want.Tokens {
			if g := (Token{int(w.Start), int(w.End), w.Token, w.KeywordKind}); got[i] != g {
				t.Fatalf("token %d = %+v, want %+v", i, got[i], g)
			}
		}

		if b, err = parseToProtobuf(src); err != nil {
			t.Fatal(err)
		}
		var wantTree pg.ParseResult
		if err := proto.Unmarshal(b, &wantTree); err != nil {
			t.Fatal(err)
		}
		stmts, err := tree.Stmts()
		if err != nil {
			t.Fatal(err)
		}
		if !proto.Equal(&pg.ParseResult{Version: wantTree.Version, Stmts: stmts}, &wantTree) {
			t.Fatalf("trees differ for:\n%s", src)
		}
	}
}

func TestSameStmt(t *testing.T) {
	tests := []struct {
		a, b string
		same bool
	}{
		{"select a, 'x' from t where b = 1", "  SELECT a ,\n 'x'\nFROM t WHERE b=1", true},
		{"create function f() returns int as 'x' language sql", "create  function f()\nreturns int as 'x'   language sql", true},
		{"notify c, 'p'", "notify   c,   'p'", true},
		{"create subscription s connection 'c' publication p", "create  subscription s  connection  'c' publication p", true},
		{"select * from json_table('{}'::jsonb, '$' as p columns (a int path '$.a'))",
			"select  *  from json_table('{}'::jsonb,   '$' as p columns (a int path '$.a'))", true},
		{"select * from json_table('{}'::jsonb, '$' as p columns (a int path '$.a'))",
			"select * from json_table('{}'::jsonb, '$' as q columns (a int path '$.a'))", false},
		{"select 1", "select 2", false},
		{"select 0", "select 1", false},
		{"select a", "select a, a", false},
		{"select a", "select a as a", false},
		{"select 'a'", `select "a"`, false},
		{"select a from t", "select a from only t", false},
		{"select 1", "delete from t", false},
	}
	for _, tt := range tests {
		a, err := ParseTree(tt.a)
		if err != nil {
			t.Fatal(err)
		}
		b, err := ParseTree(tt.b)
		if err != nil {
			t.Fatal(err)
		}
		if a.SameStmt(b, 0) != tt.same || b.SameStmt(a, 0) != tt.same {
			t.Errorf("SameStmt(%q, %q) != %v", tt.a, tt.b, tt.same)
		}
	}
}
