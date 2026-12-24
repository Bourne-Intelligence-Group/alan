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
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// CompilerVersion and SemanticVersion identify a scalar program: one that
// declares no collections, invocations, supervised workers, admissions or
// FollowGenerations. Compile records both in the
// artifact, and a retained store keeps them, so a later release can still
// replay the program under the semantics it was written for.
const CompilerVersion = executor.AuthorCompilerVersion

// SemanticVersion is the program semantics of a scalar program; see
// CompilerVersion.
const SemanticVersion = executor.AuthorSemanticVersion

// CollectionSemanticVersion and CollectionCompilerVersion identify a program
// that declares collections or invocations.
const CollectionSemanticVersion = executor.CollectionSemanticVersion

// CollectionCompilerVersion is the compiler version of such a program; see
// CollectionSemanticVersion.
const CollectionCompilerVersion = executor.CollectionCompilerVersion

// SupervisionSemanticVersion and SupervisionCompilerVersion identify programs
// that declare Supervises. Definitions without it compile as before.
const SupervisionSemanticVersion = executor.SupervisionSemanticVersion

// SupervisionCompilerVersion is the compiler version of such programs.
const SupervisionCompilerVersion = executor.SupervisionCompilerVersion

// GenerationSemanticVersion and GenerationCompilerVersion identify programs
// compiled with FollowGenerations.
const GenerationSemanticVersion = executor.GenerationSemanticVersion

// GenerationCompilerVersion is the compiler version of such programs.
const GenerationCompilerVersion = executor.GenerationCompilerVersion

// SourceGeneration is the Receive binding key that binds the generation of
// the peer that sent the matched message. It needs FollowGenerations.
const SourceGeneration = executor.SourceGenerationBinding

// MaxInstructions bounds the compiled program, after Repeat is unrolled.
const MaxInstructions = 10000

// MaxNesting bounds how deeply IfEqual, Repeat and ForEach bodies may nest.
const MaxNesting = 64

// Definition is a program before compilation: its input and output records,
// the effects it may request, the ports it sends and receives on, any
// collections, invocations and supervised workers, and its Steps. Inputs are
// supplied per instance by Application; Values sets initial variables. Pass
// it to Compile.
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

// Expr is an operand of a step: a variable reference or a literal. Which one
// is fixed at compile time; a variable is read when the step runs.
type Expr struct {
	operand executor.Operand
	invalid string // why the expression cannot be compiled, if it cannot
}

// Var reads the variable name (an input, a value, a collection or a variable
// a step wrote).
func Var(name string) Expr { return Expr{operand: executor.Ref(name)} }

// String is a string literal.
func String(v string) Expr { return Expr{operand: executor.Lit(executor.Text(v))} }

// Integer is an integer literal.
func Integer(v int64) Expr { return Expr{operand: executor.Lit(executor.Int(v))} }

// Boolean is a boolean literal.
func Boolean(v bool) Expr { return Expr{operand: executor.Lit(schema.Bool(v))} }

// Offset reads the integer variable name plus delta. Overflow is an error at
// run time.
func Offset(name string, delta int64) Expr {
	return Expr{operand: executor.Operand{Ref: name, Offset: &delta}}
}

// Step is one instruction of a Definition, built by the functions in this
// package (Set, Request, Await, IfEqual, ...).
type Step struct {
	kind, name, destination, declaration, request string
	a, b                                          Expr
	values, updates                               map[string]Expr
	bindings                                      map[string]string
	yes, no                                       []Step
	count                                         int
	generation                                    bool // a holds a generation operand
	matching                                      map[string]Expr
	sent                                          string
	hasSent                                       bool
	callers                                       []uintptr // who built the step, for errors
}

// Value freezes a literal, including a bounded list used with a declared collection.
func Value(v schema.Value) Expr { return Expr{operand: executor.Lit(v.Clone())} }

// Append adds one element, built from values, to the declared collection
// name. values must fit the collection's element record.
func Append(name string, values map[string]Expr) Step {
	return written(Step{kind: "append", destination: name, values: values})
}

// ForEach runs body once per element of a list, in order. bindings maps each
// element field to the variable that receives it.
func ForEach(collection Expr, bindings map[string]string, body ...Step) Step {
	return written(Step{kind: "foreach", a: collection, bindings: bindings, yes: body})
}

// Set writes value to the variable name.
func Set(name string, value Expr) Step {
	return written(Step{kind: "set", destination: name, a: value})
}

// Add writes the integer sum a+b to the variable name.
func Add(name string, a, b Expr) Step {
	return written(Step{kind: "add", destination: name, a: a, b: b})
}

// Label marks a position that a Goto may jump forward to, from the same step
// list or one nested inside it.
func Label(name string) Step { return written(Step{kind: "label", name: name}) }

// Goto may only target a later label. Repeat and ForEach provide structured repetition.
func Goto(label string) Step { return written(Step{kind: "goto", name: label}) }

