package safety

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v6"

	"github.com/phenpessoa/sqlf/internal/pgparse"
)

func stmtText(src string, raw *pg.RawStmt) string {
	start := int(raw.StmtLocation)
	end := len(src)
	if raw.StmtLen > 0 {
		end = start + int(raw.StmtLen)
	}
	return src[start:end]
}

// functionBody returns the language and the body string of a function
// with a string body, or "" when the statement is something else.
func functionBody(n *pg.Node) (lang, body string, ok bool) {
	f := n.GetCreateFunctionStmt()
	if f == nil {
		return "", "", false
	}
	for _, o := range f.Options {
		d := o.GetDefElem()
		switch d.GetDefname() {
		case "language":
			lang = d.GetArg().GetString_().GetSval()
		case "as":
			if l := d.GetArg().GetList(); l != nil && len(l.Items) == 1 {
				body, ok = l.Items[0].GetString_().GetSval(), l.Items[0].GetString_() != nil
			}
		}
	}
	return lang, body, ok
}

// clearCheckedBody blanks the body of plpgsql and sql functions; checkBody
// compares those bodies by their own parse trees.
func clearCheckedBody(f *pg.CreateFunctionStmt) {
	n := &pg.Node{Node: &pg.Node_CreateFunctionStmt{CreateFunctionStmt: f}}
	lang, _, ok := functionBody(n)
	if !ok || (lang != "plpgsql" && lang != "sql") {
		return
	}
	for _, o := range f.Options {
		if d := o.GetDefElem(); d.GetDefname() == "as" {
			d.GetArg().GetList().Items[0].GetString_().Sval = ""
		}
	}
}

// checkBody compares the bodies of two function statements.
func checkBody(inText, outText string, a, b *pg.Node) error {
	lang, bodyA, ok := functionBody(a)
	_, bodyB, _ := functionBody(b)
	if !ok || (lang != "plpgsql" && lang != "sql") {
		return nil
	}
	ca, err := comments(bodyA)
	if err != nil {
		return nil // an unscannable body was kept as it was
	}
	cb, err := comments(bodyB)
	if err != nil || !slices.Equal(ca, cb) {
		return fmt.Errorf("formatting would change the comments in the function body")
	}
	if lang == "sql" {
		same, errA, errB := sameSQL(bodyA, bodyB)
		if errA != nil || errB != nil {
			same = bodyA == bodyB
		}
		if !same {
			return fmt.Errorf("formatting would change the function body")
		}
		return nil
	}

	ja, errA := pgparse.PLpgSQLToJSON(inText)
	jb, errB := pgparse.PLpgSQLToJSON(outText)
	if errA != nil {
		// The body does not compile as plpgsql; it must be kept verbatim.
		if bodyA != bodyB {
			return fmt.Errorf("formatting changed a function body that does not parse")
		}
		return nil
	}
	if errB != nil {
		return fmt.Errorf("formatted function body does not parse: %w", errB)
	}
	var va, vb any
	if err := json.Unmarshal([]byte(ja), &va); err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(jb), &vb); err != nil {
		return err
	}
	if !sameValue(va, vb) {
		return fmt.Errorf("formatting would change the function body")
	}
	return nil
}

// sameSQL reports whether two SQL texts parse to the same trees in
// canonical form, and the parse error of each text.
func sameSQL(a, b string) (same bool, errA, errB error) {
	ta, errA := pgparse.ParseTree(a)
	tb, errB := pgparse.ParseTree(b)
	if errA != nil || errB != nil {
		return false, errA, errB
	}
	if ta.Len() != tb.Len() {
		return false, nil, nil
	}
	same = true
	for i := range ta.Len() {
		if ta.SameStmt(tb, i) {
			continue
		}
		sa, errA := ta.Stmt(i)
		sb, errB := tb.Stmt(i)
		if errA != nil || errB != nil {
			return false, errA, errB
		}
		// Keep going after a difference: a later statement that cannot be
		// decoded is an error, whatever comes before it.
		same = sameNode(sa.Stmt, sb.Stmt) && same
	}
	return same, nil, nil
}

