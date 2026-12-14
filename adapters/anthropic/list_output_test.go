package anthropic

import (
	"encoding/json"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// ALN-98: a list output field is an array of closed objects in the provider
// schema; the reply is decoded and checked against the declared bounds.
func TestListOutputSchemaAndDecode(t *testing.T) {
	items := schema.Field{Kind: "list", MaxItems: 2, MaxBytes: 512, Element: schema.Record{
		"sku": {Kind: "string", MaxBytes: 8}, "qty": {Kind: "int"},
	}}
	record := schema.Record{"tool": {Kind: "string", MaxBytes: 8, Enum: []string{"finish", "order"}}, "items": items}
	raw, _ := json.Marshal(outputProperty(items))
	want := `{"items":{"additionalProperties":false,"properties":{"qty":{"type":"integer"},"sku":{"type":"string"}},"required":["qty","sku"],"type":"object"},"type":"array"}`
	if string(raw) != want {
		t.Fatalf("list schema\n got %s\nwant %s", raw, want)
	}
	got, err := parsePayload(`{"tool":"order","items":[{"sku":"a-1","qty":2},{"sku":"b-2","qty":1}]}`, record)
	if err != nil {
		t.Fatal(err)
	}
	rows, _ := got["items"].Records()
	if len(rows) != 2 || rows[0]["sku"].Text != "a-1" || rows[0]["qty"].Number != 2 || rows[1]["sku"].Text != "b-2" {
		t.Fatalf("rows %+v", rows)
	}
	if got, err := parsePayload(`{"tool":"finish","items":[]}`, record); err != nil {
		t.Fatalf("empty list: %v", err)
	} else if n, _ := got["items"].Len(); n != 0 {
		t.Fatalf("empty list has %d rows", n)
	}
	for name, reply := range map[string]string{
		"over MaxItems":     `{"tool":"order","items":[{"sku":"a","qty":1},{"sku":"b","qty":1},{"sku":"c","qty":1}]}`,
		"string over bound": `{"tool":"order","items":[{"sku":"123456789","qty":1}]}`,
		"extra key":         `{"tool":"order","items":[{"sku":"a","qty":1,"note":"x"}]}`,
		"missing key":       `{"tool":"order","items":[{"sku":"a"}]}`,
		"null field":        `{"tool":"order","items":[{"sku":null,"qty":1}]}`,
		"null list":         `{"tool":"order","items":null}`,
		"object not array":  `{"tool":"order","items":{"sku":"a","qty":1}}`,
		"row not object":    `{"tool":"order","items":[1]}`,
		"float qty":         `{"tool":"order","items":[{"sku":"a","qty":1.5}]}`,
		"duplicate key":     `{"tool":"order","items":[{"sku":"a","sku":"b","qty":1}]}`,
		"nested list":       `{"tool":"order","items":[{"sku":[],"qty":1}]}`,
	} {
		if _, err := parsePayload(reply, record); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