// IfEqual runs yes when a and b are equal values and no otherwise.
func IfEqual(a, b Expr, yes, no []Step) Step {
	return written(Step{kind: "if", a: a, b: b, yes: yes, no: no})
}

// Repeat runs body count times. Compile unrolls it, so the copies count
// toward MaxInstructions.
func Repeat(count int, body ...Step) Step {
	return written(Step{kind: "repeat", count: count, yes: body})
}

// Success ends the run with status "succeeded".
func Success() Step { return written(Step{kind: "end", name: "succeeded"}) }

// Failure ends the run with status "failed".
func Failure() Step { return written(Step{kind: "end", name: "failed"}) }

// Send sends values as one message on port to generation 1 of its peer.
// values must fit the port's Send record. A local port cannot send.
func Send(port string, values map[string]Expr) Step {
	return written(Step{kind: "send", declaration: port, values: values})
}

// SendTo sends on port to the given generation of its peer, which must be a
// supervised worker unless the definition sets FollowGenerations. Use it to
// reach a worker's later generation after an accepted Retry, or to reply to
// the generation bound from SourceGeneration.
func SendTo(port string, generation Expr, values map[string]Expr) Step {
	return written(Step{kind: "send", declaration: port, values: values, a: generation, generation: true})
}

// AwaitTerminal waits for the terminal outcome of the given generation of a
// supervised worker and binds fields of NewTerminalRecord(). A process restart is
// not a terminal outcome: a recovered worker continues and sends none.
func AwaitTerminal(supervision string, generation Expr, bindings map[string]string) Step {
	return written(Step{kind: "await-terminal", declaration: supervision, a: generation, bindings: bindings, generation: true})
}

// RequestLifecycle requests a declared lifecycle operation for the given
// generation of a supervised worker. It stores the request identity in request
// and applies updates in the same commit, so a counter updated here is charged
// once even if the process stops right after.
func RequestLifecycle(request, supervision, operation string, generation Expr, updates map[string]Expr) Step {
	return written(Step{kind: "request-lifecycle", destination: request, declaration: supervision, name: operation, a: generation, updates: updates, generation: true})
}

// AwaitLifecycle waits for the decision on request and binds fields of
// NewLifecycleRecord(). generation must equal the one passed to RequestLifecycle.
func AwaitLifecycle(supervision, request string, generation Expr, bindings map[string]string) Step {
	return written(Step{kind: "await-lifecycle", declaration: supervision, request: request, a: generation, bindings: bindings, generation: true})
}

// Receive waits for one message (or, on a local port, one admitted input) on
// port. bindings maps each field of the port's Receive record to the variable
// that receives it; nil binds nothing. It waits without limit; ReceiveWithin
// has a deadline.
func Receive(port string, bindings map[string]string) Step {
	return written(Step{kind: "receive", declaration: port, bindings: bindings})
}

// Request stores the committed intent identity in request and applies updates atomically.
func Request(request, effect string, values, updates map[string]Expr) Step {
	return written(Step{kind: "request", destination: request, declaration: effect, values: values, updates: updates})
}

// Await waits for the result of the request that Request stored in request
// for effect. bindings maps each result field to a variable; the field
// schema.ResultValid reports whether the adapter returned a validated result.
// A call whose outcome is unknown keeps the run waiting here, unless an
// operator releases it in a store created with Provision.UnknownRelease.
func Await(effect, request string, bindings map[string]string) Step {
	return written(Step{kind: "await", declaration: effect, request: request, bindings: bindings})
}

// Artifact owns immutable encoded bytes. Accessors return independent copies.
type Artifact struct {
	id        string
	raw       string
	catalogue string
}

// ID is the artifact's content identity.
func (a Artifact) ID() string { return a.id }

// Bytes returns a copy of the encoded program.
func (a Artifact) Bytes() []byte { return []byte(a.raw) }

// Program returns the compiled program as a store retains it, for
// runtime.Store.UpgradeRun. Application.Provision does this for the programs a
// store starts with.
func (a Artifact) Program() runtime.Artifact {
	return runtime.Artifact{ID: a.id, Semantics: artifactSemantics(a), Bytes: a.Bytes()}
}

// Metadata is the authoring view of a compiled program: its declarations
// and positions, as Artifact.Metadata returns them.
type Metadata = executor.ProgramMetadata

// EffectMetadata is one effect declaration in Metadata.
type EffectMetadata = executor.EffectDeclaration

// PortMetadata is one port declaration in Metadata.
type PortMetadata = executor.PortDeclaration

// Metadata decodes the artifact's authoring metadata. It returns the zero
// value for an artifact without any.
func (a Artifact) Metadata() Metadata {
	var p executor.Program
	_ = json.Unmarshal([]byte(a.raw), &p)
	if p.Author == nil {
		return executor.ProgramMetadata{}
	}
	return *p.Author
}
