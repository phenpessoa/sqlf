// Package pgparse is the only door to the PostgreSQL parser. It picks the
// fastest libpg_query build available and decodes no more of its protobuf
// results than the callers need.
package pgparse

import (
	"errors"
	"strings"

	"github.com/phenpessoa/sqlf/internal/par"

	pg "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

// Error is a syntax error reported by the parser. Cursorpos counts
// characters from 1, and is 0 when the error has no position. ByteOffset
// converts it.
type Error = backendError

// ByteOffset converts a Cursorpos, which must not be 0, to an offset in sql.
func ByteOffset(sql string, cursorpos int) int {
	off := 0
	for n := 1; n < cursorpos && off < len(sql); n++ {
		off += charLen(sql[off])
	}
	return min(off, len(sql))
}

// charLen returns the length of a character as the parser sees it, from the
// first byte alone, so that it is the same in text that is not valid UTF-8.
func charLen(first byte) int {
	switch {
	case first&0xe0 == 0xc0:
		return 2
	case first&0xf0 == 0xe0:
		return 3
	case first&0xf8 == 0xf0:
		return 4
	}
	return 1
}

// CrashError is the value that every function of this package panics with
// once the WebAssembly parser has crashed. It is not returned as an error,
// because callers take those as answers, such as "this is not valid SQL". A
// crash of the native parser ends the process instead.
type CrashError struct {
	Reason  string
	Earlier bool // the crash was in an earlier call
}

// Secondary makes par.Each prefer the crash itself to its consequences.
func (e *CrashError) Secondary() bool { return e.Earlier }

func (e *CrashError) Error() string {
	const hint = "a statement may be nested too deeply for sqlf built without cgo"
	if e.Earlier {
		return "not formatted, because the parser crashed earlier in this run (" + e.Reason + "): " + hint
	}
	return "the parser crashed (" + e.Reason + "): " + hint
}

var errWire = errors.New("malformed parser result")

// Tree is a parse result, kept in protobuf wire form until a statement is
// needed.
type Tree struct {
	stmts [][]byte // one encoded RawStmt per statement
}

// Field numbers of pg_query.ParseResult, RawStmt, ScanResult and ScanToken.
const (
	parseResultStmts = 2
	rawStmtLocation  = 2

	scanResultTokens     = 2
	scanTokenStart       = 1
	scanTokenEnd         = 2
	scanTokenToken       = 4
	scanTokenKeywordKind = 5
)

// ParseTree parses sql without decoding its statements.
func ParseTree(sql string) (Tree, error) {
	// A shorter text cannot nest that deeply.
	if len(sql) >= maxDepth {
		tree, _, err := ParseAndScan(sql)
		return tree, err
	}
	return parseTree(sql)
}

func parseTree(sql string) (Tree, error) {
	b, err := parseToProtobuf(sql)
	if err != nil {
		return Tree{}, err
	}
	var t Tree
	for len(b) > 0 {
		f, rest, ok := nextField(b)
		if !ok {
			return Tree{}, errWire
		}
		if f.num == parseResultStmts && f.typ == protowire.BytesType {
			t.stmts = append(t.stmts, f.bytes)
		}
		b = rest
	}
	return t, nil
}

// Len returns the number of statements.
func (t Tree) Len() int { return len(t.stmts) }

// DecodeError reports a statement that the protobuf library cannot decode. The
// parser made the message, so the reason is its depth or a string that is not
// UTF-8.
type DecodeError struct {
	Start       int // byte offset of the statement, or of white space before it
	InvalidUTF8 bool
}

func (e *DecodeError) Error() string {
	if e.InvalidUTF8 {
		return "invalid UTF-8"
	}
	return tooDeep
}

// Stmt decodes statement i. Every call returns a new message.
func (t Tree) Stmt(i int) (*pg.RawStmt, error) {
	raw := &pg.RawStmt{}
	if err := proto.Unmarshal(t.stmts[i], raw); err != nil {
		// The library has no other way to tell these errors apart.
		return nil, &DecodeError{Start: t.start(i), InvalidUTF8: strings.Contains(err.Error(), "UTF-8")}
	}
	return raw, nil
}

func (t Tree) start(i int) int {
	for b := t.stmts[i]; len(b) > 0; {
		f, rest, ok := nextField(b)
		if !ok {
			break
		}
		if f.num == rawStmtLocation && f.typ == protowire.VarintType {
			return int(int32(f.varint))
		}
		b = rest
	}
	return 0
}

// Stmts decodes all statements.
func (t Tree) Stmts() ([]*pg.RawStmt, error) {
	out := make([]*pg.RawStmt, len(t.stmts))
	errs := make([]error, len(t.stmts))
	par.Each(len(out), func(i int) { out[i], errs[i] = t.Stmt(i) })
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// SameStmt reports whether statement i of t and of o are the same tree
// apart from source positions. It compares the encoded messages, which is
// much cheaper than decoding them.
func (t Tree) SameStmt(o Tree, i int) bool {
	return sameMessage(rawStmtInfo(), t.stmts[i], o.stmts[i])
}

// Parse parses sql and decodes all of its statements.
func Parse(sql string) ([]*pg.RawStmt, error) {
	t, err := ParseTree(sql)
	if err != nil {
		return nil, err
	}
	return t.Stmts()
}

// PLpgSQLToJSON parses a CREATE FUNCTION statement with a plpgsql body.
func PLpgSQLToJSON(sql string) (string, error) { return plpgsqlToJSON(sql) }

// Token is a scanner token; Start and End are byte offsets.
type Token struct {
	Start, End  int
	Kind        pg.Token
	KeywordKind pg.KeywordKind
}

// IsComment reports whether the token is a -- or /* */ comment.
func (t Token) IsComment() bool {
	return t.Kind == pg.Token_SQL_COMMENT || t.Kind == pg.Token_C_COMMENT
}

// ParseAndScan returns the results of ParseTree and Scan for the same text.
// A parse error wins over a scan error.
func ParseAndScan(sql string) (Tree, []Token, error) {
	toks, scanErr := Scan(sql)
	if scanErr == nil {
		if err := checkDepth(sql, toks); err != nil {
			return Tree{}, nil, err
		}
	}
	tree, err := parseTree(sql)
	if err != nil {
		return Tree{}, nil, err
	}
	return tree, toks, scanErr
}

// parallelScan is the source size from which ReparseAndScan uses two threads.
const parallelScan = 16 << 10

// ReparseAndScan is ParseAndScan for the formatted text of statements that
// ParseAndScan accepted. Formatting does not make them deeper, so it can parse
// before the scan is done.
func ReparseAndScan(sql string) (tree Tree, toks []Token, err error) {
	if len(sql) < parallelScan {
		return ParseAndScan(sql)
	}
	var scanErr error
	par.Both(
		func() { tree, err = parseTree(sql) },
		func() { toks, scanErr = Scan(sql) },
	)
	if err != nil {
		return Tree{}, nil, err
	}
	return tree, toks, scanErr
}

// Scan splits sql into tokens, in source order.
func Scan(sql string) ([]Token, error) {
	b, err := scanToProtobuf(sql)
	if err != nil {
		return nil, err
	}
	// An encoded token takes 9 to 13 bytes in most files.
	out := make([]Token, 0, len(b)/9+1)
	for len(b) > 0 {
		f, rest, ok := nextField(b)
		if !ok {
			return nil, errWire
		}
		if f.num == scanResultTokens && f.typ == protowire.BytesType {
			t, ok := decodeToken(f.bytes)
			if !ok {
				return nil, errWire
			}
			out = append(out, t)
		}
		b = rest
	}
	return out, nil
}

func decodeToken(b []byte) (Token, bool) {
	var t Token
	for len(b) > 0 {
		f, rest, ok := nextField(b)
		if !ok {
			return t, false
		}
		if f.typ == protowire.VarintType {
			switch f.num {
			case scanTokenStart:
				t.Start = int(int32(f.varint))
			case scanTokenEnd:
				t.End = int(int32(f.varint))
			case scanTokenToken:
				t.Kind = pg.Token(int32(f.varint))
			case scanTokenKeywordKind:
				t.KeywordKind = pg.KeywordKind(int32(f.varint))
			}
		}
		b = rest
	}
	return t, true
}
