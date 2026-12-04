package authz_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"github.com/gin-gonic/gin"
	"github.com/hydroan/gst/authz/rbac"
	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/database"
	"github.com/hydroan/gst/httpclient"
	"github.com/hydroan/gst/interceptor"
	"github.com/hydroan/gst/internal/gst"
	modelauthz "github.com/hydroan/gst/internal/modulemodel/authz"
	modeliamaccount "github.com/hydroan/gst/internal/modulemodel/iam/account"
	modeliamsession "github.com/hydroan/gst/internal/modulemodel/iam/session"
	modeliamuser "github.com/hydroan/gst/internal/modulemodel/iam/user"
	serviceiamaccount "github.com/hydroan/gst/internal/moduleservice/iam/account"
	serviceiamsession "github.com/hydroan/gst/internal/moduleservice/iam/session"
	"github.com/hydroan/gst/internal/requestctx"
	"github.com/hydroan/gst/internal/tenant"
	"github.com/hydroan/gst/internal/testutil"
	"github.com/hydroan/gst/middleware"
	"github.com/hydroan/gst/module/authz"
	"github.com/hydroan/gst/module/iam"
	"github.com/stretchr/testify/require"
)

var (
	rootUsername = "root"
	rootPassword = "12345678"

	baseURL = testutil.BaseURL()

	tenantHeader    = "X-Tenant-ID"
	tenantUserAgent = "gst-authz-tenant-test"
)

const (
	signupPath      = "/api/signup"
	loginPath       = "/api/login"
	routesPath      = "/api/authz/routes"
	menuPath        = "/api/authz/menus"
	rolePath        = "/api/authz/roles"
	roleBindingPath = "/api/authz/role-bindings"
	userAdminPath   = "/api/iam/admin/users"
	currentPath     = "/api/iam/session/current"
)

// clientAddressSeq numbers the client addresses newClientAddress hands out.
// TestMain starts it where the clock stands, so that two runs sharing one
// Redis within the window of a count do not hand out the same ones.
var clientAddressSeq atomic.Int64

// newClientAddress returns an address of a /64 no other call returned. IAM
// counts the failed logins and the signups of an IPv6 client by that prefix,
// so a client at it has those of no other test held against it.
func newClientAddress() string {
	n := clientAddressSeq.Add(1)
	return fmt.Sprintf("2001:db8:%x:%x::1", (n>>16)&0xffff, n&0xffff)
}

// from has the server take the client to be at address: the server of the
// tests trusts its loopback peers to name the client they forward for (see
// TestMain).
func from(address string) httpclient.Option {
	return httpclient.WithHeader(http.Header{"X-Forwarded-For": {address}})
}

func TestMain(m *testing.M) {
	// The loopback peers every test connects from are trusted to forward for
	// a client, so that a test logs in and signs up from an address of its
	// own (see from) rather than share the one the counts of IAM would hold
	// against all of them.
	os.Setenv(config.SERVER_TRUSTED_PROXIES, "127.0.0.1,::1")
	clientAddressSeq.Store(time.Now().UnixNano())
	testutil.Run(m, testutil.Server{
		Database: config.DBMySQL,
		Redis:    true,
		Register: func() {
			iam.Register()
			// The session check and the authorization, mounted the way a
			// project mounts them, on both listeners, in that order.
			middleware.RegisterAuth(middleware.IAMSession())
			interceptor.RegisterAuth(interceptor.IAMSession())
			// The request tenant's one source is requestctx.KeyTenantID,
			// written by trusted middleware ahead of Authz. The tests stand
			// in for a trusted gateway: registered after IAMSession, this
			// overwrites the session's tenant with the header's whenever one
			// is sent.
			middleware.RegisterAuth(func(c *gin.Context) {
				if tenantID := strings.TrimSpace(c.GetHeader(tenantHeader)); tenantID != "" {
					c.Set(requestctx.KeyTenantID, tenantID)
				}
				c.Next()
			})
			authz.Register()
			middleware.RegisterAuth(middleware.Authz())
			interceptor.RegisterAuth(interceptor.Authz())
		},
		// The probe's Stream action over HTTP, see stream_test.go.
		Routes: registerProbeStream,
		Seed:   seedBaseline,
	})
}

// seedBaseline creates the baseline rows the tests depend on: the root user
// with its password credential, and the root menu row anchoring the menu
// tree. Baseline data is application data, so the test creates it explicitly
// through the standard database chain.
func seedBaseline() error {
	ctx := context.Background()

	user := &modeliamuser.User{Username: rootUsername, Status: modeliamuser.UserStatusActive}
	user.ID = "root"
	if err := database.Database[*modeliamuser.User](ctx).Create(user); err != nil {
		return err
	}

	credential, err := serviceiamaccount.NewPasswordCredential(ctx, user.ID, rootPassword, false)
	if err != nil {
		return err
	}
	if err := database.Database[*modeliamaccount.PasswordCredential](ctx).Create(credential); err != nil {
		return err
	}

	// The ID must go into Menu's own shadowing field: the shadowed Base.ID is
	// never mapped by GORM for this model, so setting it would persist a
	// generated UUID instead of the sentinel id.
	rootMenu := &modelauthz.Menu{ID: modelauthz.RootID, ParentID: modelauthz.RootID}
	if err := database.Database[*modelauthz.Menu](ctx).Create(rootMenu); err != nil {
		return err
	}

	return nil
}

func TestAuthzRoutes(t *testing.T) {
	adminSessionID := authzAdminSessionID(t)

	t.Run("list", func(t *testing.T) {
		cli := authzSessionClient(t, adminSessionID)

		// #modelauthz.RoutesRsp {
		//   +Items => []modelauthz.Route [
		//     0 => {
		//       +Path    => "/api/authz/roles" #string
		//       +Methods => ["GET", "POST"] #[]string
		//     }
		//   ]
		// }
		rsp, err := cli.Get[modelauthz.RoutesRsp](t.Context(), routesPath)
		require.NoError(t, err)

		require.NotEmpty(t, rsp.Items, "routes list should not be empty")
		requireRoute(t, rsp.Items, "/api/authz/routes", []string{http.MethodGet})
		requireRoute(t, rsp.Items, "/api/authz/roles", []string{http.MethodGet, http.MethodPost})
		requireRoute(t, rsp.Items, "/api/authz/roles/{id}", []string{http.MethodGet, http.MethodPut, http.MethodPatch, http.MethodDelete})
		requireRoute(t, rsp.Items, "/api/authz/role-bindings", []string{http.MethodGet, http.MethodPost})
		requireRoute(t, rsp.Items, "/api/authz/role-bindings/{id}", []string{http.MethodGet, http.MethodDelete})
		requireRoute(t, rsp.Items, "/api/authz/menus", []string{http.MethodGet, http.MethodPost})
		requireRoute(t, rsp.Items, "/api/authz/menus/{id}", []string{http.MethodGet, http.MethodPut, http.MethodPatch, http.MethodDelete})
	})

	t.Run("uses_header_tenant", func(t *testing.T) {
		tenantA := authzTestUsername("tenant_routes_a")
		tenantB := authzTestUsername("tenant_routes_b")
		userID, userSessionID := authzSignupAndLoginUserWithUserAgent(t, authzTestUsername("tenant_routes_user"), "12345678", tenantUserAgent)
		roleID := authzCreateTenantRole(t, tenantA, authzTestUsername("tenant_routes_role"))
		authzBindTenantRole(t, tenantA, userID, roleID)
		authzGrantTenantPolicy(t, tenantA, roleID, gst.Permission{Object: "/api/authz/routes", Action: http.MethodGet})

		cli := authzTenantClient(t, userSessionID, tenantA)
		rsp, err := cli.Get[modelauthz.RoutesRsp](t.Context(), routesPath)
		require.NoError(t, err)
		requireRoute(t, rsp.Items, "/api/authz/routes", []string{http.MethodGet})

		cli = authzTenantClient(t, userSessionID, tenantB)
		_, err = cli.Get[modelauthz.RoutesRsp](t.Context(), routesPath)
		require.Error(t, err)
	})
}

