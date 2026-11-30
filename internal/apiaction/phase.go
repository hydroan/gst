package apiaction

import (
	"net/http"

	"github.com/stoewer/go-strcase"
)

// Phase is a phase of an action: the action itself — a standard action, Create
// and its kind and their batches, which the framework has a flow of its own
// for, or Import, Export, SSE and Stream — and, for a standard action, the
// hooks run before and after it, CreateBefore and CreateAfter. The value is the
// snake case name the service registry keys by and the logs carry; the name of
// a phase, the identifier its constant is declared with, is the DSL keyword
// declaring the action and the service method serving it.
type Phase string

// The phases of an action, each valued by its snake case name. Generated code
// refers to a phase by its name (see Phase.Name), service.Create for Create.
const (
	Create Phase = "create"
	Delete Phase = "delete"
	Update Phase = "update"
	Patch  Phase = "patch"
	List   Phase = "list"
	Get    Phase = "get"

	CreateMany Phase = "create_many"
	DeleteMany Phase = "delete_many"
	UpdateMany Phase = "update_many"
	PatchMany  Phase = "patch_many"

	CreateBefore Phase = "create_before"
	CreateAfter  Phase = "create_after"
	DeleteBefore Phase = "delete_before"
	DeleteAfter  Phase = "delete_after"
	UpdateBefore Phase = "update_before"
	UpdateAfter  Phase = "update_after"
	PatchBefore  Phase = "patch_before"
	PatchAfter   Phase = "patch_after"
	ListBefore   Phase = "list_before"
	ListAfter    Phase = "list_after"
	GetBefore    Phase = "get_before"
	GetAfter     Phase = "get_after"

	CreateManyBefore Phase = "create_many_before"
	CreateManyAfter  Phase = "create_many_after"
	DeleteManyBefore Phase = "delete_many_before"
	DeleteManyAfter  Phase = "delete_many_after"
	UpdateManyBefore Phase = "update_many_before"
	UpdateManyAfter  Phase = "update_many_after"
	PatchManyBefore  Phase = "patch_many_before"
	PatchManyAfter   Phase = "patch_many_after"

	Import Phase = "import"
	Export Phase = "export"

	SSE Phase = "sse"

	Stream Phase = "stream"
)

// actionRule is what follows from one action.
type actionRule struct {
	action Phase
	// before and after are the hooks run around the action, empty for an
	// action running none.
	before, after Phase
	// single is the action on one record a batch action is the batch of,
	// empty for every other action.
	single Phase
	// role names the service serving the action when its declaration names
	// none. Stream has none: its declaration always names its service.
	role string
	// method is the HTTP method of the route the action is registered under.
	method string
}

// actionRules holds the rule of every action, in the order the constants
// declare them. It is the one table of what follows from an action: the
// methods of Phase and Actions read it, and no other table lists an action's
// hooks, its role or its method again. Code running a hook still names it,
// as a flow names the hook it calls and the database layer the hook it
// traces.
//
// Export runs the hooks of List: the export controller reuses the list
// pipeline before it hands the records to Export.
var actionRules = []actionRule{
	{action: Create, before: CreateBefore, after: CreateAfter, role: "Creator", method: http.MethodPost},
	{action: Delete, before: DeleteBefore, after: DeleteAfter, role: "Deleter", method: http.MethodDelete},
	{action: Update, before: UpdateBefore, after: UpdateAfter, role: "Updater", method: http.MethodPut},
	{action: Patch, before: PatchBefore, after: PatchAfter, role: "Patcher", method: http.MethodPatch},
	{action: List, before: ListBefore, after: ListAfter, role: "Lister", method: http.MethodGet},
	{action: Get, before: GetBefore, after: GetAfter, role: "Getter", method: http.MethodGet},

	{action: CreateMany, before: CreateManyBefore, after: CreateManyAfter, single: Create, role: "ManyCreator", method: http.MethodPost},
	{action: DeleteMany, before: DeleteManyBefore, after: DeleteManyAfter, single: Delete, role: "ManyDeleter", method: http.MethodDelete},
	{action: UpdateMany, before: UpdateManyBefore, after: UpdateManyAfter, single: Update, role: "ManyUpdater", method: http.MethodPut},
	{action: PatchMany, before: PatchManyBefore, after: PatchManyAfter, single: Patch, role: "ManyPatcher", method: http.MethodPatch},

	{action: Import, role: "Importer", method: http.MethodPost},
	{action: Export, before: ListBefore, after: ListAfter, role: "Exporter", method: http.MethodGet},

	{action: SSE, role: "Streamer", method: http.MethodGet},

	{action: Stream, method: http.MethodGet},
}

