// Command govulncheck-fixture is a known-vulnerable program for CI. It calls
// language.ParseAcceptLanguage from golang.org/x/text v0.3.7, the symbol
// GO-2022-1059 (CVE-2022-32149) names; it is fixed in v0.3.8. The workflow requires govulncheck to report it, which shows
// the scanner, its database and its exit status work before the real scan.
// It is a separate module, so ./... in the runtime module never includes it.
package main

import (
	"fmt"
	"os"

	"golang.org/x/text/language"
)

func main() {
	tags, weights, err := language.ParseAcceptLanguage(os.Args[len(os.Args)-1])
	fmt.Println(tags, weights, err)
}
