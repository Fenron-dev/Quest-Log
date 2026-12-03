package itflow

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

// Row is one record as ITFlow returns it. Depending on the ITFlow and PHP
// version a value comes as a string, a number or null, so the accessors
// accept all of them.
type Row map[string]any

// String returns the value as text; null and missing give "".
func (r Row) String(key string) string {
	switch v := r[key].(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		if v {
			return "1"
		}
		return "0"
	case json.Number:
		return v.String()
	}
	return ""
}

// Int returns the value as an integer; anything else gives 0.
func (r Row) Int(key string) int64 { return toInt(r[key]) }

// Bool reads ITFlow's flags ("1", 1, true).
func (r Row) Bool(key string) bool {
	switch v := r[key].(type) {
	case bool:
		return v
	case float64:
		return v != 0
	case string:
		s := strings.TrimSpace(v)
		return s == "1" || strings.EqualFold(s, "true")
	}
	return false
}

// Set reports whether a date or reference column holds a real value: not
// null, not empty and not MySQL's zero date.
func (r Row) Set(key string) bool {
	s := strings.TrimSpace(r.String(key))
	return s != "" && s != "0" && !strings.HasPrefix(s, "0000-00-00")
}

func toInt(v any) int64 {
	switch n := v.(type) {
	case float64:
		if n != math.Trunc(n) || math.IsInf(n, 0) || math.IsNaN(n) {
			return 0
		}
		return int64(n)
	case string:
		i, err := strconv.ParseInt(strings.TrimSpace(n), 10, 64)
		if err != nil {
			return 0
		}
		return i
	case json.Number:
		i, _ := n.Int64()
		return i
	}
	return 0
}
