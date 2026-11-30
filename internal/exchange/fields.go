// Package exchange contains shared exchange API decoding and errors.
package exchange

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"litepay/internal/amount"
	"litepay/internal/model"
)

// ErrHistoryLimit means only a shorter time window can prove complete coverage.
var ErrHistoryLimit = errors.New("history pagination limit reached")

// AppendHistory deduplicates overlapping pages. A changing receipt makes the
// whole scan inconclusive so callers can retry before claiming any payment.
func AppendHistory(rows []model.Transaction, index map[string]int, t model.Transaction) ([]model.Transaction, error) {
	if i, ok := index[t.EventID]; ok {
		if rows[i] != t {
			return nil, errors.New("conflicting exchange history pages")
		}
		return rows, nil
	}
	index[t.EventID] = len(rows)
	return append(rows, t), nil
}

// NumericCode accepts only ASCII digits of the lengths documented by the exchange.
func NumericCode(raw string, minLen, maxLen int) string {
	if len(raw) < minLen || len(raw) > maxLen {
		return ""
	}
	for i := range len(raw) {
		if raw[i] < '0' || raw[i] > '9' {
			return ""
		}
	}
	return raw
}

type Text string

func (t *Text) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		*t = ""
		return nil
	}
	if len(b) > 0 && b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*t = Text(strings.TrimSpace(s))
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(b, &n); err != nil {
		return errors.New("invalid exchange scalar")
	}
	*t = Text(n.String())
	return nil
}
func (t Text) Millis() (int64, error) {
	n, e := strconv.ParseInt(strings.TrimSpace(string(t)), 10, 64)
	if e != nil || n <= 0 {
		return 0, errors.New("invalid exchange timestamp")
	}
	return n, nil
}
func (t Text) SignedUnits() (int64, error) {
	s := strings.TrimSpace(string(t))
	negative := strings.HasPrefix(s, "-")
	if negative {
		s = strings.TrimPrefix(s, "-")
		if s == "" || s[0] < '0' || s[0] > '9' {
			return 0, errors.New("金额格式无效")
		}
	}
	n, e := amount.Parse(s)
	if negative {
		n = -n
	}
	return n, e
}
