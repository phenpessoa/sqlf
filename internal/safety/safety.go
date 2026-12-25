// Package safety checks that formatting did not change what the SQL means:
// the parse trees and the comments of input and output must match.
package safety

import (
	"fmt"
	"slices"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/phenpessoa/sqlf/internal/builtins"
	"github.com/phenpessoa/sqlf/internal/par"
	"github.com/phenpessoa/sqlf/internal/pgparse"
	"github.com/phenpessoa/sqlf/internal/printer"
)

// Input is the text before formatting, with the parser results the caller
// already has. Both are read-only to every other package: the tree is still
// encoded, so nothing the printer does can reach it.
type Input struct {
	Src    string
	Tree   pgparse.Tree
	Tokens []pgparse.Token
}

// Check returns an error when output does not parse to the same tree as
// input (ignoring positions and the canonical forms the printer chooses),
// or when the comments differ.
func Check(in Input, output string) error {
	if in.Src == output {
		return nil
	}
	out, outToks, err := pgparse.ReparseAndScan(output)
	if err != nil {
		return fmt.Errorf("formatted output does not parse: %w", err)
	}
	if in.Tree.Len() != out.Len() {
		return fmt.Errorf("formatted output has %d statements, input has %d", out.Len(), in.Tree.Len())
	}
	errs := make([]error, out.Len())
	par.Each(len(errs), func(i int) { errs[i] = checkStmt(in, out, output, i) })
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	if !slices.Equal(commentTexts(in.Src, in.Tokens), commentTexts(output, outToks)) {
		return fmt.Errorf("formatting would change the comments")
	}
	return nil
}

func checkStmt(in Input, out pgparse.Tree, output string, i int) error {
	// Most statements differ only in positions. The rest are decoded and
	// compared in canonical form.
	if in.Tree.SameStmt(out, i) {
		return nil
	}
	a, err := in.Tree.Stmt(i)
	if err != nil {
		return fmt.Errorf("input does not parse: %w", err)
	}
	b, err := out.Stmt(i)
	if err != nil {
		return fmt.Errorf("formatted output does not parse: %w", err)
	}
	if err := checkBody(stmtText(in.Src, a), stmtText(output, b), a.Stmt, b.Stmt); err != nil {
		return fmt.Errorf("statement %d: %w", i+1, err)
	}
	if !sameNode(a.Stmt, b.Stmt) {
		return fmt.Errorf("formatting would change statement %d", i+1)
	}
	return nil
}

// sameNode compares two trees in canonical form. It modifies both.
func sameNode(a, b *pg.Node) bool {
	normalize(a)
	normalize(b)
	return proto.Equal(a, b)
}

func comments(src string) ([]string, error) {
	toks, err := pgparse.Scan(src)
	if err != nil {
		return nil, err
	}
	return commentTexts(src, toks), nil
}

// commentTexts returns the comments of src without trailing spaces.
func commentTexts(src string, toks []pgparse.Token) []string {
	var out []string
	for _, t := range toks {
		if !t.IsComment() {
			continue
		}
		lines := strings.Split(src[t.Start:t.End], "\n")
		for i, l := range lines {
			lines[i] = strings.TrimRight(l, " \t\r")
		}
		out = append(out, strings.Join(lines, "\n"))
	}
	return out
}

// normalize rewrites a tree in place so that the printer's canonical
// choices compare equal to what the user wrote.
func normalize(n *pg.Node) {
	walk(n.ProtoReflect())
}

func walk(m protoreflect.Message) {
	switch v := m.Interface().(type) {
	case *pg.TypeName:
		normalizeTypeName(v)
	case *pg.ColumnDef:
		sortColumnConstraints(v)
	case *pg.CreateFunctionStmt:
		sortFunctionOptions(v)
		clearCheckedBody(v)
	}
	var positions []protoreflect.FieldDescriptor
	m.Range(func(fd protoreflect.FieldDescriptor, val protoreflect.Value) bool {
		switch {
		case pgparse.IsPosition(fd):
			positions = append(positions, fd)
		case fd.IsList() && fd.Message() != nil:
			list := val.List()
			for i := 0; i < list.Len(); i++ {
				walk(list.Get(i).Message())
			}
		case fd.Message() != nil && !fd.IsMap():
			walk(val.Message())
		}
		return true
	})
	for _, fd := range positions {
		m.Clear(fd)
	}
}

// normalizeTypeName drops the pg_catalog schema of built-in types. The
// printer writes INTEGER for int4 and TIMESTAMPTZ for
// pg_catalog.timestamptz; both resolve to the same pg_catalog type.
func normalizeTypeName(t *pg.TypeName) {
	if len(t.Names) != 2 {
		return
	}
	schema, name := t.Names[0].GetString_(), t.Names[1].GetString_()
	if schema == nil || name == nil || schema.Sval != "pg_catalog" || !builtins.IsType(name.Sval) {
		return
	}
	t.Names = t.Names[1:]
}

// sortColumnConstraints puts column constraints in slot order, keeping each
// attribute (DEFERRABLE...) after the constraint it belongs to.
func sortColumnConstraints(cd *pg.ColumnDef) {
	type group struct {
		slot  int
		nodes []*pg.Node
	}
	var groups []group
	for _, n := range cd.Constraints {
		c := n.GetConstraint()
		if c == nil {
			return
		}
		slot := printer.ColumnConstraintSlot(c)
		if slot < 0 && len(groups) > 0 {
			groups[len(groups)-1].nodes = append(groups[len(groups)-1].nodes, n)
			continue
		}
		groups = append(groups, group{slot: slot, nodes: []*pg.Node{n}})
	}
	slices.SortStableFunc(groups, func(a, b group) int { return a.slot - b.slot })
	cd.Constraints = cd.Constraints[:0]
	for _, g := range groups {
		cd.Constraints = append(cd.Constraints, g.nodes...)
	}
}

// sortFunctionOptions puts AS and LANGUAGE first; the printer writes the
// body and the language before the other options.
func sortFunctionOptions(f *pg.CreateFunctionStmt) {
	rank := func(n *pg.Node) int {
		switch n.GetDefElem().GetDefname() {
		case "as":
			return 0
		case "language":
			return 1
		}
		return 2
	}
	slices.SortStableFunc(f.Options, func(a, b *pg.Node) int { return rank(a) - rank(b) })
}
