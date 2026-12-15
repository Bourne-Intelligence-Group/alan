package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"

	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// ValueField names the element field of a list that stands for a JSON array
// of scalars: ["a","b"] is retained as [{"value":"a"},{"value":"b"}].
const ValueField = "value"

// Tool is an MCP tool declared for ALAN: the declaration a program uses and
// what the adapter needs to call it.
type Tool struct {
	// Name is the tool's MCP name; it is also the effect name.
	Name string
	// Declaration is the tool as author.ToolLoop or author.Effect needs it.
	// Its output is {"text": string}, plus the outputSchema properties when
	// DeclareOptions.StructuredOutput is set.
	Declaration author.Tool
	// Optional lists arguments the server's schema does not require. The
	// adapter omits an optional string or list argument when it is empty.
	// Optional int and bool arguments are always sent.
	Optional []string
	// ScalarLists lists arguments that are JSON arrays of scalars, retained
	// as lists of {ValueField: x} and sent as plain arrays.
	ScalarLists []string
	// HeaderParams maps an argument to the name its schema gives in
	// x-mcp-header. Over Streamable HTTP with the 2026-07-28 revision, the
	// argument's value is mirrored into the Mcp-Param-{name} header, as the
	// specification requires. Declare fills it; it must name a declared
	// string, int or bool argument.
	HeaderParams map[string]string
	// OptionalResults lists result fields the tool's outputSchema does not
	// require. When structuredContent leaves one out, the adapter fills its
	// typed default. A required field that is missing or of the wrong type
	// makes the result schema_invalid.
	OptionalResults []string
	// ScalarResultLists lists result fields that are JSON arrays of scalars,
	// retained as lists of {ValueField: x}.
	ScalarResultLists []string
	// KnownErrors marks the tool's isError results as known outcomes: the
	// deployer asserts that this tool reports an error only when it did not
	// act. Without it, an isError result leaves the call unknown.
	KnownErrors bool
}

// DeclareOptions sets the bounds a schema does not state.
type DeclareOptions struct {
	// Capability is the grant name for the tool (required).
	Capability string
	// StringBytes bounds a string without maxLength or enum. Zero means 1024.
	StringBytes int
	// ListItems bounds an array without maxItems. Zero means 16.
	ListItems int
	// TextBytes bounds the text the tool returns. Zero means 4096.
	TextBytes int
	// StructuredOutput declares the properties of the tool's outputSchema
	// as result fields beside "text", under the same rules as arguments.
	// The adapter reads them from the result's structuredContent. A tool
	// without an outputSchema gets only "text".
	StructuredOutput bool
}

type jsonSchema struct {
	Type       json.RawMessage        `json:"type"`
	Properties map[string]*jsonSchema `json:"properties"`
	Required   []string               `json:"required"`
	Items      *jsonSchema            `json:"items"`
	Enum       []json.RawMessage      `json:"enum"`
	MaxLength  *int                   `json:"maxLength"`
	MaxItems   *int                   `json:"maxItems"`
	Header     *string                `json:"x-mcp-header"`
}

func (s *jsonSchema) typeName() (string, error) {
	var t string
	if len(s.Type) == 0 {
		if len(s.Enum) > 0 {
			return "string", nil
		}
		return "", errors.New("no type")
	}
	if json.Unmarshal(s.Type, &t) != nil {
		return "", fmt.Errorf("type %s is not a single type", s.Type)
	}
	return t, nil
}

// Declare converts an MCP tool's inputSchema into an ALAN declaration. It
// accepts properties of type string (with optional enum and maxLength),
// integer, boolean, arrays of those, and arrays of objects whose properties
// are those scalars. Anything else (number, nested objects, unions,
// references) is refused with the property named; such a tool needs a
// hand-written declaration. maxLength counts characters, so a string's byte
// bound is 4 × maxLength. The server still validates its own schema.
func Declare(info ToolInfo, o DeclareOptions) (Tool, error) {
	fail := func(format string, a ...any) (Tool, error) {
		return Tool{}, fmt.Errorf("mcp: tool %q: "+format, append([]any{info.Name}, a...)...)
	}
	if info.Name == "" || o.Capability == "" {
		return fail("name and capability required")
	}
	if err := schema.CheckIdentifier(info.Name); err != nil {
		return fail("%v", err)
	}
	if o.StringBytes == 0 {
		o.StringBytes = 1024
	}
	if o.ListItems == 0 {
		o.ListItems = 16
	}
	if o.TextBytes == 0 {
		o.TextBytes = 4096
	}
	var root jsonSchema
	if len(info.InputSchema) > 0 {
		if err := json.Unmarshal(info.InputSchema, &root); err != nil {
			return fail("inputSchema: %v", err)
		}
	}
	if t, err := root.typeName(); len(info.InputSchema) > 0 && (err != nil || t != "object") {
		return fail("inputSchema must be an object")
	}
	t := Tool{Name: info.Name}
	props, err := declareProperties(root, o, true)
	if err != nil {
		return fail("%v", err)
	}
	t.Optional, t.ScalarLists, t.HeaderParams = props.optional, props.scalarLists, props.headers
	input := props.record
	if err := checkHeaderParams(Tool{HeaderParams: t.HeaderParams, Declaration: author.Tool{Input: input}}); err != nil {
		return fail("%v", err)
	}
	output := schema.Record{"text": {Kind: "string", MaxBytes: o.TextBytes}}
	if o.StructuredOutput && len(info.OutputSchema) > 0 {
		var out jsonSchema
		if err := json.Unmarshal(info.OutputSchema, &out); err != nil {
			return fail("outputSchema: %v", err)
		}
		if t, err := out.typeName(); err != nil || t != "object" {
			return fail("outputSchema must be an object")
		}
		results, err := declareProperties(out, o, false)
		if err != nil {
			return fail("outputSchema: %v", err)
		}
		for name, f := range results.record {
			switch name {
			case "text", schema.ResultValid, schema.ResultDisposition:
				return fail("outputSchema: property %q clashes with a field the adapter owns; declare this tool by hand", name)
			}
			output[name] = f
		}
		t.OptionalResults, t.ScalarResultLists = results.optional, results.scalarLists
	}
	t.Declaration = author.Tool{
		Capability: o.Capability,
		Input:      input,
		Output:     output,
	}
	return t, nil
}

