// Package sqlitetime registers the litepay_instant SQLite function used to
// compare stored payment timestamps across timezone offsets at nanosecond precision.
package sqlitetime

import (
	"database/sql/driver"
	"errors"
	"strings"
	"time"

	sqlite "github.com/glebarez/go-sqlite"
)

func init() {
	sqlite.MustRegisterDeterministicScalarFunction("litepay_instant", 1, instant)
	sqlite.MustRegisterDeterministicScalarFunction("litepay_valid_instant", 1, func(ctx *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		stamp, err := instant(ctx, args)
		return err == nil && stamp != nil, nil
	})
}

const utcKey = "2006-01-02T15:04:05.000000000Z"

func instant(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
	if args[0] == nil {
		return nil, nil
	}
	var stamp Time
	if err := stamp.Scan(args[0]); err != nil {
		return nil, err
	}
	return stamp.UTC().Format(utcKey), nil
}

// Time reads SQLite datetime columns. The driver returns text for older Go
// timestamps whose zone label is not recognized by its built-in parser.
type Time struct{ time.Time }

func (t *Time) Scan(src any) error {
	if stamp, ok := src.(time.Time); ok {
		t.Time = stamp
		return nil
	}
	raw, ok := src.(string)
	if !ok {
		return errors.New("invalid stored payment timestamp")
	}
	value := raw
	if len(value) > 10 && value[10] == ' ' {
		value = value[:10] + "T" + value[11:]
	}
	// The gateway driver binds timestamps with an explicit offset. SQLite's
	// older date-only, minute-only and zone-less timestamp formats imply UTC.
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02T15:04", time.DateOnly} {
		if stamp, err := time.Parse(layout, value); err == nil {
			t.Time = stamp
			return nil
		}
	}
	// time.Time.String() writes a numeric offset followed by an arbitrary zone
	// label and sometimes a monotonic suffix. Only the numeric offset sets the instant.
	if fields := strings.Fields(raw); len(fields) >= 4 {
		if stamp, err := time.Parse("2006-01-02 15:04:05 -0700", strings.Join(fields[:3], " ")); err == nil {
			t.Time = stamp
			return nil
		}
	}
	return errors.New("invalid stored payment timestamp")
}
