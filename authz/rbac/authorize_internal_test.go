package rbac

import (
	"context"
	"slices"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

// TestAuthorizeNamesTheGrantingRule covers one case per branch a decision can
// take, plus the denials that have no granting rule to name and report what
// they were missing instead.
func TestAuthorizeNamesTheGrantingRule(t *testing.T) {
	r := newAuthorizeFixture(t)
	ctx := context.Background()

	cases := []struct {
		name        string
		subject     string
		object      string
		wantAllowed bool
		wantSource  GrantSource
		wantReason  DenyReason
		wantRule    []string
	}{
		{
			name:        "system role",
			subject:     "u_system",
			object:      "/api/things",
			wantAllowed: true,
			wantSource:  GrantSourceSystemRoot,
		},
		{
			name:        "tenant admin",
			subject:     "u_admin",
			object:      "/api/things",
			wantAllowed: true,
			wantSource:  GrantSourceTenantAdmin,
		},
		{
			name:        "authenticated policy",
			subject:     "u_plain",
			object:      "/api/open",
			wantAllowed: true,
			wantSource:  GrantSourceAuthenticated,
			wantRule:    []string{"*", RoleAuthenticated, "/api/open", "GET", "allow"},
		},
		{
			name:        "role policy",
			subject:     "u_member",
			object:      "/api/things",
			wantAllowed: true,
			wantSource:  GrantSourceRole,
			wantRule:    []string{"default", "role_a", "/api/things", "GET", "allow"},
		},
		{
			name:        "denied for holding no role",
			subject:     "u_plain",
			object:      "/api/things",
			wantAllowed: false,
			wantReason:  DenyReasonNoRole,
		},
		{
			name:        "denied for holding no permission",
			subject:     "u_member",
			object:      "/api/unreachable",
			wantAllowed: false,
			wantReason:  DenyReasonNoPolicy,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			decision, err := r.Authorize(ctx, "default", c.subject, c.object, "GET")
			allowed := decision.Allowed
			source := decision.Source
			rule := decision.MatchedRule
			if err != nil {
				t.Fatal(err)
			}
			if allowed != c.wantAllowed {
				t.Fatalf("allowed: expected %v, got %v", c.wantAllowed, allowed)
			}
			if source != c.wantSource {
				t.Errorf("source: expected %q, got %q", c.wantSource, source)
			}
			if decision.Reason != c.wantReason {
				t.Errorf("reason: expected %q, got %q", c.wantReason, decision.Reason)
			}
			if !slices.Equal(rule, c.wantRule) {
				t.Errorf("rule: expected %v, got %v", c.wantRule, rule)
			}
		})
	}
}

// TestAuthorizeReportsStrongestSource pins the branch order. A subject holding
// both a system role and a role policy for the same object is allowed by either
// one, and only the stronger answers the question the field exists for:
// revoking the role policy would not take the access away.
func TestAuthorizeReportsStrongestSource(t *testing.T) {
	r := newAuthorizeFixture(t)
	seed(t, tenantRoleGrouping, []string{"u_system", "role_a", "default"})

	decision, err := r.Authorize(context.Background(), "default", "u_system", "/api/things", "GET")
	source := decision.Source
	rule := decision.MatchedRule
	if err != nil {
		t.Fatal(err)
	}
	if source != GrantSourceSystemRoot {
		t.Errorf("expected the system role to outrank the role policy, got %q", source)
	}
	if rule != nil {
		t.Errorf("expected no rule for a source that consults none, got %v", rule)
	}
}

// TestAuthorizeOmitsRuleForPolicylessBranches guards the reason the
// rule is withheld above: those two branches are answered before the engine is
// entered, so no stored row took part in the decision and naming one would
// point at a grant that is not the reason for the access — here, for an
// entirely different object.
func TestAuthorizeOmitsRuleForPolicylessBranches(t *testing.T) {
	r := newAuthorizeFixture(t)
	ctx := context.Background()

	for _, subject := range []string{"u_system", "u_admin"} {
		decision, err := r.Authorize(ctx, "default", subject, "/api/unrelated", "DELETE")
		rule := decision.MatchedRule
		if err != nil {
			t.Fatal(err)
		}
		if rule != nil {
			t.Errorf("%s: expected no rule, got %v", subject, rule)
		}
	}
}

