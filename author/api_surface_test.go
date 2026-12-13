package author

import (
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/internal/apisurface"
)

var updateSurface = flag.Bool("update-api-surface", false, "rewrite testdata/api-surface.golden")

// aliasTypes are this package's aliases of internal types. apidiff and go doc
// stop at an alias, so this test records what a caller can reach through each
// one (API-20261129-2). Regenerate with:
// go test ./author -run TestAliasTypeSurface -args -update-api-surface
var aliasTypes = map[string]reflect.Type{
	"EffectMetadata": reflect.TypeFor[EffectMetadata](),
	"Metadata":       reflect.TypeFor[Metadata](),
	"PortMetadata":   reflect.TypeFor[PortMetadata](),
}

func TestAliasTypeSurface(t *testing.T) {
	declared, err := apisurface.Declared(".", true)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range declared {
		if _, ok := aliasTypes[name]; !ok {
			t.Errorf("alias %s is not registered in aliasTypes", name)
		}
	}
	if len(declared) != len(aliasTypes) {
		t.Errorf("aliasTypes has %d entries, the package declares %d aliases", len(aliasTypes), len(declared))
	}
	got := apisurface.Render("author", aliasTypes)
	golden := filepath.Join("testdata", "api-surface.golden")
	if *updateSurface {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != got {
		t.Fatalf("author alias surface changed. If intended, rerun with -update-api-surface and review the diff of %s.\n%s", golden, apisurface.Diff(string(want), got))
	}
}