func TestAuthzMenu(t *testing.T) {
	adminSessionID := authzAdminSessionID(t)
	userID, userSessionID := authzSignupAndLoginUser(t, authzTestUsername("authz_menu_user"), "12345678")

	t.Run("menu", func(t *testing.T) {
		cli := authzSessionClient(t, adminSessionID)
		var menuID string

		t.Run("list", func(t *testing.T) {
			list, err := cli.Get[httpclient.ListResult[*modelauthz.Menu]](t.Context(), menuPath)
			require.NoError(t, err)
			require.NotNil(t, list.Items)
			require.GreaterOrEqual(t, list.Total, 0)
			// The sentinel rows are hidden by the menu service's own filter,
			// so the seeded root menu must stay invisible to List even for
			// system_root, whom the visibility filter never restricts.
			for _, item := range list.Items {
				require.NotEqual(t, modelauthz.RootID, item.ID, "the root sentinel menu must not be listed")
			}
		})

		t.Run("create", func(t *testing.T) {
			createReq := &modelauthz.Menu{
				ParentID: "root",
				Label:    "Test Menu",
				Path:     "/test",
				Routes: []modelauthz.Route{
					{Path: "/api/authz/routes", Methods: []string{http.MethodGet}},
				},
			}
			rsp, err := cli.Post[modelauthz.Menu](t.Context(), menuPath, createReq)
			require.NoError(t, err)
			require.NotEmpty(t, rsp.ID)
			require.Equal(t, createReq.Label, rsp.Label)
			require.Equal(t, createReq.Path, rsp.Path)
			require.Equal(t, createReq.ParentID, rsp.ParentID)
			require.Equal(t, createReq.Routes, rsp.Routes)
			menuID = rsp.ID
		})

		t.Run("get", func(t *testing.T) {
			rsp, err := cli.Get[modelauthz.Menu](t.Context(), menuPath+"/"+menuID)
			require.NoError(t, err)
			require.Equal(t, menuID, rsp.ID)
			require.Equal(t, "Test Menu", rsp.Label)
			require.Equal(t, "/test", rsp.Path)
			require.Equal(t, []modelauthz.Route{{Path: "/api/authz/routes", Methods: []string{http.MethodGet}}}, []modelauthz.Route(rsp.Routes))
		})

		t.Run("update", func(t *testing.T) {
			updateReq := &modelauthz.Menu{
				ParentID: "root",
				Label:    "Test Menu Updated",
				Path:     "/test-updated",
				Routes: []modelauthz.Route{
					{Path: "/api/authz/routes", Methods: []string{http.MethodGet}},
					{Path: "/api/authz/roles", Methods: []string{http.MethodGet}},
				},
			}
			rsp, err := cli.Put[modelauthz.Menu](t.Context(), menuPath+"/"+menuID, updateReq)
			require.NoError(t, err)
			require.Equal(t, menuID, rsp.ID)
			require.Equal(t, updateReq.Label, rsp.Label)
			require.Equal(t, updateReq.Path, rsp.Path)
			require.Equal(t, updateReq.Routes, rsp.Routes)
		})

		t.Run("patch", func(t *testing.T) {
			patchReq := map[string]string{"label": "Test Menu Patched"}
			rsp, err := cli.Patch[modelauthz.Menu](t.Context(), menuPath+"/"+menuID, patchReq)
			require.NoError(t, err)
			require.Equal(t, menuID, rsp.ID)
			require.Equal(t, patchReq["label"], rsp.Label)
			require.Equal(t, "/test-updated", rsp.Path)
		})

		t.Run("list_expand", func(t *testing.T) {
			list, err := cli.Get[httpclient.ListResult[*modelauthz.Menu]](t.Context(), menuPath,
				httpclient.WithExpand("Children,Parent", 1))
			require.NoError(t, err)
			require.NotNil(t, list.Items)
			require.GreaterOrEqual(t, list.Total, 0)
		})

		t.Run("get_expands_children_to_the_depth", func(t *testing.T) {
			// Children holds the menu itself, so a depth repeats it: the
			// levels of the tree below the menu come back from one request.
			create := func(parentID, label string) string {
				t.Helper()
				rsp, err := cli.Post[modelauthz.Menu](t.Context(), menuPath, &modelauthz.Menu{ParentID: parentID, Label: label, Path: "/" + label})
				require.NoError(t, err)
				return rsp.ID
			}
			childID := create(menuID, "depth-child")
			grandchildID := create(childID, "depth-grandchild")
			t.Cleanup(func() {
				for _, id := range []string{grandchildID, childID} {
					_, err := cli.Delete[struct{}](context.Background(), menuPath+"/"+id, nil)
					require.NoError(t, err)
				}
			})

			rsp, err := cli.Get[modelauthz.Menu](t.Context(), menuPath+"/"+menuID, httpclient.WithExpand("Children", 3))
			require.NoError(t, err)
			require.Len(t, rsp.Children, 1)
			require.Equal(t, childID, rsp.Children[0].ID)
			require.Len(t, rsp.Children[0].Children, 1)
			require.Equal(t, grandchildID, rsp.Children[0].Children[0].ID)
		})

		t.Run("delete", func(t *testing.T) {
			_, err := cli.Delete[struct{}](t.Context(), menuPath+"/"+menuID, nil)
			require.NoError(t, err, "delete should return success")
		})

		// Menus are global and their routes are what every tenant's roles
		// derive permissions from, so writing one is reserved for system-level
		// subjects. An ordinary subject is refused even when a policy grants
		// it the route: the authorization middleware cannot draw this line,
		// because inside its own tenant such a subject passes it.
		t.Run("write_requires_system_subject", func(t *testing.T) {
			guardTenant := authzTestUsername("menu_guard_tenant")
			memberID, memberSessionID := authzSignupAndLoginUserWithUserAgent(
				t, authzTestUsername("menu_guard_user"), "12345678", tenantUserAgent,
			)
			guardRoleID := authzCreateTenantRole(t, guardTenant, authzTestUsername("menu_guard_role"))
			authzBindTenantRole(t, guardTenant, memberID, guardRoleID)
			authzGrantTenantPolicy(t, guardTenant, guardRoleID,
				gst.Permission{Object: menuPath, Action: http.MethodPost})

			memberCli := authzTenantClient(t, memberSessionID, guardTenant)
			_, err := memberCli.Post[modelauthz.Menu](t.Context(), menuPath, &modelauthz.Menu{
				ParentID: "root",
				Label:    "Guarded Menu",
				Path:     "/guarded-menu",
			})
			testutil.RequireError(t, err, http.StatusForbidden)
		})

		t.Run("delete_removes_menu_references", func(t *testing.T) {
			created, err := cli.Post[modelauthz.Menu](t.Context(), menuPath, &modelauthz.Menu{
				ParentID: "root",
				Label:    "Referenced Menu",
				Path:     "/referenced-menu",
			})
			require.NoError(t, err)
			require.NotEmpty(t, created.ID)
			referencedMenuID := created.ID

			role, err := cli.Post[modelauthz.Role](t.Context(), rolePath, &modelauthz.Role{
				Name:    "menu_reference_role",
				MenuIDs: []string{referencedMenuID},
			})
			require.NoError(t, err)
			require.NotEmpty(t, role.ID)
			referencedRoleID := role.ID

			_, err = cli.Delete[struct{}](t.Context(), menuPath+"/"+referencedMenuID, nil)
			require.NoError(t, err)

			got, err := cli.Get[modelauthz.Role](t.Context(), rolePath+"/"+referencedRoleID)
			require.NoError(t, err)
			require.NotContains(t, []string(got.MenuIDs), referencedMenuID)

			_, err = cli.Delete[struct{}](t.Context(), rolePath+"/"+referencedRoleID, nil)
			require.NoError(t, err)
		})

		t.Run("invalid_role_binding_shows_no_menu", func(t *testing.T) {
			// A menu of the catalog the subject's one binding does not reach:
			// the binding names a role that does not exist, so it selects
			// nothing.
			created, err := cli.Post[modelauthz.Menu](t.Context(), menuPath, &modelauthz.Menu{
				ParentID: "root",
				Label:    "Unreached Menu",
				Path:     "/unreached-menu",
			})
			require.NoError(t, err)
			require.NotEmpty(t, created.ID)
			unreachedMenuID := created.ID

			missingRoleID := "missing_role"
			invalidRoleBinding := &modelauthz.RoleBinding{
				TenantID:  tenant.Default,
				SubjectID: userID,
				RoleID:    missingRoleID,
				ID:        uuid.NewV7().String(),
			}
			require.NoError(t, database.Database[*modelauthz.RoleBinding](context.Background()).WithoutHook().Create(invalidRoleBinding))
			rbacPolicy := rbac.RBAC()
			rbacCtx := context.Background()
			require.NoError(t, rbacPolicy.AssignRole(rbacCtx, tenant.Default, userID, missingRoleID))
			require.NoError(t, rbacPolicy.SetRolePermissions(rbacCtx, tenant.Default, missingRoleID, []gst.Permission{
				{Object: "/api/authz/menus", Action: http.MethodGet},
			}))

			userMenuCli := authzSessionClient(t, userSessionID)
			list, err := userMenuCli.Get[httpclient.ListResult[*modelauthz.Menu]](t.Context(), menuPath)
			require.NoError(t, err)
			requireNoMenu(t, list.Items, unreachedMenuID)
		})

		t.Run("list_uses_current_tenant_roles", func(t *testing.T) {
			tenantA := authzTestUsername("tenant_menu_a")
			tenantB := authzTestUsername("tenant_menu_b")
			tenantUserID, tenantUserSessionID := authzSignupAndLoginUserWithUserAgent(t, authzTestUsername("tenant_menu_user"), "12345678", tenantUserAgent)

			menuA, err := cli.Post[modelauthz.Menu](t.Context(), menuPath, &modelauthz.Menu{
				ParentID: "root",
				Label:    "Tenant A Menu",
				Path:     "/tenant-a-menu",
				Routes: []modelauthz.Route{
					{Path: "/api/authz/menus", Methods: []string{http.MethodGet}},
				},
			})
			require.NoError(t, err)
			require.NotEmpty(t, menuA.ID)
			tenantAMenuID := menuA.ID

			menuB, err := cli.Post[modelauthz.Menu](t.Context(), menuPath, &modelauthz.Menu{
				ParentID: "root",
				Label:    "Tenant B Menu",
				Path:     "/tenant-b-menu",
				Routes: []modelauthz.Route{
					{Path: "/api/authz/menus", Methods: []string{http.MethodGet}},
				},
			})
			require.NoError(t, err)
			require.NotEmpty(t, menuB.ID)
			tenantBMenuID := menuB.ID

			tenantARoleID := authzCreateTenantRole(t, tenantA, authzTestUsername("tenant_menu_a_role"), tenantAMenuID)
			authzBindTenantRole(t, tenantA, tenantUserID, tenantARoleID)
			tenantBRoleID := authzCreateTenantRole(t, tenantB, authzTestUsername("tenant_menu_b_role"), tenantBMenuID)
			authzBindTenantRole(t, tenantB, tenantUserID, tenantBRoleID)

			userMenuCli := authzTenantClient(t, tenantUserSessionID, tenantA)
			list, err := userMenuCli.Get[httpclient.ListResult[*modelauthz.Menu]](t.Context(), menuPath)
			require.NoError(t, err)
			requireMenu(t, list.Items, tenantAMenuID)
			requireNoMenu(t, list.Items, tenantBMenuID)

			userMenuCli = authzTenantClient(t, tenantUserSessionID, tenantB)
			list, err = userMenuCli.Get[httpclient.ListResult[*modelauthz.Menu]](t.Context(), menuPath)
			require.NoError(t, err)
			requireMenu(t, list.Items, tenantBMenuID)
			requireNoMenu(t, list.Items, tenantAMenuID)
		})
	})
}

