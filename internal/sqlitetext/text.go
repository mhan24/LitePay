// Package sqlitetext registers the SQLite text check shared by the gateway and backup verifier.
package sqlitetext

import (
	"database/sql/driver"
	"strings"

	sqlite "github.com/glebarez/go-sqlite"
)

func init() {
	sqlite.MustRegisterDeterministicScalarFunction("has_text", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		value, _ := args[0].(string)
		return strings.TrimSpace(value) != "", nil
	})
}
