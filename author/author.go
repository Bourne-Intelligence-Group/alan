// Package author compiles provisional declarative definitions into durable ALAN programs.
// Builders run only at authoring time. No callback or Go stack is retained at runtime.
//
// # Where to start
//
// A program is a [Definition]: named inputs and outputs, the effects it may
// request, the ports it receives on, and a list of [Step] values built with
// functions such as [Set], [Request], [Await], [IfEqual], [Receive], [Success]
// and [Failure]. [Compile] turns it into an immutable [Artifact], and
// [Application.Provision] binds named instances of artifacts into a
// runtime.Provision for runtime.Create.
//
// For an agent in which a model chooses the next tool, [ToolLoop] builds the
// whole definition from a list of tools; see the ToolLoop example. For a
// supervisor, a bounded series of observations or a collection, see
// [Definition.Supervises], [BoundedSeries] and package compose.
//
// The retained program, not the model, decides what is requested: a model's
// reply is an ordinary adapter result that the program checks before it uses
// it. Effects are performed by trusted adapters (package effects) that the
// application registers at run time.
package author

import (
	"encoding/json"
	"github.com/Bourne-Intelligence-Group/alan/internal/executor"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

const CompilerVersion = executor.AuthorCompilerVersion
const SemanticVersion = executor.AuthorSemanticVersion
const CollectionSemanticVersion = executor.CollectionSemanticVersion
const CollectionCompilerVersion = executor.CollectionCompilerVersion

// SupervisionSemanticVersion and SupervisionCompilerVersion identify programs
// that declare Supervises. Definitions without it compile as before.
const SupervisionSemanticVersion = executor.SupervisionSemanticVersion
const SupervisionCompilerVersion = executor.SupervisionCompilerVersion

// GenerationSemanticVersion and GenerationCompilerVersion identify programs
// compiled with FollowGenerations.
const GenerationSemanticVersion = executor.GenerationSemanticVersion
const GenerationCompilerVersion = executor.GenerationCompilerVersion

// SourceGeneration is the Receive binding key that binds the generation of
// the peer that sent the matched message. It needs FollowGenerations.
const SourceGeneration = executor.SourceGenerationBinding
const MaxInstructions = 10000
const MaxNesting = 64

type Definition struct {
	Name            string
	Invocations     map[string]Template
	Inputs, Outputs schema.Record
	Collections     map[string]schema.Field
	Values          map[string]schema.Value
	Templates       map[string]string
	Effects         map[string]Effect
	Ports           map[string]Port
	// Supervises names the workers this program supervises. A definition
	// with any entry compiles to SupervisionSemanticVersion.
	Supervises map[string]Supervision
	// FollowGenerations makes every peer Receive admit and match a message
	// from any generation of its declared peer, so a peer that was retried
	// can still reach this program. Bind SourceGeneration to learn which
	// generation sent the request and reply to it with SendTo. A reply to a
	// generation that has since been replaced is refused, never redirected.
	// A definition with it compiles to GenerationSemanticVersion, which also
	// accepts Supervises.
	FollowGenerations bool
	// Admissions declares template-admission obligations (Phase 4F, F1):
	// each may be used with Admit and AwaitAdmission. DynamicInvocations
	// declares invocation sites whose template is named by a value at run
	// time, used with InvokeTemplate and AwaitTemplate. A definition with
	// either compiles to AdmissionSemanticVersion, which also carries the
	// generation-following rules and accepts Supervises, and needs a store
	// created with Provision.TemplateAdmission.
	Admissions         []string
	DynamicInvocations map[string]Boundary
	Steps              []Step
}

// Supervision declares one worker of the same application. The supervisor
// receives the worker's terminal outcomes on Obligation and may request the
// listed lifecycle operations ("Retry", "CancelRun", "RetireSubject") for it.
// With no operations the worker is observed only. Provisioning derives one
// terminal grant and one lifecycle grant per operation; neither implies the
// other.
type Supervision struct {
	Worker, Obligation string
	Operations         []string
}

// NewTerminalRecord returns the record AwaitTerminal binds from: the worker
// generation's final status ("succeeded", "failed", "cancelled" or "abandoned").
// Each call returns a new map, and Compile does not read it.
func NewTerminalRecord() schema.Record {
	return schema.Record{"outcome": {Kind: "string", MaxBytes: 32}}
}

// NewLifecycleRecord returns the record AwaitLifecycle binds from. accepted
// reports the decision; successor is the new generation after an accepted
// Retry and 0 otherwise; reason and disposition explain a refusal. Each call
// returns a new map, and Compile does not read it.
func NewLifecycleRecord() schema.Record {
	return schema.Record{
		"accepted":    {Kind: "bool"},
		"reason":      {Kind: "string", MaxBytes: 256},
		"successor":   {Kind: "int"},
		"disposition": {Kind: "string", MaxBytes: 64},
	}
}

// TerminalRecord is a copy of NewTerminalRecord's record.
//
// Deprecated: Use NewTerminalRecord. Compile no longer reads this variable, so
// writing to it changes nothing; it will be removed in a later minor release.
var TerminalRecord = NewTerminalRecord()

// LifecycleRecord is a copy of NewLifecycleRecord's record.
//
// Deprecated: Use NewLifecycleRecord. Compile no longer reads this variable,
// so writing to it changes nothing; it will be removed in a later minor release.
var LifecycleRecord = NewLifecycleRecord()

// Effect names one deployment capability and its complete request/result records.
// Transport execution is supplied separately by the runtime adapter registry.
type Effect struct {
	Capability    string
	Input, Output schema.Record
}

// Port is one statically wired request/reply boundary. Peer execution is generation 1.
// Local ports accept operator input and cannot send. Obligation is an explicit contract identity.
type Port struct {
	Peer, Obligation string
	Send, Receive    schema.Record
	Local            bool
}

type Expr struct{ operand executor.Operand }

func Var(name string) Expr                 { return Expr{executor.Ref(name)} }
func String(v string) Expr                 { return Expr{executor.Lit(executor.Text(v))} }
func Integer(v int64) Expr                 { return Expr{executor.Lit(executor.Int(v))} }
func Boolean(v bool) Expr                  { return Expr{executor.Lit(schema.Bool(v))} }
func Offset(name string, delta int64) Expr { return Expr{executor.Operand{Ref: name, Offset: &delta}} }

type Step struct {
	kind, name, destination, declaration, request string
	a, b                                          Expr
	values, updates                               map[string]Expr
	bindings                                      map[string]string
	yes, no                                       []Step
	count                                         int
	generation                                    bool // a holds a generation operand
}

// Value freezes a literal, including a bounded list used with a declared collection.
func Value(v schema.Value) Expr { return Expr{executor.Lit(v.Clone())} }
func Append(name string, values map[string]Expr) Step {
	return Step{kind: "append", destination: name, values: values}
}
func ForEach(collection Expr, bindings map[string]string, body ...Step) Step {
	return Step{kind: "foreach", a: collection, bindings: bindings, yes: body}
}

func Set(name string, value Expr) Step { return Step{kind: "set", destination: name, a: value} }
func Add(name string, a, b Expr) Step  { return Step{kind: "add", destination: name, a: a, b: b} }
func Label(name string) Step           { return Step{kind: "label", name: name} }

// Goto may only target a later label. Repeat and ForEach provide structured repetition.
func Goto(label string) Step                 { return Step{kind: "goto", name: label} }
func IfEqual(a, b Expr, yes, no []Step) Step { return Step{kind: "if", a: a, b: b, yes: yes, no: no} }
func Repeat(count int, body ...Step) Step    { return Step{kind: "repeat", count: count, yes: body} }
func Success() Step                          { return Step{kind: "end", name: "succeeded"} }
func Failure() Step                          { return Step{kind: "end", name: "failed"} }
func Send(port string, values map[string]Expr) Step {
	return Step{kind: "send", declaration: port, values: values}
}

// SendTo sends on port to the given generation of its peer, which must be a
// supervised worker unless the definition sets FollowGenerations. Use it to
// reach a worker's later generation after an accepted Retry, or to reply to
// the generation bound from SourceGeneration.
func SendTo(port string, generation Expr, values map[string]Expr) Step {
	return Step{kind: "send", declaration: port, values: values, a: generation, generation: true}
}

// AwaitTerminal waits for the terminal outcome of the given generation of a
// supervised worker and binds fields of NewTerminalRecord(). A process restart is
// not a terminal outcome: a recovered worker continues and sends none.
func AwaitTerminal(supervision string, generation Expr, bindings map[string]string) Step {
	return Step{kind: "await-terminal", declaration: supervision, a: generation, bindings: bindings, generation: true}
}

// RequestLifecycle requests a declared lifecycle operation for the given
// generation of a supervised worker. It stores the request identity in request
// and applies updates in the same commit, so a counter updated here is charged
// once even if the process stops right after.
func RequestLifecycle(request, supervision, operation string, generation Expr, updates map[string]Expr) Step {
	return Step{kind: "request-lifecycle", destination: request, declaration: supervision, name: operation, a: generation, updates: updates, generation: true}
}

// AwaitLifecycle waits for the decision on request and binds fields of
// NewLifecycleRecord(). generation must equal the one passed to RequestLifecycle.
func AwaitLifecycle(supervision, request string, generation Expr, bindings map[string]string) Step {
	return Step{kind: "await-lifecycle", declaration: supervision, request: request, a: generation, bindings: bindings, generation: true}
}

func Receive(port string, bindings map[string]string) Step {
	return Step{kind: "receive", declaration: port, bindings: bindings}
}

// Request stores the committed intent identity in request and applies updates atomically.
func Request(request, effect string, values, updates map[string]Expr) Step {
	return Step{kind: "request", destination: request, declaration: effect, values: values, updates: updates}
}
func Await(effect, request string, bindings map[string]string) Step {
	return Step{kind: "await", declaration: effect, request: request, bindings: bindings}
}

// Artifact owns immutable encoded bytes. Accessors return independent copies.
type Artifact struct {
	id        string
	raw       string
	catalogue string
}

func (a Artifact) ID() string    { return a.id }
func (a Artifact) Bytes() []byte { return []byte(a.raw) }

type Metadata = executor.ProgramMetadata
type EffectMetadata = executor.EffectDeclaration
type PortMetadata = executor.PortDeclaration

func (a Artifact) Metadata() Metadata {
	var p executor.Program
	_ = json.Unmarshal([]byte(a.raw), &p)
	if p.Author == nil {
		return executor.ProgramMetadata{}
	}
	return *p.Author
}