func TestAuthzRole(t *testing.T) {
	adminSessionID := authzAdminSessionID(t)

	t.Run("role", func(t *testing.T) {
		cli := authzSessionClient(t, adminSessionID)
		var roleID string
		var roleName string

		roleMenu, menuErr := cli.Post[modelauthz.Menu](t.Context(), menuPath, &modelauthz.Menu{
			ParentID: "root",
			Label:    "Role Test Menu",
			Path:     "/role-test",
			Routes: []modelauthz.Route{
				{Path: "/api/authz/roles", Methods: []string{http.MethodGet}},
			},
		})
		require.NoError(t, menuErr)
		require.NotEmpty(t, roleMenu.ID)
		roleMenuID := roleMenu.ID

		t.Run("list", func(t *testing.T) {
			list, err := cli.Get[httpclient.ListResult[*modelauthz.Role]](t.Context(), rolePath)
			require.NoError(t, err)
			require.NotNil(t, list.Items)
			require.GreaterOrEqual(t, list.Total, 0)
		})

		t.Run("create_requires_name", func(t *testing.T) {
			_, err := cli.Post[modelauthz.Role](t.Context(), rolePath, &modelauthz.Role{})
			requireRefusedAsInvalid(t, err)
		})

		t.Run("create_rejects_system_root", func(t *testing.T) {
			// Both the reserved ID and the reserved name are rejected, so a
			// user-created role can never masquerade as the system role.
			_, err := cli.Post[modelauthz.Role](t.Context(), rolePath, &modelauthz.Role{
				ID:   rbac.RoleSystemRoot,
				Name: "some_role_name",
			})
			requireRefusedAsInvalid(t, err)
			_, err = cli.Post[modelauthz.Role](t.Context(), rolePath, &modelauthz.Role{
				Name: rbac.RoleSystemRoot,
			})
			requireRefusedAsInvalid(t, err)
		})

		t.Run("rejects_menus_that_do_not_exist", func(t *testing.T) {
			// A dangling menu ID stored as it stands would leave the
			// permission sync silently expanding only the menus it can find —
			// a role that looks configured with a slice of it missing, and
			// nothing downstream able to see the gap.
			_, err := cli.Post[modelauthz.Role](t.Context(), rolePath, &modelauthz.Role{
				Name:    authzTestUsername("dangling_menu_role"),
				MenuIDs: []string{roleMenuID, "no/such/menu"},
			})
			testutil.RequireError(t, err, http.StatusBadRequest)
			require.ErrorContains(t, err, "menus do not exist: no/such/menu")

			created, err := cli.Post[modelauthz.Role](t.Context(), rolePath, &modelauthz.Role{
				Name:    authzTestUsername("dangling_menu_role"),
				MenuIDs: []string{roleMenuID},
			})
			require.NoError(t, err)
			_, err = cli.Put[modelauthz.Role](t.Context(), rolePath+"/"+created.ID, &modelauthz.Role{
				Name:    created.Name,
				MenuIDs: []string{"no/such/menu"},
			})
			testutil.RequireError(t, err, http.StatusBadRequest)

			_, err = cli.Delete[struct{}](t.Context(), rolePath+"/"+created.ID, nil)
			require.NoError(t, err)
		})

		t.Run("create", func(t *testing.T) {
			// The ID is framework-assigned; clients only provide the name.
			roleName = authzTestUsername("test_role")
			createReq := &modelauthz.Role{
				Name:    roleName,
				MenuIDs: []string{roleMenuID},
			}
			rsp, err := cli.Post[modelauthz.Role](t.Context(), rolePath, createReq)
			require.NoError(t, err)
			require.NotEmpty(t, rsp.ID)
			require.EqualValues(t, tenant.Default, rsp.TenantID)
			require.Equal(t, roleName, rsp.Name)
			roleID = rsp.ID
			requirePolicyRule(t, tenant.Default, roleID, "/api/authz/roles", http.MethodGet, "allow")
			requireNoPolicyRule(t, tenant.Default, roleID, "/api/authz/roles", http.MethodPost, "allow")
		})

		t.Run("get", func(t *testing.T) {
			rsp, err := cli.Get[modelauthz.Role](t.Context(), rolePath+"/"+roleID)
			require.NoError(t, err)
			require.Equal(t, roleID, rsp.ID)
			require.Equal(t, roleName, rsp.Name)
		})

		t.Run("update", func(t *testing.T) {
			updateReq := &modelauthz.Role{
				Name:    authzTestUsername("test_role_updated"),
				MenuIDs: []string{roleMenuID},
			}
			rsp, err := cli.Put[modelauthz.Role](t.Context(), rolePath+"/"+roleID, updateReq)
			require.NoError(t, err)
			require.Equal(t, roleID, rsp.ID)
			require.Equal(t, updateReq.Name, rsp.Name)
			roleName = rsp.Name
		})

		t.Run("update_name_preserves_role_id_policies", func(t *testing.T) {
			nextName := authzTestUsername("test_role_updated_again")
			_, err := cli.Put[modelauthz.Role](t.Context(), rolePath+"/"+roleID, &modelauthz.Role{
				Name:    nextName,
				MenuIDs: []string{roleMenuID},
			})
			require.NoError(t, err)

			got, err := cli.Get[modelauthz.Role](t.Context(), rolePath+"/"+roleID)
			require.NoError(t, err)
			require.Equal(t, nextName, got.Name)
			roleName = got.Name

			requirePolicyRule(t, tenant.Default, roleID, "/api/authz/roles", http.MethodGet, "allow")

			requireNoPolicyRule(t, tenant.Default, nextName, "/api/authz/roles", http.MethodGet, "allow")
		})

		// An update naming another tenant cannot move the role: the tenant
		// column is written on insert and never again. This client is
		// system_root, which acts in no single tenant, so there is no scope to
		// compare the named value against and the update is answered rather
		// than refused — a tenant-scoped caller gets tenant.ErrImmutable
		// instead. Either way the role stays where it is, which is what the
		// policies below prove.
		t.Run("tenant_update_cannot_move_the_role", func(t *testing.T) {
			// The menus are carried over so this covers the tenant alone: an
			// update dropping them would revoke the role's permissions on its
			// own, which is the documented replace semantics and not what is
			// under test here.
			current, err := cli.Get[modelauthz.Role](t.Context(), rolePath+"/"+roleID)
			require.NoError(t, err)

			_, err = cli.Put[modelauthz.Role](t.Context(), rolePath+"/"+roleID, &modelauthz.Role{
				TenantID: "other",
				Name:     current.Name,
				MenuIDs:  current.MenuIDs,
			})
			require.NoError(t, err)

			moved, err := cli.Get[modelauthz.Role](t.Context(), rolePath+"/"+roleID)
			require.NoError(t, err)
			require.EqualValues(t, tenant.Default, moved.TenantID)

			requirePolicyRule(t, tenant.Default, roleID, "/api/authz/roles", http.MethodGet, "allow")
			requireNoPolicyRule(t, "other", roleID, "/api/authz/roles", http.MethodGet, "allow")
		})

		t.Run("patch", func(t *testing.T) {
			patchReq := &modelauthz.Role{Name: roleName}
			rsp, err := cli.Patch[modelauthz.Role](t.Context(), rolePath+"/"+roleID, patchReq)
			require.NoError(t, err)
			require.Equal(t, roleID, rsp.ID)
			require.Equal(t, roleName, rsp.Name)
		})

		t.Run("patch_name", func(t *testing.T) {
			nextName := authzTestUsername("test_role_patched")
			_, err := cli.Patch[modelauthz.Role](t.Context(), rolePath+"/"+roleID, &modelauthz.Role{Name: nextName})
			require.NoError(t, err)

			got, err := cli.Get[modelauthz.Role](t.Context(), rolePath+"/"+roleID)
			require.NoError(t, err)
			require.Equal(t, nextName, got.Name)
			roleName = got.Name
		})

		t.Run("list_expand", func(t *testing.T) {
			list, err := cli.Get[httpclient.ListResult[*modelauthz.Role]](t.Context(), rolePath)
			require.NoError(t, err)
			require.NotNil(t, list.Items)
			require.GreaterOrEqual(t, list.Total, 0)
		})

		t.Run("delete", func(t *testing.T) {
			_, err := cli.Delete[struct{}](t.Context(), rolePath+"/"+roleID, nil)
			require.NoError(t, err, "delete should return success")
		})

		_, menuDelErr := cli.Delete[struct{}](t.Context(), menuPath+"/"+roleMenuID, nil)
		require.NoError(t, menuDelErr)
	})
}

