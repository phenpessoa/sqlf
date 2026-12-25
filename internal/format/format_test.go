package format

import (
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/phenpessoa/sqlf/internal/pgparse"
)

var update = flag.Bool("update", false, "rewrite want.sql files with the current output")

// TestGolden formats testdata/<case>/input.sql and compares the result with
// want.sql byte for byte. Formatting want.sql must give want.sql again.
func TestGolden(t *testing.T) {
	dirs, err := filepath.Glob("testdata/*")
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range dirs {
		t.Run(filepath.Base(dir), func(t *testing.T) {
			input, err := os.ReadFile(filepath.Join(dir, "input.sql"))
			if err != nil {
				t.Fatal(err)
			}
			got, err := Format(string(input))
			if err != nil {
				t.Fatalf("Format: %v", err)
			}
			wantPath := filepath.Join(dir, "want.sql")
			if *update {
				if err := os.WriteFile(wantPath, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(wantPath)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Errorf("output differs from want.sql\n--- got\n%s\n--- want\n%s", got, want)
			}
			again, err := Format(string(want))
			if err != nil {
				t.Fatalf("Format(want): %v", err)
			}
			if again != string(want) {
				t.Errorf("not idempotent\n--- format(want)\n%s\n--- want\n%s", again, want)
			}
		})
	}
}

func TestParseError(t *testing.T) {
	src := "CREATE TABLE t (id INT);\n\nDROP TABLE IS EXISTS t;\n"
	_, err := Format(src)
	var fe *Error
	if !errors.As(err, &fe) {
		t.Fatalf("want *Error, got %v", err)
	}
	if fe.Line != 3 || fe.Col != 12 {
		t.Errorf("position = %d:%d, want 3:12 (%s)", fe.Line, fe.Col, fe.Msg)
	}
}

func TestNULByte(t *testing.T) {
	for _, src := range []string{"select 1;\n\x00select   2;\n", "\xef\xbb\xbfselect 1;\n\x00"} {
		out, err := Format(src)
		var fe *Error
		if !errors.As(err, &fe) || fe.Line != 2 || fe.Col != 1 {
			t.Errorf("Format(%q) = %q, %v; want an error at 2:1", src, out, err)
		}
	}
}

func TestErrorPosition(t *testing.T) {
	for _, tt := range []struct {
		src       string
		line, col int
	}{
		{"select 1 from a x y z;", 1, 19},
		{"select 'é' from a x y z;", 1, 21},
		{"select 'ééééé',\n from é x y z;", 2, 2},
		{"-- 日本\nselect 1;\nselect 'é' from a x y z;", 3, 21},
		{"select 1;\n-- é\x00", 2, 5},
		{"select 'é", 1, 8},
		{"-- \xe9\xe9\xe9\xe9\n select 1 from a x y z;", 2, 20},
		{"select 1; -- \xe9\ninsert into t values ('caf\xe9', '\xe9');", 2, 27},
		{"create function f() returns int language plpgsql as $$ begin return '\xe9'; end $$;", 1, 70},
		{"select 1;\n-- c\n select 1" + strings.Repeat(" union select 1", 9_995) + ";", 3, 2},
		{"select 1;\n select 1" + strings.Repeat(" + 1", 6_000) + ";", 2, 20_011},
		{"select 1;\n select " + strings.Repeat("(select ", 1_900) + "1" + strings.Repeat(")", 1_900) + ";", 2, 2},
	} {
		_, err := Format(tt.src)
		var fe *Error
		if !errors.As(err, &fe) || fe.Line != tt.line || fe.Col != tt.col {
			t.Errorf("Format(%.40q) = %v, want an error at %d:%d", tt.src, err, tt.line, tt.col)
		}
	}
}

// The grammar accepts functions without a body, but the plpgsql parser
// aborts the process on them.
func TestFunctionWithoutBody(t *testing.T) {
	got, err := Format("create function f()   returns int language plpgsql;")
	if want := "CREATE FUNCTION f() RETURNS INT LANGUAGE plpgsql;\n"; err != nil || got != want {
		t.Errorf("Format = %q, %v; want %q", got, err, want)
	}
}

// plpgsql ends an expression at the first THEN or WHEN outside parentheses,
// and the printer drops the outer ones.
func TestCaseInCondition(t *testing.T) {
	for _, body := range []string{
		"if (a or case when b then c end) then null; end if;",
		"if a then null; elsif (case when b then c end) then null; end if;",
		"case (case when b then 1 end) when 1 then null; end case;",
		"case when (case when b then c end) then null; end case;",
		"case 1 when (case when b then 1 end), 2 then null; end case;",
	} {
		src := "create function f(a bool, b bool, c bool) returns void as $$ begin " + body + " end $$ language plpgsql;"
		out, err := Format(src)
		if err != nil {
			t.Errorf("%s: %v", body, err)
			continue
		}
		if again, err := Format(out); err != nil || again != out {
			t.Errorf("%s: formatting again gives %v\n%s\nafter\n%s", body, err, again, out)
		}
	}
}

func TestCaseInBracketsNeedsNoParentheses(t *testing.T) {
	src := "create function f(b bool) returns void as $$ begin if array[case when b then 1 end] is null then null; end if; end $$ language plpgsql;"
	out, err := Format(src)
	if err != nil || strings.Contains(out, "IF (") {
		t.Errorf("%v\n%s", err, out)
	}
}

func TestFunctionBodiesAreAccepted(t *testing.T) {
	for _, body := range []string{
		"declare c pg_catalog.int4; d pg_catalog.varchar(3)[]; begin null; end",
		"declare x int; begin x := 1" + strings.Repeat(" + 1", 5_100) + "; end",
	} {
		if len(body) > 10_000 && !pgparse.Native {
			continue
		}
		if _, err := Format("create function f() returns void as $$ " + body + " $$ language plpgsql;"); err != nil {
			t.Errorf("%.60s: %v", body, err)
		}
	}
}

func TestJSONTablePathName(t *testing.T) {
	src := "select   * from json_table('{}'::jsonb,   '$' as p columns (a int path '$.a'));"
	if _, err := Format(src); err != nil {
		t.Error(err)
	}
}

func BenchmarkFormat(b *testing.B) {
	for _, file := range []string{"input.sql", "want.sql"} {
		b.Run(file, func(b *testing.B) {
			paths, err := filepath.Glob("testdata/*/" + file)
			if err != nil {
				b.Fatal(err)
			}
			var srcs []string
			size := 0
			for _, p := range paths {
				src, err := os.ReadFile(p)
				if err != nil {
					b.Fatal(err)
				}
				srcs = append(srcs, string(src))
				size += len(src)
			}
			b.SetBytes(int64(size))
			b.ReportAllocs()
			for b.Loop() {
				for _, src := range srcs {
					if _, err := Format(src); err != nil {
						b.Fatal(err)
					}
				}
			}
		})
	}
}
