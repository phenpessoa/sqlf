package pgparse

import (
	"errors"
	"strings"
	"testing"
)

func TestDeepStatementsAreRefused(t *testing.T) {
	const n = 30_000 // the native parser crashes from about 24,000
	for name, sql := range map[string]string{
		"operator":    "select 1" + strings.Repeat(" + 1", n),
		"cast":        "select 1" + strings.Repeat("::int", n),
		"calls":       "select 1" + strings.Repeat(" + f(1, 2)", n),
		"case":        "select 1" + strings.Repeat(" + case when a and b then 1, 2 end", n),
		"postfix":     "select a" + strings.Repeat(" isnull", n),
		"join":        "select 1 from a" + strings.Repeat(" join b on x = 1 and y", n),
		"between":     "select a" + strings.Repeat(" between 1 and 2 isnull", n),
		"subscript":   "select (a" + strings.Repeat(" + 1", n) + ")[1]",
		"not between": "select a" + strings.Repeat(" not between -1 and - 2 isnull", n),
		"label":       "select a.case" + strings.Repeat(" + b.end", n),
		"join using":  "select 1 from a" + strings.Repeat(" natural join b", n),
		"union":       "select 1, 2" + strings.Repeat(" union all select 3, 4", n),
		"subselect":   "select (select 1" + strings.Repeat(" + 1", n) + ")",
		"mixed":       "select 1" + strings.Repeat(" + 1", n/2) + " + (1" + strings.Repeat(" + 1", n/2) + ")",
		"second":      "select 'é'; select 1" + strings.Repeat(" + 1", n),
	} {
		var pe *Error
		if _, _, err := ParseAndScan(sql); !errors.As(err, &pe) || pe.Cursorpos == 0 {
			t.Errorf("%s: ParseAndScan = %.100v, want an error with a position", name, err)
		}
		if _, err := ParseTree(sql); !errors.As(err, &pe) {
			t.Errorf("%s: ParseTree = %.100v, want an error", name, err)
		}
	}
}

func TestLongStatementsAreAccepted(t *testing.T) {
	const n = 30_000
	for name, sql := range map[string]string{
		"list":       "select 1" + strings.Repeat(", -1 + a", n),
		"and":        "select a = 1" + strings.Repeat(" and b = 1", n),
		"or":         "select a = 1" + strings.Repeat(" or b = 1 and not c", n),
		"values":     "insert into t values (1, -2)" + strings.Repeat(", (1 + 1, -2)", n),
		"case":       "select case" + strings.Repeat(" when a = 1 then -1", n) + " end",
		"from":       "select 1 from a" + strings.Repeat(", b join c on d = e", n),
		"labels":     strings.Repeat("select a.case, 1 as case, b case from t;\n", n),
		"operators":  "select 1" + strings.Repeat(" + -1 * 2 ^ 3 || 2::int", 2_500),
		"zones":      "select a" + strings.Repeat(" at time zone 'x'", 3_000),
		"unions":     "select 1, 2" + strings.Repeat(" union all select -3, 4", 9_900),
		"statements": strings.Repeat("select a + 1 from b join c on d = e;\n", n),
	} {
		if _, _, err := ParseAndScan(sql); err != nil {
			t.Errorf("%s: %.200v", name, err)
		}
	}
}
