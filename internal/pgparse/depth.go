package pgparse

import pg "github.com/pganalyze/pg_query_go/v6"

// maxDepth is the depth from which the protobuf library refuses to decode a
// message. Deeper statements could never be formatted, and from about 48,000
// they overflow the stack of the native parser, which ends the process.
const maxDepth = 10_000

const tooDeep = "statement is nested too deeply to parse"

// checkDepth returns an error if a statement of sql is nested too deeply to
// parse. The grammar itself limits brackets and prefix operators, but not
// chains such as 1 + 1 + 1, where each operator adds a level.
func checkDepth(sql string, toks []Token) error {
	t := deepToken(toks)
	if t == nil {
		return nil
	}
	pos := 1
	for off := 0; off < t.Start; pos++ {
		off += charLen(sql[off])
	}
	return &Error{Message: tooDeep, Cursorpos: pos}
}

// The number of nested messages that a construct adds.
const (
	opDepth      = 2
	joinDepth    = 2
	setOpDepth   = 1
	bracketDepth = 1 // at least
)

// The precedence of operators, from gram.y. AND and OR are not in it, because
// the parser makes flat lists of them.
const (
	precNot = iota + 1
	precIs
	precCompare
	precLike // and BETWEEN, IN
	precOp   // all other symbols
	precAdd
	precMul
	precPow
	precAt
	precCollate
	precSign
	precCast
)

// depthMeter computes the depth of the syntax tree from the tokens. It is an
// operator precedence parser that keeps only the depths of the operands.
type depthMeter struct {
	levels []level
	ops    []openOp // of all levels
	expr   int      // the depth of the operand before the current token
}

// level is a pair of brackets or a CASE expression, or the statement.
type level struct {
	isCase bool
	ops    int // the first of its operators in depthMeter.ops
	before int // the depth of what the bracket belongs to, as in (a)[1]
	expr   int // the deepest expression since the last comma or SELECT
	joins  int // since the last comma or SELECT
	item   int // the deepest expression or join before that
	setOps int
}

// openOp is an operator whose right operand is not complete.
type openOp struct {
	prec    int
	left    int  // the depth of its left operand
	between bool // it is a BETWEEN before its AND
}

// deepToken returns the token at which the depth reaches maxDepth, or nil.
func deepToken(toks []Token) *Token {
	m := depthMeter{levels: []level{{}}}
	var prev pg.Token
	var last *Token
	for i := range toks {
		t := &toks[i]
		if t.IsComment() {
			continue
		}
		kind := t.Kind
		if prev == pg.Token_ASCII_46 || // .
			prev == pg.Token_AS && t.KeywordKind != pg.KeywordKind_NO_KEYWORD ||
			prev == pg.Token_IDENT && kind == pg.Token_CASE {
			kind = pg.Token_IDENT // a name, whatever it looks like
		}
		if kind == pg.Token_NOT && !startsOperand(prev) {
			continue // part of the next operator, as in NOT LIKE, or of IS
		}
		if m.add(kind, prev) >= maxDepth {
			return t
		}
		prev, last = kind, t
	}
	for len(m.levels) > 1 {
		m.closeLevel()
	}
	if m.endItem() >= maxDepth {
		return last
	}
	return nil
}

// add takes the next token and returns the depth of what it completes.
func (m *depthMeter) add(kind, prev pg.Token) int {
	l := &m.levels[len(m.levels)-1]
	switch kind {
	case pg.Token_ASCII_40, pg.Token_ASCII_91, pg.Token_CASE: // ( [
		m.levels = append(m.levels, level{isCase: kind == pg.Token_CASE, ops: len(m.ops), before: m.expr})
		m.expr = 0
	case pg.Token_ASCII_41, pg.Token_ASCII_93, pg.Token_END_P: // ) ]
		if len(m.levels) > 1 && l.isCase == (kind == pg.Token_END_P) {
			m.closeLevel()
		}
	case pg.Token_ASCII_59: // ;
		for len(m.levels) > 1 {
			m.closeLevel()
		}
		depth := m.endItem()
		m.levels[0] = level{}
		return depth
	case pg.Token_ASCII_44, pg.Token_SELECT: // ,
		return m.endItem()
	case pg.Token_UNION, pg.Token_INTERSECT, pg.Token_EXCEPT:
		l.setOps++
		return m.endItem()
	case pg.Token_JOIN:
		l.joins++
		m.endExpr()
		return l.expr + joinDepth*l.joins
	case pg.Token_OR, pg.Token_WHEN, pg.Token_THEN, pg.Token_ELSE,
		pg.Token_WHERE, pg.Token_HAVING, pg.Token_BY, pg.Token_ON:
		m.endExpr()
		return l.expr
	case pg.Token_AND:
		m.reduce(precLike + 1)
		if n := len(m.ops); n > l.ops && m.ops[n-1].between {
			op := &m.ops[n-1]
			op.left, op.between = max(op.left, m.expr), false
			m.expr = 0
			break
		}
		m.endExpr()
		return l.expr
	default:
		infix, prefix := precedence(kind)
		if infix == 0 {
			break
		}
		if startsOperand(prev) {
			// The grammar limits these, so there is no need to count yet.
			m.ops = append(m.ops, openOp{prec: prefix, left: m.expr})
			break
		}
		m.reduce(infix)
		m.ops = append(m.ops, openOp{prec: infix, left: m.expr, between: kind == pg.Token_BETWEEN})
		depth := m.expr
		m.expr = 0
		return depth
	}
	return m.expr
}

