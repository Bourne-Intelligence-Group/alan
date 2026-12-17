package author

import (
	"encoding/json"
	"fmt"
	"github.com/Bourne-Intelligence-Group/alan/internal/executor"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// Instance is one statically provisioned component execution. A reusable component
// is a Go authoring function returning an Artifact for its explicitly wired ports.
type Instance struct {
	Artifact Artifact
	Inputs   map[string]schema.Value
}

// Application wires named instances of compiled programs into one
// deployment. Each key is a subject name; ports name their peers by these
// keys. Provision turns it into a runtime.Provision for runtime.Create.
type Application map[string]Instance

// Provision validates static wiring and fills generation/revision defaults. It
// derives grants only for used ports and declared effects. It does not create a DB.
func (a Application) Provision() (runtime.Provision, error) {
	p := runtime.Provision{}
	if len(a) == 0 {
		return p, fmt.Errorf("empty application")
	}
	metadata := map[string]Metadata{}
	for _, name := range keys(a) {
		instance := a[name]
		if err := schema.CheckIdentifier(name); err != nil {
			return p, fmt.Errorf("component: %w", err)
		}
		if name == "" || instance.Artifact.id == "" {
			return p, fmt.Errorf("invalid component %q", name)
		}
		m := instance.Artifact.Metadata()
		if err := m.Inputs.Record.Validate(instance.Inputs); err != nil {
			return p, fmt.Errorf("component %q inputs: %w", name, err)
		}
		metadata[name] = m
	}
	permissions := map[string]runtime.Permission{}
	programs := map[string]bool{}
	add := func(permission runtime.Permission) {
		raw, _ := json.Marshal(permission)
		permissions[string(raw)] = permission
	}
	for _, name := range keys(a) {
		instance := a[name]
		m := metadata[name]
		if !programs[instance.Artifact.id] {
			p.Programs = append(p.Programs, runtime.Artifact{ID: instance.Artifact.id, Semantics: artifactSemantics(instance.Artifact), Bytes: instance.Artifact.Bytes()})
			programs[instance.Artifact.id] = true
		}
		data := map[string]schema.Value{}
		for k, v := range instance.Inputs {
			data[k] = v.Clone()
		}
		p.Subjects = append(p.Subjects, runtime.Subject{ID: name, Generation: 1, Owner: "owner:" + name, Revision: 1})
		p.Runs = append(p.Runs, runtime.InitialRun{ID: runtime.RunID{Subject: name, Generation: 1}, ProgramID: instance.Artifact.id, Projection: runtime.Projection{Status: "open", Data: data}})
		for _, portName := range keys(m.Ports) {
			port := m.Ports[portName]
			if port.Local {
				if port.ReceiveUsed {
					add(runtime.Permission{Kind: "input", Source: "local", Target: name, Operation: "input", Obligation: port.Obligation})
				}
				continue
			}
			if port.Peer == executor.HandoffPeer && instance.Artifact.catalogue != "" {
				var catalogue templateCatalogue
				if err := json.Unmarshal([]byte(instance.Artifact.catalogue), &catalogue); err != nil {
					return p, err
				}
				matched := false
				for _, t := range catalogue.Templates {
					h := t.Handoff
					if h != nil && h.Caller.Subject == name && h.CallerPort == portName {
						matched = true
					}
				}
				if matched {
					if _, exists := metadata[port.Peer]; exists {
						return p, fmt.Errorf("handoff peer aliases a component")
					}
					continue
				}
			}
			peer, ok := metadata[port.Peer]
			if !ok {
				return p, fmt.Errorf("component %q port %q: missing peer %q", name, portName, port.Peer)
			}
			if !port.SendUsed {
				continue
			}
			matched := false
			for _, other := range peer.Ports {
				if !other.Local && other.ReceiveUsed && other.Peer == name && other.Obligation == port.Obligation && other.Receive.ID == port.Send.ID {
					matched = true
				}
			}
			if !matched {
				return p, fmt.Errorf("component %q port %q: missing compatible receive boundary", name, portName)
			}
			add(runtime.Permission{Kind: "message", Source: name, Target: port.Peer, Operation: "message", Revision: 1, Obligation: port.Obligation})
		}
		for _, effectName := range keys(m.Effects) {
			effect := m.Effects[effectName]
			add(runtime.Permission{Kind: "adapter", Source: name, Target: effect.Capability, Operation: effectName, Revision: 1, Obligation: effectName})
		}
		// Supervision derives separate grants: the worker's terminal outcome to
		// the supervisor, and one lifecycle grant per declared operation.
		for _, supervision := range keys(m.Supervises) {
			d := m.Supervises[supervision]
			if _, ok := metadata[d.Worker]; !ok || d.Worker == name {
				return p, fmt.Errorf("component %q supervision %q: worker %q is not another component of this application", name, supervision, d.Worker)
			}
			add(runtime.Permission{Kind: "observation", Source: d.Worker, Target: name, Operation: "terminal", Revision: 1, Obligation: d.Obligation})
			for _, op := range d.Operations {
				add(runtime.Permission{Kind: "lifecycle", Source: name, Target: d.Worker, Operation: op, Revision: 1})
			}
		}
	}
	for _, key := range keys(permissions) {
		p.Permissions = append(p.Permissions, permissions[key])
	}
	catalogue := templateCatalogue{}
	templates := map[string]executor.TemplateDescriptor{}
	for _, instance := range a {
		if instance.Artifact.catalogue == "" {
			continue
		}
		var c templateCatalogue
		if err := json.Unmarshal([]byte(instance.Artifact.catalogue), &c); err != nil {
			return p, err
		}
		for _, t := range c.Templates {
			templates[t.ID] = t
		}
		for _, artifact := range c.Programs {
			if !programs[artifact.ID] {
				p.Programs = append(p.Programs, artifact)
				programs[artifact.ID] = true
			}
		}
	}
	for _, id := range keys(templates) {
		catalogue.Templates = append(catalogue.Templates, templates[id])
	}
	if len(templates) > 0 {
		p.Composition = &runtime.CompositionProvision{Templates: catalogue.Templates}
	}
	return p, nil
}

func artifactSemantics(a Artifact) string {
	var p executor.Program
	_ = json.Unmarshal(a.Bytes(), &p)
	return p.Semantics
}

// Root returns the resource root for the component name of a: its first
// generation as the root run and only member, every template its artifact
// may invoke (directly or from inside another template) in Templates, and
// in Capabilities the capabilities of its own effects and of every such
// template's members. limits is used as given: how much the root may start
// and spend stays the caller's choice. Set the result in the provision's
// Composition.Roots. A component that invokes nothing gets a root with no
// templates, which Create accepts only in a composition.
func (a Application) Root(name string, limits runtime.ResourceLimits) (runtime.ResourceRoot, error) {
	instance, ok := a[name]
	if !ok || instance.Artifact.id == "" {
		return runtime.ResourceRoot{}, fmt.Errorf("root: no component %q", name)
	}
	capabilities := map[string]bool{}
	for _, e := range instance.Artifact.Metadata().Effects {
		capabilities[e.Capability] = true
	}
	templates := map[string]bool{}
	if instance.Artifact.catalogue != "" {
		var c templateCatalogue
		if err := json.Unmarshal([]byte(instance.Artifact.catalogue), &c); err != nil {
			return runtime.ResourceRoot{}, err
		}
		for _, t := range c.Templates {
			templates[t.ID] = true
			for _, capability := range t.Capabilities {
				capabilities[capability] = true
			}
		}
	}
	run := runtime.RunID{Subject: name, Generation: 1}
	return runtime.ResourceRoot{Run: run, Members: []runtime.RunID{run}, Templates: keys(templates), Capabilities: keys(capabilities), Limits: limits}, nil
}
