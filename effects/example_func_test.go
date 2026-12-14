package effects_test

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// A tool written as a Go function. The error decides what the store keeps:
// nil is a validated result, effects.Known a known outcome, and any other
// error an unknown one that is never sent again.
func ExampleFunc() {
	words := effects.Func("example/words/v1", map[string]effects.ToolFunc{
		"upper": func(_ context.Context, r effects.Request) (map[string]schema.Value, error) {
			word := r.Payload["word"].Text
			switch word {
			case "":
				return nil, effects.Known("empty_word")
			case "flaky":
				return nil, errors.New("connection reset after sending")
			}
			return map[string]schema.Value{"text": schema.Text(strings.ToUpper(word))}, nil
		},
	})

	// The runtime builds the request from the program's declaration and calls
	// Prepare, then Execute. They are called directly here to show the result.
	for _, word := range []string{"durable", "", "flaky"} {
		prepared, err := words.Prepare(effects.Request{
			ID: "op-" + word, Key: "key-" + word, Capability: "words", Effect: "upper",
			Input:   schema.Retained{Record: schema.Record{"word": {Kind: "string", MaxBytes: 16}}},
			Output:  schema.Retained{Record: schema.Record{"text": {Kind: "string", MaxBytes: 16}}},
			Payload: map[string]schema.Value{"word": schema.Text(word)},
		})
		if err != nil {
			panic(err)
		}
		c := words.Execute(context.Background(), prepared)
		fmt.Println(strings.TrimSpace(fmt.Sprintf("%q: %s %s", word, c.Disposition, c.Payload["text"].Text)))
	}
	// Output:
	// "durable": validated DURABLE
	// "": empty_word
	// "flaky": unknown
}
