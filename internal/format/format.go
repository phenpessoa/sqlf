// Package format formats a whole .sql file.
package format

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/phenpessoa/sqlf/internal/light"
	"github.com/phenpessoa/sqlf/internal/par"
	"github.com/phenpessoa/sqlf/internal/pgparse"
	"github.com/phenpessoa/sqlf/internal/printer"
	"github.com/phenpessoa/sqlf/internal/safety"

	pg "github.com/pganalyze/pg_query_go/v6"
)

// Error is a formatting failure. Line and Col are 1-based; they are 0 when
// the error has no position.
type Error struct {
	Line, Col int
	Msg       string
}

func (e *Error) Error() string {
	if e.Line == 0 {
		return e.Msg
	}
	return fmt.Sprintf("%d:%d: %s", e.Line, e.Col, e.Msg)
}

func init() {
	printer.FormatSQL = Format
}

// Format returns src in the sqlf style.
func Format(src string) (string, error) {
	src = strings.TrimPrefix(src, "\xef\xbb\xbf")
	if i := strings.IndexByte(src, 0); i >= 0 {
		// The parser takes a C string and would not see the rest.
		line, col := position(src, i)
		return "", &Error{Line: line, Col: col, Msg: "file contains a NUL byte"}
	}

	tree, toks, err := pgparse.ParseAndScan(src)
	if err != nil {
		var pe *pgparse.Error
		if errors.As(err, &pe) && pe.Cursorpos > 0 {
			line, col := position(src, pgparse.ByteOffset(src, pe.Cursorpos))
			return "", &Error{Line: line, Col: col, Msg: pe.Message}
		}
		return "", &Error{Msg: err.Error()}
	}
	stmts, err := tree.Stmts()
	if err != nil {
		var de *pgparse.DecodeError
		if errors.As(err, &de) {
			for _, t := range toks {
				if t.Start < de.Start || t.IsComment() {
					continue
				}
				off := t.Start
				if de.InvalidUTF8 {
					n := invalidUTF8(src[t.Start:t.End])
					if n < 0 {
						continue
					}
					off += n
				}
				line, col := position(src, off)
				return "", &Error{Line: line, Col: col, Msg: err.Error()}
			}
		}
		return "", &Error{Msg: err.Error()}
	}
	items, err := buildItems(src, stmts, printer.AddLines(src, toks))
	if err != nil {
		return "", err
	}
	par.Each(len(items), func(i int) {
		if it := &items[i]; it.kind == itemStmt {
			it.lines = printStmt(it.stmt)
		}
	})
	out := render(src, items)
	if err := safety.Check(safety.Input{Src: src, Tree: tree, Tokens: toks}, out); err != nil {
		return "", &Error{Msg: "internal error: " + err.Error() + "; file left unchanged"}
	}
	return out, nil
}

// invalidUTF8 returns the offset of the first byte of s that is not part of
// valid UTF-8, or -1.
func invalidUTF8(s string) int {
	for i, r := range s {
		if r == utf8.RuneError {
			if _, size := utf8.DecodeRuneInString(s[i:]); size == 1 {
				return i
			}
		}
	}
	return -1
}

// position converts a byte offset to a 1-based line and column. Columns count
// characters.
func position(src string, off int) (int, int) {
	off = min(off, len(src))
	line := strings.Count(src[:off], "\n") + 1
	col := utf8.RuneCountInString(src[strings.LastIndexByte(src[:off], '\n')+1:off]) + 1
	return line, col
}

type itemKind int

const (
	itemStmt itemKind = iota
	itemComment
)

// item is a top-level statement or comment, in source order.
type item struct {
	kind       itemKind
	start, end int // source span; for statements, end includes the semicolon
	stmt       printer.Stmt
	text       string   // comment text
	lines      []string // printed statement
}