// TestAuthorizeResolvesInheritedRoleLinks pins that the two role branches
// decided outside the matcher reach a role the way the matcher's g function
// does: through another role as well as directly.
//
// A lookup of the grouping rules as written answers no to both cases below, so
// a branch built that way would silently refuse access g grants.
func TestAuthorizeResolvesInheritedRoleLinks(t *testing.T) {
	r := newAuthorizeFixture(t)
	ctx := context.Background()

	for _, grouping := range [][]string{
		{"u_relayed_system", "relay_role"},
		{"relay_role", RoleSystemRoot},
	} {
		seed(t, systemRoleGrouping, grouping)
	}
	for _, grouping := range [][]string{
		{"u_relayed_admin", "relay_tenant_role", "default"},
		{"relay_tenant_role", RoleAdmin, "default"},
	} {
		seed(t, tenantRoleGrouping, grouping)
	}

	cases := []struct {
		name       string
		subject    string
		wantSource GrantSource
	}{
		{"system role through another role", "u_relayed_system", GrantSourceSystemRoot},
		{"tenant admin through another role", "u_relayed_admin", GrantSourceTenantAdmin},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			decision, err := r.Authorize(ctx, "default", c.subject, "/api/unrelated", "DELETE")
			allowed := decision.Allowed
			source := decision.Source
			if err != nil {
				t.Fatal(err)
			}
			if !allowed {
				t.Fatalf("expected %s to reach the role through relay_role", c.subject)
			}
			if source != c.wantSource {
				t.Errorf("source: expected %q, got %q", c.wantSource, source)
			}
		})
	}
}

// TestHasSystemRoleAgreesWithAuthorize pins the two entry points that answer
// whether a subject holds a system role to one resolution.
//
// Authorize grants a system_root subject every object in every tenant, and
// every caller of HasSystemRole is a guard over that grant: refusing a tenant
// administrator a root target, exempting root from menu filtering, reporting
// root at login. An answer weaker than Authorize's does not merely disagree,
// it leaves those guards open for the one subject the grant is widest for.
func TestHasSystemRoleAgreesWithAuthorize(t *testing.T) {
	r := newAuthorizeFixture(t)
	ctx := context.Background()

	for _, grouping := range [][]string{
		{"u_relayed_system", "relay_role"},
		{"relay_role", RoleSystemRoot},
	} {
		seed(t, systemRoleGrouping, grouping)
	}

	cases := []struct {
		name    string
		subject string
		want    bool
	}{
		{"assigned directly", "u_system", true},
		{"reached through another role", "u_relayed_system", true},
		{"holds no system role", "u_member", false},
		{"named after the role", RoleSystemRoot, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			held, err := r.HasSystemRole(ctx, c.subject, RoleSystemRoot)
			if err != nil {
				t.Fatal(err)
			}
			if held != c.want {
				t.Errorf("HasSystemRole: expected %v, got %v", c.want, held)
			}

			decision, err := r.Authorize(ctx, "default", c.subject, "/api/unrelated", "DELETE")
			if err != nil {
				t.Fatal(err)
			}
			if grantedAsRoot := decision.Source == GrantSourceSystemRoot; grantedAsRoot != held {
				t.Errorf(
					"Authorize reported source %q while HasSystemRole reported %v",
					decision.Source, held,
				)
			}
		})
	}
}

// TestAuthorizeRejectsSubjectsNamedAfterARole covers Casbin's self-match: its
// role manager answers yes whenever the subject and the role are the same name,
// which would hand tenant-wide or cross-tenant access to whoever registers
// under that name. The matcher guards against it with an inequality, and the
// branches decided outside it have to as well.
func TestAuthorizeRejectsSubjectsNamedAfterARole(t *testing.T) {
	r := newAuthorizeFixture(t)
	ctx := context.Background()

	for _, subject := range []string{RoleSystemRoot, RoleAdmin} {
		t.Run(subject, func(t *testing.T) {
			decision, err := r.Authorize(ctx, "default", subject, "/api/unrelated", "DELETE")
			allowed := decision.Allowed
			source := decision.Source
			if err != nil {
				t.Fatal(err)
			}
			if allowed {
				t.Errorf("a subject named %q must not receive that role, got source %q", subject, source)
			}
		})
	}
}

// TestAuthorizeWithoutPoliciesAnswersTheRoleBranches covers a deployment whose
// policy table is empty, which is what a fresh install is before any role is
// configured. The role branches are decided before any policy is consulted, so
// they keep the built-in roles reachable at that point.
func TestAuthorizeWithoutPoliciesAnswersTheRoleBranches(t *testing.T) {
	r := newTestRBAC(t, 0)
	ctx := context.Background()

	seed(t, systemRoleGrouping, []string{"u_system", RoleSystemRoot})
	seed(t, tenantRoleGrouping, []string{"u_admin", RoleAdmin, "default"})

	cases := []struct {
		name        string
		subject     string
		wantAllowed bool
		wantSource  GrantSource
	}{
		{"system role", "u_system", true, GrantSourceSystemRoot},
		{"tenant admin", "u_admin", true, GrantSourceTenantAdmin},
		{"subject holding neither", "u_plain", false, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			decision, err := r.Authorize(ctx, "default", c.subject, "/api/things", "GET")
			allowed := decision.Allowed
			source := decision.Source
			if err != nil {
				t.Fatal(err)
			}
			if allowed != c.wantAllowed {
				t.Fatalf("allowed: expected %v, got %v", c.wantAllowed, allowed)
			}
			if source != c.wantSource {
				t.Errorf("source: expected %q, got %q", c.wantSource, source)
			}
		})
	}
}

