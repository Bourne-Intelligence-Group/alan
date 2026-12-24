package author_test

import (
	"fmt"
	"slices"

	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// A test can fail on the diagnostics a project cares about and print the rest.
func ExampleCheck() {
	text := schema.Record{"text": {Kind: "string", MaxBytes: 64}}
	program, err := author.Compile(author.Definition{
		Name:    "summary",
		Outputs: schema.Record{"summary": {Kind: "string", MaxBytes: 64}},
		Effects: map[string]author.Effect{
			"summarize": {Capability: "model", Output: text},
			"translate": {Capability: "model", Output: text},
		},
		Steps: []author.Step{
			author.Request("request", "summarize", nil, nil),
			author.Await("summarize", "request", map[string]string{"text": "summary"}),
			author.Success(),
		},
	})
	if err != nil {
		panic(err)
	}
	diagnostics, err := author.Check(program)
	if err != nil {
		panic(err)
	}
	fatal := []string{author.CheckUncheckedResult, author.CheckInvalidResult, author.CheckUnawaitedRequest}
	for _, d := range diagnostics {
		if slices.Contains(fatal, d.ID) {
			fmt.Println("FAIL", d.Position, d.ID)
			fmt.Println(d.Message)
			fmt.Println(d.Remedy)
		} else {
			fmt.Println("note", d.Position, d.ID)
		}
	}
	// Output:
	// FAIL steps/2:end: unchecked-result
	// output "summary" uses "text" from summarize without checking that the result is valid; without one the field is empty
	// Bind "valid" in the Await and use the field only inside IfEqual("valid", true)
	// note effects/translate unused-effect
}