type declaredProps struct {
	record      schema.Record
	optional    []string
	scalarLists []string
	headers     map[string]string
}

// declareProperties converts an object schema's properties. x-mcp-header is
// read only for an input schema.
func declareProperties(root jsonSchema, o DeclareOptions, input bool) (declaredProps, error) {
	d := declaredProps{record: schema.Record{}}
	names := make([]string, 0, len(root.Properties))
	for name := range root.Properties {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		prop := root.Properties[name]
		if prop == nil {
			return d, fmt.Errorf("property %q: empty schema", name)
		}
		kind, err := prop.typeName()
		if err != nil {
			return d, fmt.Errorf("property %q: %v", name, err)
		}
		var f schema.Field
		switch kind {
		case "array":
			f, err = listField(prop, o)
			if err == nil && f.Element[ValueField].Kind != "" && len(f.Element) == 1 && prop.Items.Properties == nil {
				d.scalarLists = append(d.scalarLists, name)
			}
		default:
			f, err = scalarField(prop, o)
		}
		if err != nil {
			return d, fmt.Errorf("property %q: %v", name, err)
		}
		d.record[name] = f
		if input && prop.Header != nil {
			if kind != "string" && kind != "integer" && kind != "boolean" {
				return d, fmt.Errorf("property %q: x-mcp-header on a %s", name, kind)
			}
			if d.headers == nil {
				d.headers = map[string]string{}
			}
			d.headers[name] = *prop.Header
		}
		if !slices.Contains(root.Required, name) {
			d.optional = append(d.optional, name)
		}
	}
	for _, name := range root.Required {
		if _, ok := root.Properties[name]; !ok {
			return d, fmt.Errorf("required property %q is not declared", name)
		}
	}
	return d, nil
}

func scalarField(s *jsonSchema, o DeclareOptions) (schema.Field, error) {
	kind, err := s.typeName()
	if err != nil {
		return schema.Field{}, err
	}
	switch kind {
	case "string":
		f := schema.Field{Kind: "string", MaxBytes: o.StringBytes}
		if s.MaxLength != nil {
			if *s.MaxLength < 0 || *s.MaxLength > schema.MaxStringBytes/4 {
				return schema.Field{}, errors.New("maxLength out of range")
			}
			f.MaxBytes = 4 * *s.MaxLength
		}
		if len(s.Enum) > 0 {
			f.MaxBytes = 0
			for _, raw := range s.Enum {
				var v string
				if json.Unmarshal(raw, &v) != nil {
					return schema.Field{}, errors.New("enum values must be strings")
				}
				f.Enum = append(f.Enum, v)
				f.MaxBytes = max(f.MaxBytes, len(v))
			}
		}
		return f, nil
	case "integer":
		return schema.Field{Kind: "int"}, nil
	case "boolean":
		return schema.Field{Kind: "bool"}, nil
	}
	return schema.Field{}, fmt.Errorf("type %q is not supported", kind)
}

func listField(s *jsonSchema, o DeclareOptions) (schema.Field, error) {
	if s.Items == nil {
		return schema.Field{}, errors.New("array without items")
	}
	items := o.ListItems
	if s.MaxItems != nil {
		if *s.MaxItems < 1 || *s.MaxItems > schema.MaxCollectionItems {
			return schema.Field{}, errors.New("maxItems out of range")
		}
		items = *s.MaxItems
	}
	if s.Items.Header != nil {
		return schema.Field{}, errors.New("x-mcp-header inside an array")
	}
	element := schema.Record{}
	kind, err := s.Items.typeName()
	if err != nil {
		return schema.Field{}, fmt.Errorf("items: %v", err)
	}
	if kind == "object" {
		if len(s.Items.Properties) == 0 {
			return schema.Field{}, errors.New("items: object without properties")
		}
		for name, p := range s.Items.Properties {
			if p == nil {
				return schema.Field{}, fmt.Errorf("items property %q: empty schema", name)
			}
			if p.Header != nil {
				return schema.Field{}, errors.New("x-mcp-header inside an array")
			}
			f, err := scalarField(p, o)
			if err != nil {
				return schema.Field{}, fmt.Errorf("items property %q: %v", name, err)
			}
			element[name] = f
		}
	} else {
		f, err := scalarField(s.Items, o)
		if err != nil {
			return schema.Field{}, fmt.Errorf("items: %v", err)
		}
		element[ValueField] = f
	}
	size, err := schema.WorstListBytes(element, items)
	if err != nil {
		return schema.Field{}, err
	}
	if size > schema.MaxCollectionBytes {
		return schema.Field{}, fmt.Errorf("worst case %d bytes is above the %d-byte list limit; lower maxItems or string bounds", size, schema.MaxCollectionBytes)
	}
	return schema.Field{Kind: "list", MaxItems: items, MaxBytes: size, Element: element}, nil
}