// rule returns the rule of the action p, and false for a hook phase and for
// a value that is no phase.
func (p Phase) rule() (actionRule, bool) {
	for _, rule := range actionRules {
		if rule.action == p {
			return rule, true
		}
	}
	return actionRule{}, false
}

// Actions returns the actions, in the order their constants are declared:
// Create and its kind, the batch actions, Import, Export, SSE and Stream,
// and no hook phase.
func Actions() []Phase {
	actions := make([]Phase, len(actionRules))
	for i, rule := range actionRules {
		actions[i] = rule.action
	}
	return actions
}

// Name returns the name of the phase, the identifier its constant is
// declared with, which is the DSL keyword declaring the action and the
// service method serving it: the value in UpperCamelCase, SSE kept as the
// initialism. Generated code refers to a phase by it. Examples:
//
//	Create       -> "Create"
//	CreateBefore -> "CreateBefore"
//	UpdateMany   -> "UpdateMany"
//	SSE          -> "SSE"
func (p Phase) Name() string {
	if p == SSE {
		return "SSE"
	}
	return strcase.UpperCamelCase(string(p))
}

// Filename returns the name of the service file of the phase's action, the
// action's name with the .go suffix.
// Example:
//
//	Create       -> "create.go"
//	CreateBefore -> "create.go"
//	UpdateMany   -> "update_many.go"
func (p Phase) Filename() string {
	return string(p.Action()) + ".go"
}

// Action returns the action p belongs to: p itself for an action, and for a
// hook phase the action it is named after, Create for CreateBefore and
// CreateMany for CreateManyAfter. ListBefore and ListAfter belong to List,
// though Export runs them too. A value that is no phase is returned as it
// is.
func (p Phase) Action() Phase {
	for _, rule := range actionRules {
		if rule.action == p {
			return p
		}
		// A rule of no hooks leaves them empty, which names no phase: only a
		// hook a rule has is matched, so an empty value belongs to no action.
		if rule.before != "" && (rule.before == p || rule.after == p) {
			return rule.action
		}
	}
	return p
}

// Single returns the action on one record a batch action is the batch of,
// Create for CreateMany, and p itself for every other phase.
func (p Phase) Single() Phase {
	if rule, ok := p.rule(); ok && rule.single != "" {
		return rule.single
	}
	return p
}

// RoleName returns the name of the service serving the phase's action when
// its declaration names none. A hook phase maps to the role hosting it: the
// list_before and list_after hooks are methods of the Lister, so both map to
// "Lister". Stream maps to "": a Stream action always names its service, so
// it has no role of its own. A value that is no phase maps to "" as well.
//
// Examples:
//
//	Create          -> "Creator"
//	CreateBefore    -> "Creator"
//	UpdateMany      -> "ManyUpdater"
//	UpdateManyAfter -> "ManyUpdater"
func (p Phase) RoleName() string {
	rule, _ := p.Action().rule()
	return rule.role
}

// Before returns the hook phase run before the action p: CreateBefore for
// Create, CreateManyBefore for CreateMany, and ListBefore for Export, which
// runs the hooks of List. A phase with no such hook is returned as it is:
// an action running none, Import, SSE and Stream, and a hook phase.
func (p Phase) Before() Phase {
	if rule, ok := p.rule(); ok && rule.before != "" {
		return rule.before
	}
	return p
}

// After returns the hook phase run after the action p: CreateAfter for
// Create, CreateManyAfter for CreateMany, and ListAfter for Export, which
// runs the hooks of List. A phase with no such hook is returned as it is:
// an action running none, Import, SSE and Stream, and a hook phase.
func (p Phase) After() Phase {
	if rule, ok := p.rule(); ok && rule.after != "" {
		return rule.after
	}
	return p
}

// HTTPMethod returns the HTTP method of the route the phase is registered
// under: Create, CreateMany and Import map to "POST", Delete and DeleteMany
// to "DELETE", Update and UpdateMany to "PUT", Patch and PatchMany to
// "PATCH", and List, Get, Export, SSE and Stream to "GET", the request that
// opens the WebSocket connection of a Stream being a GET. A hook phase, run
// inside its action rather than under a route of its own, and any other
// value map to "", which is how the router and the service registry tell
// the phases they can serve. The framework router registers routes by it,
// and gg reads route methods from it.
func (p Phase) HTTPMethod() string {
	rule, _ := p.rule()
	return rule.method
}

// MethodStream is the word a Stream action is listed and authorized by in
// place of an HTTP method, on both listeners. Over HTTP the connection of a
// stream is opened with a GET and over gRPC its call is no HTTP request at
// all, and a policy written for GET or POST must let neither through: the
// router lists the route of a Stream action under this word and answers it
// as the method of a request to that route (see router.Route), and the gRPC
// registration describes the rpc of the action with it.
const MethodStream = "STREAM"