func TestAuthzRoleBinding(t *testing.T) {
	adminSessionID := authzAdminSessionID(t)
	userID, _ := authzSignupAndLoginUser(t, authzTestUsername("authz_role_binding_user"), "12345678")

	t.Run("role_binding", func(t *testing.T) {
		cli := authzSessionClient(t, adminSessionID)
		var roleBindingID string
		var roleID string

		// Create a role for assigning to user.
		bindingRoleName := authzTestUsername("rb_role")
		role, err := cli.Post[modelauthz.Role](t.Context(), rolePath, &modelauthz.Role{
			Name: bindingRoleName,
		})
		require.NoError(t, err)
		require.NotEmpty(t, role.ID)
		roleID = role.ID

		t.Run("list", func(t *testing.T) {
			list, err := cli.Get[httpclient.ListResult[*modelauthz.RoleBinding]](t.Context(), roleBindingPath)
			require.NoError(t, err)
			require.NotNil(t, list.Items)
			require.GreaterOrEqual(t, list.Total, 0)
		})

		t.Run("create", func(t *testing.T) {
			createReq := &modelauthz.RoleBinding{
				SubjectID: userID,
				RoleID:    roleID,
			}
			rsp, err := cli.Post[modelauthz.RoleBinding](t.Context(), roleBindingPath, createReq)
			require.NoError(t, err)
			require.NotEmpty(t, rsp.ID)
			require.EqualValues(t, tenant.Default, rsp.TenantID)
			require.Equal(t, userID, rsp.SubjectID)
			require.Equal(t, roleID, rsp.RoleID)
			roleBindingID = rsp.ID
			requireGroupingRule(t, userID, roleID, tenant.Default)
		})

		t.Run("get", func(t *testing.T) {
			rsp, err := cli.Get[modelauthz.RoleBinding](t.Context(), roleBindingPath+"/"+roleBindingID)
			require.NoError(t, err)
			require.Equal(t, roleBindingID, rsp.ID)
			require.EqualValues(t, tenant.Default, rsp.TenantID)
			require.Equal(t, userID, rsp.SubjectID)
			require.Equal(t, roleID, rsp.RoleID)
		})

		t.Run("list_expand", func(t *testing.T) {
			list, err := cli.Get[httpclient.ListResult[*modelauthz.RoleBinding]](t.Context(), roleBindingPath)
			require.NoError(t, err)
			require.NotNil(t, list.Items)
			require.GreaterOrEqual(t, list.Total, 0)
		})

		// The binding rows and the rule that authorized them are cleared by two
		// different steps of one delete, and the rows going away is no evidence
		// that the authorization did: a rule left behind keeps allowing requests
		// with no record left to revoke it.
		t.Run("delete_role_cleans_bindings_and_their_rules", func(t *testing.T) {
			deletedRole, err := cli.Post[modelauthz.Role](t.Context(), rolePath, &modelauthz.Role{
				Name: "deleted_role",
			})
			require.NoError(t, err)
			require.NotEmpty(t, deletedRole.ID)
			deletedRoleID := deletedRole.ID

			binding, err := cli.Post[modelauthz.RoleBinding](t.Context(), roleBindingPath, &modelauthz.RoleBinding{
				SubjectID: userID,
				RoleID:    deletedRoleID,
			})
			require.NoError(t, err)
			require.NotEmpty(t, binding.ID)

			_, err = cli.Delete[struct{}](t.Context(), rolePath+"/"+deletedRoleID, nil)
			require.NoError(t, err)

			remaining := make([]*modelauthz.RoleBinding, 0)
			err = database.Database[*modelauthz.RoleBinding](context.Background()).
				WithQuery(&modelauthz.RoleBinding{TenantID: tenant.Default, RoleID: deletedRoleID}).
				List(&remaining)
			require.NoError(t, err)
			require.Empty(t, remaining)

			require.Empty(t, storedPolicies(t, "g", userID, deletedRoleID),
				"deleting a role must take the assignments that reached it with it")
		})

		t.Run("delete", func(t *testing.T) {
			_, err := cli.Delete[struct{}](t.Context(), roleBindingPath+"/"+roleBindingID, nil)
			require.NoError(t, err, "delete should return success")
		})
	})

	t.Run("subjects_in_tenant", func(t *testing.T) {
		requireRBACSubjectsInTenant(t)
	})
}