// reduce completes the operators of the level that bind at least as tightly as
// prec.
func (m *depthMeter) reduce(prec int) {
	first := m.levels[len(m.levels)-1].ops
	for n := len(m.ops); n > first && m.ops[n-1].prec >= prec; n-- {
		m.expr = max(m.expr, m.ops[n-1].left) + opDepth
		m.ops = m.ops[:n-1]
	}
}

// endExpr completes the expression before a token that starts a sibling.
func (m *depthMeter) endExpr() {
	m.reduce(0)
	l := &m.levels[len(m.levels)-1]
	l.expr = max(l.expr, m.expr)
	m.expr = 0
}

// endItem completes the list item or SELECT clause before a token, and returns
// the depth of the level so far.
func (m *depthMeter) endItem() int {
	m.endExpr()
	l := &m.levels[len(m.levels)-1]
	l.item = max(l.item, l.expr+joinDepth*l.joins)
	l.expr, l.joins = 0, 0
	return l.item + setOpDepth*l.setOps
}

// closeLevel makes the level an operand of the one around it.
func (m *depthMeter) closeLevel() {
	depth := m.endItem() + bracketDepth
	m.expr = max(depth, m.levels[len(m.levels)-1].before)
	m.levels = m.levels[:len(m.levels)-1]
}

// precedence returns the precedence of a token as an infix or postfix operator
// and as a prefix operator, or 0 if it is not an operator.
func precedence(k pg.Token) (infix, prefix int) {
	switch k {
	case pg.Token_NOT:
		return precNot, precNot
	case pg.Token_IS, pg.Token_ISNULL, pg.Token_NOTNULL:
		return precIs, precIs
	case pg.Token_ASCII_60, pg.Token_ASCII_61, pg.Token_ASCII_62, // < = >
		pg.Token_LESS_EQUALS, pg.Token_GREATER_EQUALS, pg.Token_NOT_EQUALS:
		return precCompare, precCompare
	case pg.Token_BETWEEN, pg.Token_IN_P, pg.Token_LIKE, pg.Token_ILIKE, pg.Token_SIMILAR:
		return precLike, precLike
	case pg.Token_Op, pg.Token_OPERATOR, pg.Token_OVERLAPS:
		return precOp, precOp
	case pg.Token_ASCII_43, pg.Token_ASCII_45: // + -
		return precAdd, precSign
	case pg.Token_ASCII_42, pg.Token_ASCII_47, pg.Token_ASCII_37: // * / %
		return precMul, precMul
	case pg.Token_ASCII_94: // ^
		return precPow, precPow
	case pg.Token_AT:
		return precAt, precAt
	case pg.Token_COLLATE:
		return precCollate, precCollate
	case pg.Token_TYPECAST:
		return precCast, precCast
	}
	return 0, 0
}

// startsOperand reports whether an operator right after the token is surely a
// prefix operator.
func startsOperand(k pg.Token) bool {
	switch k {
	case pg.Token_ASCII_40, pg.Token_ASCII_91, pg.Token_ASCII_44, // ( [ ,
		pg.Token_SELECT, pg.Token_WHERE, pg.Token_ON, pg.Token_HAVING, pg.Token_BY, pg.Token_AND, pg.Token_OR,
		pg.Token_CASE, pg.Token_WHEN, pg.Token_THEN, pg.Token_ELSE:
		return true
	case pg.Token_IS, pg.Token_ISNULL, pg.Token_NOTNULL:
		return false
	}
	infix, _ := precedence(k)
	return infix != 0
}
