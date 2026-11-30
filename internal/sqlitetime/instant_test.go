package sqlitetime

import (
	"database/sql"
	"testing"
)

func TestInstantPrecisionAndLegacyFormats(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for raw, want := range map[string]string{
		"2026-11-11":                                     "2026-11-11T00:00:00.000000000Z",
		"2026-11-11 00:30":                               "2026-11-11T00:30:00.000000000Z",
		"2026-11-10T20:30:00.123456789-04:00":            "2026-11-11T00:30:00.123456789Z",
		"2026-11-11 08:30:00.123456789+08:00":            "2026-11-11T00:30:00.123456789Z",
		"2026-11-11 08:30:00.123456788 +0800 CST m=+2.0": "2026-11-11T00:30:00.123456788Z",
		"2026-11-11 08:30:00.123456788 +0800 east":       "2026-11-11T00:30:00.123456788Z",
	} {
		var got string
		if err := db.QueryRow("SELECT litepay_instant(?)", raw).Scan(&got); err != nil || got != want {
			t.Fatalf("%q: got %q, want %q, err=%v", raw, got, want, err)
		}
	}
	var null sql.NullString
	if err := db.QueryRow("SELECT litepay_instant(NULL)").Scan(&null); err != nil || null.Valid {
		t.Fatalf("NULL: %v, %v", null, err)
	}
	if err := db.QueryRow("SELECT litepay_instant('invalid')").Scan(&null); err == nil {
		t.Fatal("malformed non-null timestamp accepted")
	}
}
