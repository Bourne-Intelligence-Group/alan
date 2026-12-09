// Command govulncheck-fixture is a known-vulnerable program for CI. It calls
// language.Parse from golang.org/x/text v0.3.7, which GO-2022-1059 affects
// (fixed in v0.3.8). The workflow requires govulncheck to report it, which shows
// the scanner, its database and its exit status work before the real scan.
// It is a separate module, so ./... in the runtime module never includes it.
package main

import (
	"fmt"
	"os"

	"golang.org/x/text/language"
)

func main() {
	tag, err := language.Parse(os.Args[len(os.Args)-1])
	fmt.Println(tag, err)
}
