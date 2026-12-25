package printer

import (
	"strings"

	"github.com/phenpessoa/sqlf/internal/pgparse"
)

// Tokenize scans src with the PostgreSQL scanner and adds line numbers.
func Tokenize(src string) ([]Token, error) {
	toks, err := pgparse.Scan(src)
	if err != nil {
		return nil, err
	}
	return AddLines(src, toks), nil
}

// AddLines adds line numbers to the tokens of src, which are in source
// order.
func AddLines(src string, toks []pgparse.Token) []Token {
	out := make([]Token, len(toks))
	line, at := 0, 0 // at is the offset that line belongs to
	lineOf := func(off int) int {
		line += strings.Count(src[at:off], "\n")
		at = off
		return line
	}
	for i, t := range toks {
		out[i] = Token{Token: t, Line: lineOf(t.Start), EndLine: lineOf(max(t.End-1, t.Start))}
	}
	return out
}
