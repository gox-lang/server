package serverruntime

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

type jsonPageRecord struct {
	Name   string `json:"name"`
	Hidden string `json:"-"`
}
type jsonPageCustom struct{}

func (jsonPageCustom) MarshalJSON() ([]byte, error) { return []byte(`{"custom":"<>&\""}`), nil }

func TestPageJSONStructuredReturns(t *testing.T) {
	text := `<tag>&"'`
	record := jsonPageRecord{Name: text, Hidden: "secret"}
	var wrapped any = map[string]any{"record": record, "items": []any{text, 42, true, nil}}
	var nilPointer *jsonPageRecord
	cases := map[string]any{
		"struct": record, "pointer": &record, "array": [2]string{text, "second"},
		"slice": []jsonPageRecord{record}, "map": map[string]string{"name": text},
		"interface": wrapped, "interface string": any(text), "interface bool": any(true),
		"interface number": any(42), "nil": nil, "nil pointer": nilPointer,
		"nil slice": []string(nil), "nil map": map[string]string(nil),
		"custom marshaler": jsonPageCustom{}, "raw JSON": json.RawMessage(`{"nested":[1,true,null]}`),
		"integer map keys":   map[int]string{42: text},
		"bytes in interface": any([]byte{0, 1, 255}),
		"empty array":        [0]string{}, "empty slice": []string{}, "empty map": map[string]string{},
		"timestamp": time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC),
	}
	for _, ct := range []string{"application/json; charset=utf-8", "application/problem+json"} {
		for name, value := range cases {
			t.Run(ct+"/"+name, func(t *testing.T) {
				w, rec := newTestGoxWriter(t, noCompressionConfig(), "", false)
				w.res.response.Headers.Set("Content-Type", ct)
				w.WriteTextAny(value)
				if err := w.Close(); err != nil {
					t.Fatal(err)
				}
				want, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				if got := rec.Body.String(); got != string(want) || !json.Valid(rec.Body.Bytes()) {
					t.Fatalf("invalid JSON response: %q; want %s", got, want)
				}
			})
		}
	}
}

func TestPageJSONUnsupportedReturnsReportError(t *testing.T) {
	cycle := map[string]any{}
	cycle["self"] = cycle
	for name, value := range map[string]any{
		"channel": make(chan int), "function": func() {}, "complex": complex(1, 2),
		"NaN": math.NaN(), "infinity": math.Inf(1), "cycle": cycle,
		"invalid custom JSON": json.RawMessage(`{"unfinished":`),
	} {
		t.Run(name, func(t *testing.T) {
			w, rec := newTestGoxWriter(t, noCompressionConfig(), "", false)
			w.res.response.Headers.Set("Content-Type", "application/json")
			w.WriteTextAny(value)
			if err := w.Close(); err == nil {
				t.Fatal("expected serialization error")
			}
			if rec.Body.Len() != 0 {
				t.Fatalf("invalid value leaked into response: %q", rec.Body.String())
			}
		})
	}
}
func TestPageHTMLStructuredReturnsRemainEscaped(t *testing.T) {
	w, rec := newTestGoxWriter(t, noCompressionConfig(), "", false)
	w.res.response.Headers.Set("Content-Type", "text/html; charset=utf-8")
	w.WriteTextAny(map[string]string{"name": "value"})
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rec.Body.String(), "&#34;") {
		t.Fatalf("HTML escaping removed: %s", rec.Body.String())
	}
}
