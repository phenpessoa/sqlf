//go:build cgo

package pgparse

import "github.com/pganalyze/pg_query_go/v6/parser"

// With cgo, libpg_query is called directly. pg_query_go links it into the
// binary in any case, because the parse tree types live in the same module.

type backendError = parser.Error

// Native reports whether the parser is the native one.
const Native = true

func parseToProtobuf(sql string) ([]byte, error) { return parser.ParseToProtobuf(sql) }

func scanToProtobuf(sql string) ([]byte, error) { return parser.ScanToProtobuf(sql) }

func plpgsqlToJSON(sql string) (string, error) { return parser.ParsePlPgSqlToJSON(sql) }
