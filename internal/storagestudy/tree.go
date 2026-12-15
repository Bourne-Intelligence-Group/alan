//go:build storagestudy

// Package storagestudy holds isolated prototypes of history representations
// for audit finding CX-20261215-1. It is research code: the build tag keeps
// it out of every ordinary build, and nothing in the runtime imports it.
//
// A committed history row is two canonical JSON documents: the successor
// projection and the reduction's intent array. A list value inside either is
// encoded as {"Kind":"list",...,"List":[item,item,...]}. The prototypes split
// a document into a skeleton, in which every such item array is replaced by a
// placeholder, and the item arrays themselves. Reassembly splices the exact
// item bytes back, so a reconstructed row is byte-identical to the original.
package storagestudy

import (
	"bytes"
	"encoding/json/jsontext"
	"fmt"
)

// Doc is a document split into a skeleton and its list item arrays, in the
// order the placeholders appear in the skeleton.
type Doc struct {
	Skeleton []byte
	Lists    []List
}

// List is one list value's item array. Path names where it occurs
// (for example "Data.transcript" or "0.Payload.transcript").
type List struct {
	Path  string
	Items [][]byte
}

// placeholder marks where a list's item array was. Its index is the position
// in Doc.Lists. The byte sequence cannot occur in canonical JSON produced by
// encoding/json for these documents, because it is not valid JSON there.
func placeholder(i int) []byte { return []byte(fmt.Sprintf("\x00L%d\x00", i)) }

// Split parses canonical JSON and lifts out every "List" array that belongs
// to an object whose "Kind" is "list".
func Split(raw []byte) (Doc, error) {
	d := jsontext.NewDecoder(bytes.NewReader(raw), jsontext.AllowDuplicateNames(false))
	var doc Doc
	var out bytes.Buffer
	if err := splitValue(d, raw, &out, &doc, ""); err != nil {
		return Doc{}, err
	}
	doc.Skeleton = out.Bytes()
	return doc, nil
}

func splitValue(d *jsontext.Decoder, raw []byte, out *bytes.Buffer, doc *Doc, path string) error {
	switch d.PeekKind() {
	case '{':
		start := d.InputOffset()
		if _, err := d.ReadToken(); err != nil {
			return err
		}
		out.Write(raw[start:d.InputOffset()])
		isList := false
		for d.PeekKind() != '}' {
			before := d.InputOffset()
			name, err := d.ReadToken()
			if err != nil {
				return err
			}
			out.Write(raw[before:d.InputOffset()])
			key := name.String()
			child := key
			if path != "" {
				child = path + "." + key
			}
			if key == "List" && isList && d.PeekKind() == '[' {
				at := d.InputOffset()
				items, err := readItems(d, raw, out, at)
				if err != nil {
					return err
				}
				out.Write(placeholder(len(doc.Lists)))
				doc.Lists = append(doc.Lists, List{Path: path, Items: items})
				continue
			}
			if key == "Kind" && d.PeekKind() == '"' {
				at := d.InputOffset()
				v, err := d.ReadValue()
				if err != nil {
					return err
				}
				out.Write(raw[at:d.InputOffset()])
				isList = string(v) == `"list"`
				continue
			}
			if err := splitValue(d, raw, out, doc, child); err != nil {
				return err
			}
		}
		start = d.InputOffset()
		if _, err := d.ReadToken(); err != nil {
			return err
		}
		out.Write(raw[start:d.InputOffset()])
		return nil
	case '[':
		start := d.InputOffset()
		if _, err := d.ReadToken(); err != nil {
			return err
		}
		out.Write(raw[start:d.InputOffset()])
		for i := 0; d.PeekKind() != ']'; i++ {
			if err := splitValue(d, raw, out, doc, fmt.Sprintf("%s.%d", path, i)); err != nil {
				return err
			}
		}
		start = d.InputOffset()
		if _, err := d.ReadToken(); err != nil {
			return err
		}
		out.Write(raw[start:d.InputOffset()])
		return nil
	default:
		start := d.InputOffset()
		if _, err := d.ReadValue(); err != nil {
			return err
		}
		out.Write(raw[start:d.InputOffset()])
		return nil
	}
}

// readItems consumes an item array. It writes the bytes between at and the
// opening bracket (the name separator) to out; the placeholder stands for the
// whole bracketed array.
func readItems(d *jsontext.Decoder, raw []byte, out *bytes.Buffer, at int64) ([][]byte, error) {
	if _, err := d.ReadToken(); err != nil {
		return nil, err
	}
	span := raw[at:d.InputOffset()]
	out.Write(span[:len(span)-1])
	var items [][]byte
	for d.PeekKind() != ']' {
		v, err := d.ReadValue()
		if err != nil {
			return nil, err
		}
		items = append(items, bytes.Clone(v))
	}
	_, err := d.ReadToken()
	return items, err
}

// Join reassembles a document. lists[i] supplies the items for placeholder i.
func Join(skeleton []byte, lists [][][]byte) ([]byte, error) {
	var out bytes.Buffer
	rest := skeleton
	for i := range lists {
		p := placeholder(i)
		at := bytes.Index(rest, p)
		if at < 0 {
			return nil, fmt.Errorf("placeholder %d missing", i)
		}
		out.Write(rest[:at])
		out.WriteByte('[')
		for j, item := range lists[i] {
			if j > 0 {
				out.WriteByte(',')
			}
			out.Write(item)
		}
		out.WriteByte(']')
		rest = rest[at+len(p):]
	}
	if bytes.IndexByte(rest, 0) >= 0 {
		return nil, fmt.Errorf("unexpected placeholder")
	}
	out.Write(rest)
	return out.Bytes(), nil
}
