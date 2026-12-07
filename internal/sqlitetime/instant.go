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
	var buf [32]byte
	return string(stamp.UTC().AppendFormat(buf[:0], utcKey)), nil
}

func d2(s string) (int, bool) {
	a, b := s[0]-'0', s[1]-'0'
	return int(a)*10 + int(b), a <= 9 && b <= 9
}

func parseFastTimestamp(raw string) (time.Time, bool) {
	n := len(raw)
	if n < 20 || raw[4] != '-' || raw[7] != '-' || (raw[10] != 'T' && raw[10] != ' ') || raw[13] != ':' || raw[16] != ':' {
		return time.Time{}, false
	}
	y1, ok1 := d2(raw[0:2])
	y2, ok2 := d2(raw[2:4])
	mo, ok3 := d2(raw[5:7])
	d, ok4 := d2(raw[8:10])
	h, ok5 := d2(raw[11:13])
	mi, ok6 := d2(raw[14:16])
	sec, ok7 := d2(raw[17:19])
	if !(ok1 && ok2 && ok3 && ok4 && ok5 && ok6 && ok7) || mo < 1 || mo > 12 || d < 1 || d > 31 || h > 23 || mi > 59 || sec > 59 {
		return time.Time{}, false
	}
	i, nsec := 19, 0
	if i < n && raw[i] == '.' {
		i++
		start, mult := i, 100000000
		for ; i < n && raw[i] >= '0' && raw[i] <= '9'; i++ {
			if mult == 0 {
				return time.Time{}, false
			}
			nsec += int(raw[i]-'0') * mult
			mult /= 10
		}
		if i == start {
			return time.Time{}, false
		}
	}
	loc := time.UTC
	if i == n-6 && (raw[i] == '+' || raw[i] == '-') && raw[i+3] == ':' {
		oh, o1 := d2(raw[i+1 : i+3])
		om, o2 := d2(raw[i+4 : i+6])
		if !o1 || !o2 || oh > 23 || om > 59 {
			return time.Time{}, false
		}
		if off := (oh*60 + om) * 60; off != 0 {
			if raw[i] == '-' {
				off = -off
			}
			loc = time.FixedZone("", off)
		}
	} else if !(i == n-1 && raw[i] == 'Z') {
		return time.Time{}, false
	}
	t := time.Date(y1*100+y2, time.Month(mo), d, h, mi, sec, nsec, loc)
	return t, int(t.Month()) == mo && t.Day() == d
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
	if stamp, ok := parseFastTimestamp(raw); ok {
		t.Time = stamp
		return nil
	}
	if len(raw) > 10 {
		var layouts []string
		if raw[10] == 'T' {
			layouts = []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02T15:04"}
		} else if raw[10] == ' ' {
			layouts = []string{"2006-01-02 15:04:05.999999999Z07:00", "2006-01-02 15:04:05", "2006-01-02 15:04"}
		}
		for _, layout := range layouts {
			if stamp, err := time.Parse(layout, raw); err == nil {
				t.Time = stamp
				return nil
			}
		}
		if raw[10] == ' ' {
			// time.Time.String() writes a numeric offset followed by an arbitrary zone label.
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
