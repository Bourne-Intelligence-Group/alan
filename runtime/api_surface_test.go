package runtime

import (
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/internal/apisurface"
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
	"AdmissionLogReport":    reflect.TypeFor[AdmissionLogReport](),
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
	"InputFence":            reflect.TypeFor[InputFence](),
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
	"MissingAdapter":        reflect.TypeFor[MissingAdapter](),
	"MissingAdaptersError":  reflect.TypeFor[MissingAdaptersError](),
	"PeerAdoption":          reflect.TypeFor[PeerAdoption](),
	"PeerAdoptionStatus":    reflect.TypeFor[PeerAdoptionStatus](),
	"PeerEvidence":          reflect.TypeFor[PeerEvidence](),
	"OversizedResult":       reflect.TypeFor[OversizedResult](),
	"PeerRoute":             reflect.TypeFor[PeerRoute](),
	"PeerStatement":         reflect.TypeFor[PeerStatement](),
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
	"RunUpgrade":            reflect.TypeFor[RunUpgrade](),
	"Store":                 reflect.TypeFor[Store](),
	"Subject":               reflect.TypeFor[Subject](),
	"TargetState":           reflect.TypeFor[TargetState](),
	"TerminalDestination":   reflect.TypeFor[TerminalDestination](),
	"UpgradeRefusal":        reflect.TypeFor[UpgradeRefusal](),
	"Value":                 reflect.TypeFor[Value](),
}

func TestPublicTypeSurface(t *testing.T) {
	declared, err := apisurface.Declared(".", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range declared {
		if _, ok := publicTypes[name]; !ok {
			t.Errorf("exported type %s is not registered in publicTypes", name)
		}
	}
	if len(declared) != len(publicTypes) {
		t.Errorf("publicTypes has %d entries, the package declares %d exported types", len(publicTypes), len(declared))
	}
	got := apisurface.Render("runtime", publicTypes)
	golden := filepath.Join("testdata", "api-surface.golden")
	if *updateSurface {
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
		t.Fatalf("public type surface changed. If intended, rerun with -update-api-surface and review the diff of %s.\n%s", golden, apisurface.Diff(string(want), got))
	}
}
