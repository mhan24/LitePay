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

// NullTime scans a nullable SQLite datetime column into *time.Time.
type NullTime struct {
	Time  time.Time
	Valid bool
}

func (n *NullTime) Scan(src any) error {
	if src == nil {
		n.Time = time.Time{}
		n.Valid = false
		return nil
	}
	var t Time
	if err := t.Scan(src); err != nil {
		return err
	}
	n.Time = t.Time
	n.Valid = true
	return nil
}

func (n NullTime) Ptr() *time.Time {
	if !n.Valid {
		return nil
	}
	t := n.Time
	return &t
}

func (t *Time) Scan(src any) error {
	if stamp, ok := src.(time.Time); ok {
		t.Time = stamp
		return nil
	}
	raw, ok := src.(string)
	if !ok {
		return errors.New("invalid stored payment timestamp")
	}
	if len(raw) > 10 {
		switch raw[10] {
		case 'T':
			if stamp, err := time.Parse(time.RFC3339Nano, raw); err == nil {
				t.Time = stamp
				return nil
			}
			for _, layout := range [...]string{"2006-01-02T15:04:05", "2006-01-02T15:04"} {
				if stamp, err := time.Parse(layout, raw); err == nil {
					t.Time = stamp
					return nil
				}
			}
		case ' ':
			if stamp, err := time.Parse("2006-01-02 15:04:05.999999999Z07:00", raw); err == nil {
				t.Time = stamp
				return nil
			}
			for _, layout := range [...]string{"2006-01-02 15:04:05", "2006-01-02 15:04"} {
				if stamp, err := time.Parse(layout, raw); err == nil {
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
		}
	} else if stamp, err := time.Parse(time.DateOnly, raw); err == nil {
		t.Time = stamp
		return nil
	}
	return errors.New("invalid stored payment timestamp")
}
