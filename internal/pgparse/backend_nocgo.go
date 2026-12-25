//go:build !cgo

package pgparse

import (
	"fmt"
	"strings"
	"sync"

	"github.com/wasilibs/go-pgquery/parser"
)

// Without cgo, libpg_query runs as WebAssembly. Compiling the module takes
// about a second in every process, so this is only the fallback for builds
// that have no C compiler.

type backendError = parser.Error

// Native reports whether the parser is the native one.
const Native = false

func parseToProtobuf(sql string) ([]byte, error) { return call(parser.ParseToProtobuf, sql) }

func scanToProtobuf(sql string) ([]byte, error) { return call(parser.ScanToProtobuf, sql) }

func plpgsqlToJSON(sql string) (string, error) { return call(parser.ParsePlPgSqlToJSON, sql) }

// The module panics when it runs out of stack, on statements nested hundreds
// to thousands of levels deep. All its instances share one memory, which a
// crash leaves in an unknown state. So calls run one at a time, which also
// keeps go-pgquery from making a second instance, and none runs after a
// crash.
var (
	mu      sync.Mutex
	crashed *CrashError
)

func call[T any](f func(string) (T, error), sql string) (T, error) {
	mu.Lock()
	defer mu.Unlock()
	if crashed != nil {
		panic(&CrashError{Reason: crashed.Reason, Earlier: true})
	}
	defer func() {
		if p := recover(); p != nil {
			reason, _, _ := strings.Cut(fmt.Sprint(p), "\n")
			crashed = &CrashError{Reason: reason}
			panic(crashed)
		}
	}()
	return f(sql)
}
