// Package authz is the RBAC authorization module: roles, role bindings,
// authorization rules and menus, with the routes that manage them. Register
// adds the module to a project.
package authz

import (
	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/model"
	"github.com/hydroan/gst/internal/module"
	serviceauthz "github.com/hydroan/gst/internal/moduleservice/authz"
)

// Register registers RBAC authorization modules.
//
// Modules:
//   - Role
//   - RoleBinding
//   - AuthzRule
//   - Menu
//   - Routes
//
// Routes:
//   - GET    /api/authz/routes
//   - POST   /api/authz/roles
//   - DELETE /api/authz/roles/:id
//   - PUT    /api/authz/roles/:id
//   - PATCH  /api/authz/roles/:id
//   - GET    /api/authz/roles
//   - GET    /api/authz/roles/:id
//   - POST   /api/authz/role-bindings
//   - DELETE /api/authz/role-bindings/:id
//   - GET    /api/authz/role-bindings
//   - GET    /api/authz/role-bindings/:id
//   - POST   /api/authz/menus
//   - DELETE /api/authz/menus/:id
//   - PUT    /api/authz/menus/:id
//   - PATCH  /api/authz/menus/:id
//   - GET    /api/authz/menus
//   - GET    /api/authz/menus/:id
//
// Middleware and interceptor: Register mounts none. The project mounts the
// authorization itself, middleware.Authz() with middleware.RegisterAuth after
// the middleware that establishes the authenticated subject,
// middleware.IAMSession() with the built-in IAM module, so that Authz reads
// the requestctx.KeyUserID the session check wrote; and, when it serves gRPC,
// interceptor.Authz() after interceptor.IAMSession() with
// interceptor.RegisterAuth. Mounted ahead of the authentication, Authz sees
// every request as anonymous and refuses it with "permission denied".
//
// The request tenant is read from requestctx.KeyTenantID, which IAMSession
// fills from the session; a deployment whose tenant arrives another way
// registers its own middleware between the two and overwrites it. See
// middleware.Authz.
func Register() {
	// Register AuthzRule explicitly because the policy adapter manages this
	// table, and no module serves it through actions.
	model.Register[*AuthzRule]()

	module.Use(
		module.NewWrapper[*Role, *Role, *Role]("authz/roles", false),
		module.Resource(
			apiaction.Create,
			apiaction.Delete,
			apiaction.Update,
			apiaction.Patch,
			apiaction.List,
			apiaction.Get,
		),
	)

	module.Use(
		module.NewWrapper[*RoleBinding, *RoleBinding, *RoleBinding]("authz/role-bindings", false),
		module.Resource(
			apiaction.Create,
			apiaction.Delete,
			apiaction.List,
			apiaction.Get,
		),
	)

	module.Use(
		module.NewWrapper("authz/menus", false, &serviceauthz.MenuService{}),
		module.Resource(
			apiaction.Create,
			apiaction.Delete,
			apiaction.Update,
			apiaction.Patch,
			apiaction.List,
			apiaction.Get,
		),
	)

	module.Use(module.NewWrapper("authz/routes", false, &serviceauthz.RoutesService{}), module.Resource(apiaction.List))
}