// TestIAMUserPatchTenantAuthorization covers who a tenant administrator may
// update, which is a narrower question than whether they may call the endpoint.
//
// The permission is granted on the patch route itself. Updating a user is one
// route rather than a route per field, so the grant covers every field the
// payload carries; a deployment wanting to hand out "may disable an account"
// without "may rename one" cannot express that through the route alone.
func TestIAMUserPatchTenantAuthorization(t *testing.T) {
	tenantA := authzTestUsername("tenant_iam_a")
	tenantB := authzTestUsername("tenant_iam_b")
	adminUserID, adminSessionID := authzSignupAndLoginUserWithUserAgent(t, authzTestUsername("tenant_iam_admin"), "12345678", tenantUserAgent)
	targetTenantAUserID := authzSignupUser(t, authzTestUsername("tenant_iam_target_a"), "12345678")
	targetTenantBUserID := authzSignupUser(t, authzTestUsername("tenant_iam_target_b"), "12345678")

	adminRoleID := authzCreateTenantRole(t, tenantA, authzTestUsername("tenant_iam_admin_role"))
	authzBindTenantRole(t, tenantA, adminUserID, adminRoleID)
	authzGrantTenantPolicy(t, tenantA, adminRoleID,
		gst.Permission{Object: "/api/iam/admin/users/{id}", Action: http.MethodPatch})
	tenantAMemberRoleID := authzCreateTenantRole(t, tenantA, authzTestUsername("tenant_iam_member_a_role"))
	authzBindTenantRole(t, tenantA, targetTenantAUserID, tenantAMemberRoleID)
	tenantBMemberRoleID := authzCreateTenantRole(t, tenantB, authzTestUsername("tenant_iam_member_b_role"))
	authzBindTenantRole(t, tenantB, targetTenantBUserID, tenantBMemberRoleID)
	rootMemberRoleID := authzCreateTenantRole(t, tenantA, authzTestUsername("tenant_iam_root_member_role"))
	authzBindTenantRole(t, tenantA, rootUsername, rootMemberRoleID)

	cli := authzTenantClient(t, adminSessionID, tenantA)
	rsp, err := cli.Patch[modeliamuser.AdminUserPatchRsp](t.Context(), userAdminPath+"/"+targetTenantAUserID,
		modeliamuser.AdminUserPatchReq{Status: new(modeliamuser.UserStatusActive)})
	require.NoError(t, err)
	require.Equal(t, modeliamuser.UserStatusActive, rsp.User.Status)

	_, err = cli.Patch[modeliamuser.AdminUserPatchRsp](t.Context(), userAdminPath+"/"+rootUsername,
		modeliamuser.AdminUserPatchReq{Status: new(modeliamuser.UserStatusActive)})
	testutil.RequireError(t, err, http.StatusForbidden)

	_, err = cli.Patch[modeliamuser.AdminUserPatchRsp](t.Context(), userAdminPath+"/"+targetTenantBUserID,
		modeliamuser.AdminUserPatchReq{Status: new(modeliamuser.UserStatusActive)})
	require.Error(t, err)

	cli = authzTenantClient(t, adminSessionID, tenantB)
	_, err = cli.Patch[modeliamuser.AdminUserPatchRsp](t.Context(), userAdminPath+"/"+targetTenantAUserID,
		modeliamuser.AdminUserPatchReq{Status: new(modeliamuser.UserStatusActive)})
	require.Error(t, err)
}

