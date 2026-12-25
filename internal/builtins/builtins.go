// Package builtins reports whether a name belongs to a function or type
// that ships with PostgreSQL in the pg_catalog schema.
package builtins

//go:generate sh gen.sh

// IsFunction reports whether name is a pg_catalog function.
func IsFunction(name string) bool { return isFunction(name) }

// IsType reports whether name is a pg_catalog type or a serial pseudo-type.
func IsType(name string) bool {
	switch name {
	case "bigserial", "serial", "serial2", "serial4", "serial8", "smallserial":
		// CREATE TABLE expands these into a sequence. They are not rows of
		// pg_type.
		return true
	}
	return isType(name)
}