// TestAuthorizeReadsStoredObjectsAsTemplates covers the two ways a stored
// object read as a regular expression reaches past the route it names.
//
// An object is data: it comes from a menu route binding, or from a permission
// an application writes. Read as a regular expression, a metacharacter in one
// reaches routes the policy never named, and one that does not compile fails
// every request that reaches it. Both are exercised by a single denial, which
// evaluates every rule of the subject's role on its way to answering no.
func TestAuthorizeReadsStoredObjectsAsTemplates(t *testing.T) {
	r := newAuthorizeFixture(t)
	ctx := context.Background()

	// Both rows are grants held by u_member, who holds role_a.
	for _, policy := range [][]string{
		{"default", "role_a", "/api/.*", "GET", "allow"},
		{"default", "role_a", "/api/items/[", "GET", "allow"},
	} {
		seed(t, "p", policy)
	}

	decision, err := r.Authorize(ctx, "default", "u_member", "/api/authz/roles", "GET")
	allowed := decision.Allowed
	if err != nil {
		t.Fatalf("a stored template that cannot compile must not fail unrelated decisions: %v", err)
	}
	if allowed {
		t.Error(`a stored "/api/.*" must not reach a route it does not name`)
	}

	// The grants the two rows do carry are the paths they spell, and the
	// ordinary ones around them are untouched.
	for _, object := range []string{"/api/.*", "/api/items/[", "/api/things"} {
		decision, err = r.Authorize(ctx, "default", "u_member", object, "GET")
		allowed := decision.Allowed
		if err != nil {
			t.Fatal(err)
		}
		if !allowed {
			t.Errorf("expected %q to stay granted", object)
		}
	}
}

func newAuthorizeFixture(t *testing.T) *rbac {
	t.Helper()

	r := newTestRBAC(t, 0)
	for _, policy := range [][]string{
		{"default", "role_a", "/api/things", "GET", "allow"},
		{"*", RoleAuthenticated, "/api/open", "GET", "allow"},
	} {
		seed(t, "p", policy)
	}
	for _, grouping := range [][]string{
		{"u_member", "role_a", "default"},
		{"u_admin", RoleAdmin, "default"},
	} {
		seed(t, tenantRoleGrouping, grouping)
	}
	seed(t, systemRoleGrouping, []string{"u_system", RoleSystemRoot})
	return r
}

// TestAuthorizeCountsEveryDecision covers the counter an operator reads to tell
// a deployment denying nothing from one denying everything.
//
// The three outcomes are kept apart because they answer different questions: an
// error is not a denial, and folding it into one would move the count the other
// is read for. Each carries only the label its effect can fill, so a denial
// counted by reason cannot be mistaken for one allowed by a rule kind.
func TestAuthorizeCountsEveryDecision(t *testing.T) {
	r := newAuthorizeFixture(t)
	ctx := context.Background()

	counted := []struct {
		effect    string
		allowedBy string
		deniedBy  string
		want      float64
	}{
		{string(EffectAllow), string(GrantSourceRole), "", 1},
		{string(EffectDeny), "", string(DenyReasonNoRole), 1},
		{string(EffectDeny), "", string(DenyReasonNoPolicy), 1},
	}
	// The counter is the process's own and holds the decisions of every test
	// that ran before this one: what is pinned is what the three below add.
	before := make([]float64, len(counted))
	for i, c := range counted {
		before[i] = testutil.ToFloat64(decisionsTotal.WithLabelValues(c.effect, c.allowedBy, c.deniedBy))
	}

	// One of each outcome: a member reaching its role's object, a subject
	// holding no role at all, and that same member reaching an object no
	// policy covers. The last two are both denials and are counted apart,
	// because a missing binding and a missing permission are repaired
	// differently.
	for _, c := range []struct{ subject, object string }{
		{"u_member", "/api/things"},
		{"u_plain", "/api/things"},
		{"u_member", "/api/unreachable"},
	} {
		if _, err := r.Authorize(ctx, "default", c.subject, c.object, "GET"); err != nil {
			t.Fatal(err)
		}
	}

	for i, c := range counted {
		got := testutil.ToFloat64(decisionsTotal.WithLabelValues(c.effect, c.allowedBy, c.deniedBy)) - before[i]
		if got != c.want {
			t.Errorf("%s/%s/%s: expected %v, got %v", c.effect, c.allowedBy, c.deniedBy, c.want, got)
		}
	}

	problems, err := testutil.CollectAndLint(decisionsTotal)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) > 0 {
		t.Errorf("the counter is not named and described the way Prometheus asks: %v", problems)
	}
}