func TestIAMAdminUserTenantListGet(t *testing.T) {
	tenantA := authzTestUsername("tenant_admin_users_a")
	tenantB := authzTestUsername("tenant_admin_users_b")
	adminUserID, adminSessionID := authzSignupAndLoginUserWithUserAgent(t, authzTestUsername("tenant_admin_users_admin"), "12345678", tenantUserAgent)
	targetTenantAUserID := authzSignupUser(t, authzTestUsername("tenant_admin_users_target_a"), "12345678")
	targetTenantBUserID := authzSignupUser(t, authzTestUsername("tenant_admin_users_target_b"), "12345678")

	adminRoleID := authzCreateTenantRole(t, tenantA, authzTestUsername("tenant_admin_users_admin_role"))
	authzBindTenantRole(t, tenantA, adminUserID, adminRoleID)
	authzGrantTenantPolicy(t, tenantA, adminRoleID,
		gst.Permission{Object: "/api/iam/admin/users", Action: http.MethodGet},
		gst.Permission{Object: "/api/iam/admin/users/{id}", Action: http.MethodGet})
	tenantAMemberRoleID := authzCreateTenantRole(t, tenantA, authzTestUsername("tenant_admin_users_member_a_role"))
	authzBindTenantRole(t, tenantA, targetTenantAUserID, tenantAMemberRoleID)
	tenantBMemberRoleID := authzCreateTenantRole(t, tenantB, authzTestUsername("tenant_admin_users_member_b_role"))
	authzBindTenantRole(t, tenantB, targetTenantBUserID, tenantBMemberRoleID)
	rootMemberRoleID := authzCreateTenantRole(t, tenantA, authzTestUsername("tenant_admin_users_root_member_role"))
	authzBindTenantRole(t, tenantA, rootUsername, rootMemberRoleID)

	cli := authzTenantClient(t, adminSessionID, tenantA)

	t.Run("list_tenant_users", func(t *testing.T) {
		list, err := cli.Get[httpclient.ListResult[modeliamuser.AdminUserView]](t.Context(), userAdminPath)
		require.NoError(t, err)
		require.Positive(t, list.Total)
		requireAdminUserView(t, list.Items, adminUserID)
		requireAdminUserView(t, list.Items, targetTenantAUserID)
		requireNoAdminUserView(t, list.Items, targetTenantBUserID)
		requireNoAdminUserView(t, list.Items, rootUsername)
	})

	t.Run("get_tenant_user", func(t *testing.T) {
		got, err := cli.Get[modeliamuser.AdminUserGetRsp](t.Context(), userAdminPath+"/"+targetTenantAUserID)
		require.NoError(t, err)
		require.Equal(t, targetTenantAUserID, got.User.ID)
	})

	t.Run("get_other_tenant_user_forbidden", func(t *testing.T) {
		_, err := cli.Get[modeliamuser.AdminUserGetRsp](t.Context(), userAdminPath+"/"+targetTenantBUserID)
		require.Error(t, err)
	})
}

func requireRBACSubjectsInTenant(t *testing.T) {
	t.Helper()

	tenantA := authzTestUsername("tenant_subjects_a")
	tenantB := authzTestUsername("tenant_subjects_b")
	userAID := authzSignupUser(t, authzTestUsername("tenant_subjects_user_a"), "12345678")
	userBID := authzSignupUser(t, authzTestUsername("tenant_subjects_user_b"), "12345678")

	tenantARoleID := authzCreateTenantRole(t, tenantA, authzTestUsername("tenant_subjects_a_role"))
	tenantASecondRoleID := authzCreateTenantRole(t, tenantA, authzTestUsername("tenant_subjects_a_second_role"))
	tenantBRoleID := authzCreateTenantRole(t, tenantB, authzTestUsername("tenant_subjects_b_role"))
	authzBindTenantRole(t, tenantA, userAID, tenantARoleID)
	authzBindTenantRole(t, tenantA, userAID, tenantASecondRoleID)
	authzBindTenantRole(t, tenantB, userBID, tenantBRoleID)

	subjects, err := rbac.RBAC().SubjectsInTenant(context.Background(), tenantA)
	require.NoError(t, err)
	require.Contains(t, subjects, userAID)
	require.NotContains(t, subjects, userBID)
	require.Len(t, filterSubjects(subjects, userAID), 1)
}

func TestIAMLoginStoresSessionTenant(t *testing.T) {
	tenantID := authzTestUsername("tenant_login")
	username := authzTestUsername("tenant_login_user")
	password := "12345678"
	userID := authzSignupUser(t, username, password)
	roleID := authzCreateTenantRole(t, tenantID, authzTestUsername("tenant_login_role"))
	authzBindTenantRole(t, tenantID, userID, roleID)

	sessionID := loginSessionIDFromCookieWithUserAgent(t, modeliamaccount.LoginReq{
		Username: username,
		Password: password,
		TenantID: tenantID,
	}, tenantUserAgent)

	session, err := serviceiamsession.Store.LoadSession(t.Context(), sessionID)
	require.NoError(t, err)
	require.Equal(t, tenantID, session.TenantID)
}

func TestIAMLoginRejectsTenantOutsideMembership(t *testing.T) {
	username := authzTestUsername("tenant_login_forbidden_user")
	password := "12345678"
	authzSignupUser(t, username, password)

	cli, err := httpclient.New(baseURL, httpclient.WithUserAgent(tenantUserAgent))
	require.NoError(t, err)

	_, err = cli.Post[modeliamaccount.LoginRsp](t.Context(), loginPath, modeliamaccount.LoginReq{
		Username: username,
		Password: password,
		TenantID: authzTestUsername("tenant_login_forbidden"),
	})
	testutil.RequireError(t, err, http.StatusForbidden)
}