func buildItems(src string, raws []*pg.RawStmt, toks []printer.Token) ([]item, error) {
	inStmt := make([]bool, len(toks))
	var items []item
	for _, raw := range raws {
		lo := int(raw.StmtLocation)
		hi := len(src)
		if raw.StmtLen > 0 {
			hi = lo + int(raw.StmtLen)
		}
		first, last := -1, -1
		from, _ := slices.BinarySearchFunc(toks, lo, func(t printer.Token, lo int) int {
			return cmp.Compare(t.Start, lo)
		})
		for i := from; i < len(toks) && toks[i].End <= hi; i++ {
			if toks[i].IsComment() {
				continue
			}
			if first < 0 {
				first = i
			}
			last = i
		}
		for last >= first && first >= 0 && toks[last].Kind == pg.Token_ASCII_59 {
			last--
		}
		if last < first {
			first = -1
		}
		if first < 0 {
			return nil, &Error{Msg: "internal error: statement without tokens"}
		}
		end := toks[last].End
		for i := first; i <= last; i++ {
			inStmt[i] = true
		}
		if last+1 < len(toks) && toks[last+1].Kind == pg.Token_ASCII_59 {
			inStmt[last+1] = true
			end = toks[last+1].End
		}
		items = append(items, item{
			kind:  itemStmt,
			start: toks[first].Start,
			end:   end,
			stmt:  printer.Stmt{Node: raw.Stmt, Src: src, Tokens: toks[first : last+1]},
		})
	}
	for i, t := range toks {
		if inStmt[i] {
			continue
		}
		if !t.IsComment() {
			if t.Kind == pg.Token_ASCII_59 {
				continue // a stray semicolon
			}
			return nil, &Error{Msg: "internal error: token outside any statement"}
		}
		items = append(
			items,
			item{kind: itemComment, start: t.Start, end: t.End, text: commentText(src[t.Start:t.End])},
		)
	}
	slices.SortStableFunc(items, func(a, b item) int { return cmp.Compare(a.start, b.start) })
	return items, nil
}

func commentText(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t\r")
	}
	return strings.Join(lines, "\n")
}

// unit is a group of lines separated from the next unit by one blank line.
type unit struct {
	leading []string
	body    []string
	inline  string // comment on the same line as the end of the statement
	trailer []string
	isStmt  bool
}

func newlines(src string, from, to int) int {
	if from < 0 || to < from {
		return 2
	}
	return strings.Count(src[from:to], "\n")
}

func render(src string, items []item) string {
	var units []*unit
	var lastStmt *unit
	prevEnd := -1 // end of the previous item
	var pending []string

	flushStandalone := func() {
		if len(pending) > 0 {
			units = append(units, &unit{body: pending})
			pending = nil
		}
	}

	for i := 0; i < len(items); i++ {
		it := items[i]
		if it.kind == itemStmt {
			u := &unit{isStmt: true, leading: pending, body: it.lines}
			pending = nil
			units = append(units, u)
			lastStmt = u
			prevEnd = it.end
			continue
		}

		// A comment on the same line as the end of a statement stays there.
		if lastStmt != nil && prevEnd >= 0 && units[len(units)-1] == lastStmt &&
			lastStmt.inline == "" && len(lastStmt.trailer) == 0 && newlines(src, prevEnd, it.start) == 0 {
			lastStmt.inline = it.text
			prevEnd = it.end
			continue
		}

		// Collect the block of comments that touch each other.
		gapBefore := newlines(src, prevEnd, it.start)
		block := []string{it.text}
		end := it.end
		for i+1 < len(items) && items[i+1].kind == itemComment && newlines(src, end, items[i+1].start) <= 1 {
			i++
			block = append(block, items[i].text)
			end = items[i].end
		}
		gluedAbove := units != nil && units[len(units)-1] == lastStmt && lastStmt != nil && gapBefore <= 1
		gluedBelow := i+1 < len(items) && items[i+1].kind == itemStmt && newlines(src, end, items[i+1].start) <= 1
		prevEnd = end

		switch {
		case gluedBelow:
			flushStandalone()
			pending = block
		case gluedAbove:
			lastStmt.trailer = append(lastStmt.trailer, block...)
		default:
			flushStandalone()
			units = append(units, &unit{body: block})
			lastStmt = nil
		}
	}
	flushStandalone()

	var b strings.Builder
	b.Grow(len(src) + len(src)/2)
	for i, u := range units {
		if i > 0 {
			b.WriteString("\n\n")
		}
		writeLines(&b, u.leading)
		if len(u.leading) > 0 {
			b.WriteByte('\n')
		}
		writeLines(&b, u.body)
		if u.inline != "" {
			b.WriteByte(' ')
			b.WriteString(u.inline)
		}
		if len(u.trailer) > 0 {
			b.WriteByte('\n')
		}
		writeLines(&b, u.trailer)
	}
	if b.Len() == 0 {
		return ""
	}
	b.WriteByte('\n')
	return b.String()
}

func writeLines(b *strings.Builder, lines []string) {
	for i, l := range lines {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(l)
	}
}

func printStmt(s printer.Stmt) []string {
	lines, err := printer.Print(s)
	if err != nil {
		return strings.Split(light.Format(s.Src, s.Tokens), "\n")
	}
	return lines
}