// ignoredKey reports whether a key of the plpgsql tree says nothing about
// what the function does. Line numbers move with the layout. Record fields
// (NEW."end") and the slot numbers that point at datums depend on how
// references were spelled, not on what they mean; names, types and SQL text
// are still compared.
func ignoredKey(k string) bool {
	switch k {
	case "lineno", "varno", "dno", "recparentno", "new_varno", "old_varno", "curvar", "cursor_explicit_argrow":
		return true
	}
	return false
}

func meaningfulKeys(m map[string]any) int {
	n := 0
	for k := range m {
		if !ignoredKey(k) {
			n++
		}
	}
	return n
}

// sameValue compares two decoded plpgsql trees.
func sameValue(a, b any) bool {
	switch a := a.(type) {
	case map[string]any:
		b, ok := b.(map[string]any)
		if !ok || meaningfulKeys(a) != meaningfulKeys(b) {
			return false
		}
		for k, x := range a {
			if ignoredKey(k) {
				continue
			}
			y, ok := b[k]
			if !ok {
				return false
			}
			sa, okA := x.(string)
			sb, okB := y.(string)
			if okA && okB && sa == sb {
				continue
			}
			switch {
			case k == "query" && okA && okB:
				// The parse modes are equal, or comparing them fails.
				mode, _ := a["parseMode"].(float64)
				if !sameQuery(sa, sb, int(mode)) {
					return false
				}
			case k == "typname" && okA && okB:
				if !sameTypeText(sa, sb) {
					return false
				}
			default:
				if !sameValue(x, y) {
					return false
				}
			}
		}
		return true
	case []any:
		b, ok := b.([]any)
		if !ok {
			return false
		}
		a, b = withoutRecordFields(a), withoutRecordFields(b)
		return slices.EqualFunc(a, b, sameValue)
	}
	return a == b
}

func withoutRecordFields(list []any) []any {
	return slices.DeleteFunc(list, func(x any) bool {
		m, ok := x.(map[string]any)
		return ok && m["PLpgSQL_recfield"] != nil
	})
}

// Parse modes of PLpgSQL_expr, from PostgreSQL's parser.h.
const (
	rawParseDefault     = 0
	rawParsePlpgsqlExpr = 2
)

// sameQuery compares two different SQL texts of a plpgsql tree. Texts that
// do not parse are only equal when they are the same text.
func sameQuery(a, b string, mode int) bool {
	switch mode {
	case rawParseDefault:
		same, _, _ := sameSQL(a, b)
		return same
	case rawParsePlpgsqlExpr:
		return sameExpr(a, b)
	}
	// Assignments: target := expr, or target = expr.
	targetA, valueA, okA := splitAssignment(a)
	targetB, valueB, okB := splitAssignment(b)
	return okA && okB && sameExpr(targetA, targetB) && sameExpr(valueA, valueB)
}

func sameExpr(a, b string) bool {
	if strings.TrimSpace(a) == strings.TrimSpace(b) {
		return true
	}
	same, _, _ := sameSQL("SELECT "+a, "SELECT "+b)
	return same
}

func splitAssignment(q string) (target, value string, ok bool) {
	toks, err := pgparse.Scan(q)
	if err != nil {
		return "", "", false
	}
	depth := 0
	for _, t := range toks {
		switch t.Kind {
		case pg.Token_ASCII_40, pg.Token_ASCII_91:
			depth++
		case pg.Token_ASCII_41, pg.Token_ASCII_93:
			depth--
		case pg.Token_COLON_EQUALS, pg.Token_ASCII_61:
			if depth == 0 {
				return q[:t.Start], q[t.End:], true
			}
		}
	}
	return "", "", false
}

// sameTypeText compares two different type names of a plpgsql tree.
func sameTypeText(a, b string) bool {
	const catalog = "pg_catalog."
	qualA, qualB := strings.HasPrefix(a, catalog), strings.HasPrefix(b, catalog)
	same, errA, errB := sameSQL("SELECT NULL::"+a, "SELECT NULL::"+b)
	if same {
		return true
	}
	if !qualA && !qualB && (errA == nil || errB == nil) {
		return false
	}
	if !qualA {
		a = foldTypeText(a)
	}
	if !qualB {
		b = foldTypeText(b)
	}
	return a == b
}

// foldTypeText normalizes a type name that is not an SQL type, such as
// t.a%TYPE.
func foldTypeText(t string) string {
	t = strings.TrimSpace(t)
	if !strings.Contains(t, `"`) {
		t = strings.ToLower(t)
	}
	return t
}
