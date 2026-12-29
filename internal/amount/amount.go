// Package amount uses exact integer micro-units throughout the payment domain.
package amount

import (
	"errors"
	"strconv"
	"strings"
)

const Scale int64 = 1_000_000
const Max int64 = 9_000_000_000_000_000

// 上游商城（dujiao-next 的 BEpusdt 适配器）回调验签时把金额转成 float64 再用 %v 重
// 渲染：>= 1000000 渲染成 1e+06，< 0.0001 渲染成 1e-05，与网关按十进制字符串算出的
// 签名永远不一致，回调会被商城静默拒绝。因此只有 [MinMall, MaxMall) 内的金额是双方
// 都能精确表达的；创建订单和分配应付金额都必须守在这个区间内，越界只能整单拒绝。
const MinMall int64 = 100               // 0.0001
const MaxMall int64 = 1_000_000 * Scale // 1000000，不含

// MallCompatible reports whether units keeps its decimal form when the upstream mall
// re-renders it as a float64 for signature verification.
func MallCompatible(units int64) bool { return units >= MinMall && units < MaxMall }

// Parse rejects any nonzero precision beyond micro-units. It never rounds a payment.
func Parse(raw string) (int64, error) {
	raw = strings.TrimSpace(raw)
	if len(raw) == 0 || len(raw) > 64 {
		return 0, errors.New("金额长度无效")
	}
	whole, frac, decimal := strings.Cut(raw, ".")
	if whole == "" {
		return 0, errors.New("金额格式无效")
	}
	for i, r := range raw {
		if i != len(whole) && (r < '0' || r > '9') {
			return 0, errors.New("金额必须为非负十进制数")
		}
	}
	if decimal && frac == "" {
		return 0, errors.New("金额格式无效")
	}
	frac = strings.TrimRight(frac, "0")
	if len(frac) > 6 {
		return 0, errors.New("金额超过六位精度，不能修约核销")
	}
	n, err := strconv.ParseInt(whole, 10, 64)
	if err != nil || n > Max/Scale {
		return 0, errors.New("金额超出范围")
	}
	var f int64
	for i := range len(frac) {
		f = f*10 + int64(frac[i]-'0')
	}
	units := n*Scale + f*Quantum(len(frac))
	if units > Max {
		return 0, errors.New("金额超出范围")
	}
	return units, nil
}

func Text(units int64, precision int) string {
	if precision < 0 || precision > 6 {
		precision = 6
	}
	integer, remainder := units/Scale, units%Scale
	var buf [24]byte
	b := buf[:0]
	if units < 0 {
		b = append(b, '-')
		integer, remainder = -integer, -remainder
	}
	b = strconv.AppendInt(b, integer, 10)
	if precision > 0 {
		// Adding Scale pads the fraction with zeros behind a leading 1.
		dot := len(b)
		b = strconv.AppendInt(b, Scale+remainder, 10)
		b[dot] = '.'
		b = b[:dot+1+precision]
	}
	return string(b)
}

func String(units int64) string {
	if units%Scale == 0 {
		return strconv.FormatInt(units/Scale, 10)
	}
	return strings.TrimRight(Text(units, 6), "0")
}

func Quantum(precision int) int64 {
	if precision < 0 || precision > 6 {
		return 1
	}
	return [...]int64{Scale, 100000, 10000, 1000, 100, 10, 1}[precision]
}