func TestIAMPrincipalReportsSystemRoot(t *testing.T) {
	t.Run("login_reports_system_root", func(t *testing.T) {
		cli, err := httpclient.New(baseURL, from(newClientAddress()))
		require.NoError(t, err)

		rsp, err := cli.Post[modeliamaccount.LoginRsp](t.Context(), loginPath, modeliamaccount.LoginReq{
			Username: rootUsername,
			Password: rootPassword,
		})
		require.NoError(t, err)
		require.True(t, rsp.Principal.IsSystemRoot)
	})

	t.Run("login_reports_subject_without_system_role", func(t *testing.T) {
		username := authzTestUsername("system_root_plain_user")
		password := "12345678"
		authzSignupUser(t, username, password)

		cli, err := httpclient.New(baseURL, from(newClientAddress()))
		require.NoError(t, err)

		rsp, err := cli.Post[modeliamaccount.LoginRsp](t.Context(), loginPath, modeliamaccount.LoginReq{
			Username: username,
			Password: password,
		})
		require.NoError(t, err)
		require.False(t, rsp.Principal.IsSystemRoot)
	})

	// The current session endpoint resolves the system role per request, so one
	// session reports a grant and a revocation without logging in again.
	t.Run("current_session_follows_system_role_changes", func(t *testing.T) {
		userID, sessionID := authzSignupAndLoginUser(t, authzTestUsername("system_root_toggle_user"), "12345678")

		roleID := authzCreateTenantRole(t, tenant.Default, authzTestUsername("system_root_toggle_role"))
		authzBindTenantRole(t, tenant.Default, userID, roleID)
		authzGrantTenantPolicy(t, tenant.Default, roleID, gst.Permission{
			Object: currentPath,
			Action: http.MethodGet,
		})
		cli := authzSessionClient(t, sessionID)

		rsp, err := cli.Get[modeliamsession.CurrentGetRsp](t.Context(), currentPath)
		require.NoError(t, err)
		require.False(t, rsp.Principal.IsSystemRoot)

		t.Cleanup(func() {
			_ = rbac.RBAC().UnassignSystemRole(context.Background(), userID, rbac.RoleSystemRoot)
		})
		require.NoError(t, rbac.RBAC().AssignSystemRole(context.Background(), userID, rbac.RoleSystemRoot))

		rsp, err = cli.Get[modeliamsession.CurrentGetRsp](t.Context(), currentPath)
		require.NoError(t, err)
		require.True(t, rsp.Principal.IsSystemRoot)

		require.NoError(t, rbac.RBAC().UnassignSystemRole(context.Background(), userID, rbac.RoleSystemRoot))

		rsp, err = cli.Get[modeliamsession.CurrentGetRsp](t.Context(), currentPath)
		require.NoError(t, err)
		require.False(t, rsp.Principal.IsSystemRoot)
	})
}

func authzAdminSessionID(t *testing.T) string {
	t.Helper()

	return loginSessionIDFromCookie(t, modeliamaccount.LoginReq{
		Username: rootUsername,
		Password: rootPassword,
	})
}

func authzSignupAndLoginUser(t *testing.T, username, password string) (string, string) {
	t.Helper()

	userID := authzSignupUser(t, username, password)
	sessionID := loginSessionIDFromCookie(t, modeliamaccount.LoginReq{
		Username: username,
		Password: password,
	})
	return userID, sessionID
}

func authzSignupAndLoginUserWithUserAgent(t *testing.T, username, password, userAgent string) (string, string) {
	t.Helper()

	userID := authzSignupUser(t, username, password)
	sessionID := loginSessionIDFromCookieWithUserAgent(t, modeliamaccount.LoginReq{
		Username: username,
		Password: password,
	}, userAgent)
	return userID, sessionID
}

func authzSignupUser(t *testing.T, username, password string) string {
	t.Helper()

	cli, err := httpclient.New(baseURL, from(newClientAddress()))
	require.NoError(t, err)
	rsp, err := cli.Post[modeliamaccount.SignupRsp](t.Context(), signupPath, modeliamaccount.SignupReq{
		Username:   username,
		Password:   password,
		RePassword: password,
	})
	require.NoError(t, err)
	require.Equal(t, username, rsp.Username)
	require.NotEmpty(t, rsp.UserID)
	require.NotEmpty(t, rsp.Message)
	return rsp.UserID
}

func authzTestUsername(prefix string) string {
	return fmt.Sprintf("%s_%d", prefix, time.Now().UnixNano())
}

func loginSessionIDFromCookie(t *testing.T, reqPayload modeliamaccount.LoginReq) string {
	t.Helper()

	return loginSessionIDFromCookieWithUserAgent(t, reqPayload, "")
}

func loginSessionIDFromCookieWithUserAgent(t *testing.T, reqPayload modeliamaccount.LoginReq, userAgent string) string {
	t.Helper()

	options := make([]httpclient.Option, 0, 1)
	if userAgent != "" {
		options = append(options, httpclient.WithUserAgent(userAgent))
	}
	cli, err := httpclient.New(baseURL, options...)
	require.NoError(t, err)

	apiResp, err := cli.Do(t.Context(), http.MethodPost, loginPath, reqPayload)
	require.NoError(t, err)

	rsp := testutil.DecodeResp[modeliamaccount.LoginRsp](t, apiResp)
	require.False(t, rsp.ServerTime.IsZero())
	require.False(t, rsp.Session.ExpiresAt.IsZero())
	if reqPayload.TenantID != "" {
		require.Equal(t, reqPayload.TenantID, rsp.Session.TenantID)
	}

	var data map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(apiResp.Data, &data), "response data: %s", string(apiResp.Data))
	require.NotContains(t, data, "session_id")

	cookie := apiResp.Cookie("session_id")
	require.NotNil(t, cookie, "session cookie not found")
	require.NotEmpty(t, cookie.Value)
	require.Regexp(t, `^[0-9a-f]{64}$`, cookie.Value)
	return cookie.Value
}

// authzSessionClient returns a client that presents the given session id.
func authzSessionClient(t *testing.T, sessionID string) *httpclient.Client {
	t.Helper()

	cli, err := httpclient.New(baseURL, httpclient.WithCookie(&http.Cookie{
		Name:  "session_id",
		Value: sessionID,
	}))
	require.NoError(t, err)
	return cli
}

// authzTenantClient returns a client that presents the given session id and
// resolves into the given tenant through the tenant header.
func authzTenantClient(t *testing.T, sessionID, tenantID string) *httpclient.Client {
	t.Helper()

	cli, err := httpclient.New(
		baseURL,
		httpclient.WithHeader(http.Header{
			tenantHeader: []string{tenantID},
		}),
		httpclient.WithUserAgent(tenantUserAgent),
		httpclient.WithCookie(&http.Cookie{
			Name:  "session_id",
			Value: sessionID,
		}),
	)
	require.NoError(t, err)
	return cli
}

func authzCreateTenantRole(t *testing.T, tenantID, name string, menuIDs ...string) string {
	t.Helper()

	// The tenant comes from the context, which is what a request would supply;
	// setting the column here would be overwritten by the stamp anyway.
	ctx := tenant.NewContext(context.Background(), tenantID)
	role := &modelauthz.Role{
		ID:      uuid.NewV7().String(),
		Name:    name,
		MenuIDs: menuIDs,
	}
	require.NoError(t, database.Database[*modelauthz.Role](ctx).Create(role))
	return role.ID
}

func authzBindTenantRole(t *testing.T, tenantID, subjectID, roleID string) {
	t.Helper()

	ctx := tenant.NewContext(context.Background(), tenantID)
	roleBinding := &modelauthz.RoleBinding{
		SubjectID: subjectID,
		RoleID:    roleID,
	}
	require.NoError(t, database.Database[*modelauthz.RoleBinding](ctx).Create(roleBinding))
}

