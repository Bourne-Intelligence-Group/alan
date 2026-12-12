package runtime

import (
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

var updateSurface = flag.Bool("update-api-surface", false, "rewrite testdata/api-surface.golden")

// Most of this package's data types are aliases of internal/executor types.
// apidiff and go doc stop at the alias, so a field or method changed behind
// one is invisible to them. This test resolves every exported type declared
// here through its alias and records the exported fields and methods a consumer
// can reach, recursively. A change in an internal package that alters the
// public shape then fails here and appears as a reviewed diff of the golden
// file. Regenerate with: go test ./runtime -run TestPublicTypeSurface -args -update-api-surface
var publicTypes = map[string]reflect.Type{
	"AdapterAttempt":        reflect.TypeFor[AdapterAttempt](),
	"AdapterResult":         reflect.TypeFor[AdapterResult](),
	"AdmissionResult":       reflect.TypeFor[AdmissionResult](),
	"AdmissionView":         reflect.TypeFor[AdmissionView](),
	"Artifact":              reflect.TypeFor[Artifact](),
	"BlockedReport":         reflect.TypeFor[BlockedReport](),
	"BlockedRun":            reflect.TypeFor[BlockedRun](),
	"ChainLink":             reflect.TypeFor[ChainLink](),
	"Asset":                 reflect.TypeFor[Asset](),
	"Authority":             reflect.TypeFor[Authority](),
	"AuthorityAdmission":    reflect.TypeFor[AuthorityAdmission](),
	"AuthorityDecision":     reflect.TypeFor[AuthorityDecision](),
	"AuthorityRoot":         reflect.TypeFor[AuthorityRoot](),
	"AuthorityUse":          reflect.TypeFor[AuthorityUse](),
	"Authorization":         reflect.TypeFor[Authorization](),
	"CompositionProvision":  reflect.TypeFor[CompositionProvision](),
	"ContinuationApproval":  reflect.TypeFor[ContinuationApproval](),
	"ContinuationBasis":     reflect.TypeFor[ContinuationBasis](),
	"ContinuationSlot":      reflect.TypeFor[ContinuationSlot](),
	"ContinuationView":      reflect.TypeFor[ContinuationView](),
	"DelegationClaim":       reflect.TypeFor[DelegationClaim](),
	"DispatchAdmission":     reflect.TypeFor[DispatchAdmission](),
	"DispatchAuthority":     reflect.TypeFor[DispatchAuthority](),
	"EffectAuthority":       reflect.TypeFor[EffectAuthority](),
	"EffectDispatch":        reflect.TypeFor[EffectDispatch](),
	"EffectRead":            reflect.TypeFor[EffectRead](),
	"EffectReceipt":         reflect.TypeFor[EffectReceipt](),
	"EffectSettlement":      reflect.TypeFor[EffectSettlement](),
	"EffectStage":           reflect.TypeFor[EffectStage](),
	"ExecutionDeployment":   reflect.TypeFor[ExecutionDeployment](),
	"ExecutionEffect":       reflect.TypeFor[ExecutionEffect](),
	"ExecutionRun":          reflect.TypeFor[ExecutionRun](),
	"ExecutionSnapshot":     reflect.TypeFor[ExecutionSnapshot](),
	"ExecutionStep":         reflect.TypeFor[ExecutionStep](),
	"ExternalAttempt":       reflect.TypeFor[ExternalAttempt](),
	"ExternalConsequence":   reflect.TypeFor[ExternalConsequence](),
	"ExternalReceipt":       reflect.TypeFor[ExternalReceipt](),
	"ExternalRequest":       reflect.TypeFor[ExternalRequest](),
	"HistoryPage":           reflect.TypeFor[HistoryPage](),
	"InitialRun":            reflect.TypeFor[InitialRun](),
	"Input":                 reflect.TypeFor[Input](),
	"Inspection":            reflect.TypeFor[Inspection](),
	"InspectionFeatures":    reflect.TypeFor[InspectionFeatures](),
	"Intent":                reflect.TypeFor[Intent](),
	"InvocationAdmission":   reflect.TypeFor[InvocationAdmission](),
	"InvocationClosure":     reflect.TypeFor[InvocationClosure](),
	"InvocationDescriptor":  reflect.TypeFor[InvocationDescriptor](),
	"InvocationFreeze":      reflect.TypeFor[InvocationFreeze](),
	"InvocationHandoff":     reflect.TypeFor[InvocationHandoff](),
	"InvocationOutcome":     reflect.TypeFor[InvocationOutcome](),
	"InvocationPreparation": reflect.TypeFor[InvocationPreparation](),
	"InvocationReply":       reflect.TypeFor[InvocationReply](),
	"InvocationStage":       reflect.TypeFor[InvocationStage](),
	"InvocationView":        reflect.TypeFor[InvocationView](),
	"LifecycleRequest":      reflect.TypeFor[LifecycleRequest](),
	"LifecycleResult":       reflect.TypeFor[LifecycleResult](),
	"Limits":                reflect.TypeFor[Limits](),
	"Observation":           reflect.TypeFor[Observation](),
	"ObservationView":       reflect.TypeFor[ObservationView](),
	"PendingObligation":     reflect.TypeFor[PendingObligation](),
	"Permission":            reflect.TypeFor[Permission](),
	"Projection":            reflect.TypeFor[Projection](),
	"Provision":             reflect.TypeFor[Provision](),
	"ReceiptEvidence":       reflect.TypeFor[ReceiptEvidence](),
	"ReleaseBasis":          reflect.TypeFor[ReleaseBasis](),
	"ReleaseStatus":         reflect.TypeFor[ReleaseStatus](),
	"UnknownRelease":        reflect.TypeFor[UnknownRelease](),
	"TemplateAdmission":     reflect.TypeFor[TemplateAdmission](),
	"TemplateBundle":        reflect.TypeFor[TemplateBundle](),
	"ReceiptGrant":          reflect.TypeFor[ReceiptGrant](),
	"ReceiveWait":           reflect.TypeFor[ReceiveWait](),
	"ReconciliationProfile": reflect.TypeFor[ReconciliationProfile](),
	"ReductionRef":          reflect.TypeFor[ReductionRef](),
	"ReplayReport":          reflect.TypeFor[ReplayReport](),
	"ResourceLimits":        reflect.TypeFor[ResourceLimits](),
	"ResourceRoot":          reflect.TypeFor[ResourceRoot](),
	"RevocationClaim":       reflect.TypeFor[RevocationClaim](),
	"RootCompletion":        reflect.TypeFor[RootCompletion](),
	"RunID":                 reflect.TypeFor[RunID](),
	"RunLocalState":         reflect.TypeFor[RunLocalState](),
	"RunOptions":            reflect.TypeFor[RunOptions](),
	"RunProgress":           reflect.TypeFor[RunProgress](),
	"RunReport":             reflect.TypeFor[RunReport](),
	"RunState":              reflect.TypeFor[RunState](),
	"Store":                 reflect.TypeFor[Store](),
	"Subject":               reflect.TypeFor[Subject](),
	"TargetState":           reflect.TypeFor[TargetState](),
	"TerminalDestination":   reflect.TypeFor[TerminalDestination](),
	"Value":                 reflect.TypeFor[Value](),
}

func TestPublicTypeSurface(t *testing.T) {
	declared := declaredTypes(t)
	for _, name := range declared {
		if _, ok := publicTypes[name]; !ok {
			t.Errorf("exported type %s is not registered in publicTypes", name)
		}
	}
	if len(declared) != len(publicTypes) {
		t.Errorf("publicTypes has %d entries, the package declares %d exported types", len(publicTypes), len(declared))
	}
	var out strings.Builder
	seen := map[reflect.Type]bool{}
	var queue []reflect.Type
	visit := func(typ reflect.Type) {
		// Reach named types of this module through pointers and containers.
		for typ.Name() == "" {
			switch typ.Kind() {
			case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Chan:
				typ = typ.Elem()
			case reflect.Map:
				if key := typ.Key(); strings.Contains(key.PkgPath(), "Bourne-Intelligence-Group/alan") && !seen[key] {
					seen[key] = true
					queue = append(queue, key)
				}
				typ = typ.Elem()
			default:
				return
			}
		}
		if strings.Contains(typ.PkgPath(), "Bourne-Intelligence-Group/alan") && !seen[typ] {
			seen[typ] = true
			queue = append(queue, typ)
		}
	}
	names := make([]string, 0, len(publicTypes))
	for name := range publicTypes {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		fmt.Fprintf(&out, "runtime.%s = %s\n", name, publicTypes[name])
		visit(publicTypes[name])
	}
	out.WriteString("\n")
	var blocks []string
	for len(queue) > 0 {
		typ := queue[0]
		queue = queue[1:]
		var b strings.Builder
		fmt.Fprintf(&b, "%s: %s\n", typ, typ.Kind())
		switch typ.Kind() {
		case reflect.Struct:
			for i := range typ.NumField() {
				f := typ.Field(i)
				if !f.IsExported() {
					continue
				}
				tag := ""
				if f.Tag != "" {
					tag = " `" + string(f.Tag) + "`"
				}
				embedded := ""
				if f.Anonymous {
					embedded = " (embedded)"
				}
				fmt.Fprintf(&b, "\tfield %s %s%s%s\n", f.Name, f.Type, tag, embedded)
				visit(f.Type)
			}
		case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map, reflect.Chan:
			visit(typ.Elem())
			if typ.Kind() == reflect.Map {
				visit(typ.Key())
			}
			fmt.Fprintf(&b, "\tunderlying %s\n", typ.Kind())
		case reflect.Interface:
			// Methods are listed below.
		}
		methods := func(typ reflect.Type, receiver string) {
			for i := range typ.NumMethod() {
				m := typ.Method(i)
				signature := m.Type.String()
				if typ.Kind() != reflect.Interface {
					// Drop the receiver, which reflect reports as the first input.
					in := make([]string, 0, m.Type.NumIn())
					for j := 1; j < m.Type.NumIn(); j++ {
						in = append(in, m.Type.In(j).String())
					}
					outs := make([]string, 0, m.Type.NumOut())
					for j := range m.Type.NumOut() {
						outs = append(outs, m.Type.Out(j).String())
					}
					signature = "func(" + strings.Join(in, ", ") + ") (" + strings.Join(outs, ", ") + ")"
				}
				fmt.Fprintf(&b, "\tmethod %s%s %s\n", receiver, m.Name, signature)
				for j := range m.Type.NumIn() {
					visit(m.Type.In(j))
				}
				for j := range m.Type.NumOut() {
					visit(m.Type.Out(j))
				}
			}
		}
		if typ.Kind() == reflect.Interface {
			methods(typ, "")
		} else {
			methods(reflect.PointerTo(typ), "(*) ")
		}
		blocks = append(blocks, b.String())
	}
	sort.Strings(blocks)
	out.WriteString(strings.Join(blocks, "\n"))
	golden := filepath.Join("testdata", "api-surface.golden")
	if *updateSurface {
		if err := os.WriteFile(golden, []byte(out.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != out.String() {
		t.Fatalf("public type surface changed. If intended, rerun with -update-api-surface and review the diff of %s.\n%s", golden, firstDifference(string(want), out.String()))
	}
}

func firstDifference(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	for i := 0; i < len(w) || i < len(g); i++ {
		var a, b string
		if i < len(w) {
			a = w[i]
		}
		if i < len(g) {
			b = g[i]
		}
		if a != b {
			return fmt.Sprintf("first difference at line %d:\n- %s\n+ %s", i+1, a, b)
		}
	}
	return ""
}

// declaredTypes lists the exported type names declared in this package's
// non-test files, so a new one cannot be added without registering it.
func declaredTypes(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	fset := token.NewFileSet()
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(fset, file, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range parsed.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.TYPE {
				continue
			}
			for _, spec := range gen.Specs {
				if name := spec.(*ast.TypeSpec).Name; name.IsExported() {
					names = append(names, name.Name)
				}
			}
		}
	}
	sort.Strings(names)
	return names
}
