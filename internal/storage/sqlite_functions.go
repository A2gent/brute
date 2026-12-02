package storage

import (
	"database/sql/driver"
	"strings"

	"modernc.org/sqlite"
)

// SQLite LOWER() folds ASCII only, so Cyrillic and other scripts need a Go-side case fold.
func init() {
	sqlite.MustRegisterDeterministicScalarFunction("contains_fold", 2, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		haystack, needle := sqlTextValue(args[0]), sqlTextValue(args[1])
		if needle == "" || haystack == "" {
			return int64(0), nil
		}
		if strings.Contains(strings.ToLower(haystack), strings.ToLower(needle)) {
			return int64(1), nil
		}
		return int64(0), nil
	})
}

func sqlTextValue(value driver.Value) string {
	switch v := value.(type) {
	case string:
		return v
	case []byte:
		return string(v)
	default:
		return ""
	}
}