// authzGrantTenantPolicy sets the whole permission set of a role, because that
// is what the API takes: the argument is the truth about the role, so calling
// it twice replaces rather than accumulates.
func authzGrantTenantPolicy(t *testing.T, tenantID, roleID string, permissions ...gst.Permission) {
	t.Helper()

	require.NoError(t, rbac.RBAC().SetRolePermissions(context.Background(), tenantID, roleID, permissions))
}

func filterSubjects(subjects []string, target string) []string {
	matched := make([]string, 0, 1)
	for _, subject := range subjects {
		if subject == target {
			matched = append(matched, subject)
		}
	}
	return matched
}

func requireAdminUserView(t *testing.T, users []modeliamuser.AdminUserView, userID string) modeliamuser.AdminUserView {
	t.Helper()

	for _, user := range users {
		if user.ID == userID {
			return user
		}
	}
	require.Failf(t, "admin user view not found", "user_id=%s", userID)
	return modeliamuser.AdminUserView{}
}

func requireNoAdminUserView(t *testing.T, users []modeliamuser.AdminUserView, userID string) {
	t.Helper()

	for _, user := range users {
		require.NotEqual(t, userID, user.ID)
	}
}

// TestAuthzRoleBindingAppointsTheBuiltInAdministrator covers the one binding
// that looks no role up: naming rbac.RoleAdmin appoints the tenant's
// built-in administrator, who reaches every route of that tenant on the
// tenant_admin branch and sees the whole menu catalog there, and nothing in
// any other tenant; deleting the binding takes it all back.
func TestAuthzRoleBindingAppointsTheBuiltInAdministrator(t *testing.T) {
	rootCli := authzSessionClient(t, authzAdminSessionID(t))
	tenantID := authzTestUsername("tenant_admin_appointed")
	userID, userSessionID := authzSignupAndLoginUserWithUserAgent(t, authzTestUsername("appointed_admin"), "12345678", tenantUserAgent)
	userCli := authzTenantClient(t, userSessionID, tenantID)

	// A menu of the global catalog the user holds no role for.
	menu, err := rootCli.Post[modelauthz.Menu](t.Context(), menuPath, &modelauthz.Menu{ParentID: "root", Label: "Catalog Menu", Path: "/catalog-menu"})
	require.NoError(t, err)
	require.NotEmpty(t, menu.ID)

	_, err = userCli.Get[httpclient.ListResult[*modelauthz.Role]](t.Context(), rolePath)
	testutil.RequireError(t, err, http.StatusForbidden, "permission denied")

	// The root subject acts across tenants, so the binding names its tenant.
	binding, err := rootCli.Post[modelauthz.RoleBinding](t.Context(), roleBindingPath, &modelauthz.RoleBinding{
		TenantID:  tenant.ID(tenantID),
		SubjectID: userID,
		RoleID:    rbac.RoleAdmin,
	})
	require.NoError(t, err)
	require.EqualValues(t, tenantID, binding.TenantID)
	requireGroupingRule(t, userID, rbac.RoleAdmin, tenantID)

	_, err = userCli.Get[httpclient.ListResult[*modelauthz.Role]](t.Context(), rolePath)
	require.NoError(t, err, "the administrator reaches every route of the tenant")
	decision, err := rbac.RBAC().Authorize(context.Background(), tenantID, userID, rolePath, http.MethodGet)
	require.NoError(t, err)
	require.Equal(t, rbac.GrantSourceTenantAdmin, decision.Source)

	menus, err := userCli.Get[httpclient.ListResult[*modelauthz.Menu]](t.Context(), menuPath)
	require.NoError(t, err)
	requireMenu(t, menus.Items, menu.ID)

	_, err = authzTenantClient(t, userSessionID, authzTestUsername("tenant_admin_elsewhere")).
		Get[httpclient.ListResult[*modelauthz.Role]](t.Context(), rolePath)
	testutil.RequireError(t, err, http.StatusForbidden, "permission denied")

	_, err = rootCli.Delete[struct{}](t.Context(), roleBindingPath+"/"+binding.ID, nil)
	require.NoError(t, err)
	_, err = userCli.Get[httpclient.ListResult[*modelauthz.Role]](t.Context(), rolePath)
	testutil.RequireError(t, err, http.StatusForbidden, "permission denied")
}

func requireRoute(t *testing.T, routes []modelauthz.Route, path string, methods []string) {
	t.Helper()
	for _, route := range routes {
		if route.Path == path {
			require.Equal(t, methods, route.Methods)
			return
		}
	}
	require.Failf(t, "route not found", "path: %s", path)
}

func requireMenu(t *testing.T, menus []*modelauthz.Menu, menuID string) {
	t.Helper()
	for _, menu := range menus {
		if menu.ID == menuID {
			return
		}
	}
	require.Failf(t, "menu not found", "menu_id: %s", menuID)
}

func requireNoMenu(t *testing.T, menus []*modelauthz.Menu, menuID string) {
	t.Helper()
	for _, menu := range menus {
		require.NotEqual(t, menuID, menu.ID)
	}
}

func requirePolicyRule(t *testing.T, tenant, role, object, action, effect string) {
	t.Helper()
	requireAuthzRule(t, "p", tenant, role, object, action, effect)
}

func requireNoPolicyRule(t *testing.T, tenant, role, object, action, effect string) {
	t.Helper()
	requireNoAuthzRule(t, "p", tenant, role, object, action, effect)
}

func requireGroupingRule(t *testing.T, subject, role, tenant string) {
	t.Helper()
	requireAuthzRule(t, "g", subject, role, tenant, "", "")
}

func requireAuthzRule(t *testing.T, ptype, v0, v1, v2, v3, v4 string) {
	t.Helper()
	rules := listAuthzRules(t, ptype, v0, v1, v2, v3, v4)
	require.NotEmpty(t, rules)
}

func requireNoAuthzRule(t *testing.T, ptype, v0, v1, v2, v3, v4 string) {
	t.Helper()
	rules := listAuthzRules(t, ptype, v0, v1, v2, v3, v4)
	require.Empty(t, rules)
}

func listAuthzRules(t *testing.T, ptype, v0, v1, v2, v3, v4 string) []*modelauthz.AuthzRule {
	t.Helper()
	rules := make([]*modelauthz.AuthzRule, 0)
	require.NoError(t, database.Database[*modelauthz.AuthzRule](context.Background()).WithQuery(&modelauthz.AuthzRule{
		Ptype: ptype,
		V0:    v0,
		V1:    v1,
		V2:    v2,
		V3:    v3,
		V4:    v4,
	}).List(&rules))
	return rules
}

// requireRefusedAsInvalid requires err to be the 400 a request the module's
// validation refuses is answered with: the refusal is the client's to fix,
// not a failure of the server.
func requireRefusedAsInvalid(t *testing.T, err error) {
	t.Helper()
	var refused *httpclient.Error
	require.ErrorAs(t, err, &refused)
	require.Equal(t, http.StatusBadRequest, refused.StatusCode, refused.Msg)
}
