package anthropic

import "github.com/Bourne-Intelligence-Group/alan/adapters/internal/sendproof"

// SetLookupForTest replaces name resolution for plaintext endpoints and
// returns a function that restores it.
func SetLookupForTest(l sendproof.Lookup) func() {
	old := lookup
	lookup = l
	return func() { lookup = old }
}
