// Package authz defines Orbit's role-based access control policy as pure
// functions so it can be unit-tested without a database or HTTP server.
//
// Roles are assigned per organization (owner > admin > developer > viewer).
// Every organization-scoped handler must resolve the caller's membership and
// require a permission; there are no global admin shortcuts.
package authz

import (
	"fmt"

	"github.com/orbit-platform/orbit/internal/platform/apperr"
)

type Role string

const (
	RoleOwner     Role = "owner"
	RoleAdmin     Role = "admin"
	RoleDeveloper Role = "developer"
	RoleViewer    Role = "viewer"
)

// Valid reports whether r is a known role.
func (r Role) Valid() bool {
	switch r {
	case RoleOwner, RoleAdmin, RoleDeveloper, RoleViewer:
		return true
	}
	return false
}

// Rank orders roles for "at least this role" checks.
func (r Role) Rank() int {
	switch r {
	case RoleOwner:
		return 4
	case RoleAdmin:
		return 3
	case RoleDeveloper:
		return 2
	case RoleViewer:
		return 1
	}
	return 0
}

// Action is a permission checked by handlers and services.
type Action string

const (
	OrgRead            Action = "org:read"
	OrgUpdate          Action = "org:update"
	OrgDelete          Action = "org:delete"
	MembersRead        Action = "members:read"
	MembersInvite      Action = "members:invite"
	MembersUpdate      Action = "members:update"
	MembersRemove      Action = "members:remove"
	ProjectsRead       Action = "projects:read"
	ProjectsCreate     Action = "projects:create"
	ProjectsUpdate     Action = "projects:update"
	ProjectsDelete     Action = "projects:delete"
	ApplicationsRead   Action = "applications:read"
	ApplicationsManage Action = "applications:manage"
	RepositoriesManage Action = "repositories:manage"
	DeploymentsRead    Action = "deployments:read"
	DeploymentsCreate  Action = "deployments:create"
	DeploymentsCancel  Action = "deployments:cancel"
	EnvironmentRead    Action = "environment:read"
	EnvironmentWrite   Action = "environment:write"
	RuntimeOperate     Action = "runtime:operate"
	AuditRead          Action = "audit:read"
	OperationsRead     Action = "operations:read"
)

// permissions maps each action to the minimum role allowed. Development and
// operations write actions deliberately exclude viewers; destructive org
// actions are owner-only. Team (member) management by admins cannot modify
// owners, enforced in the organizations service in addition to this matrix.
var minimumRole = map[Action]Role{
	OrgRead:            RoleViewer,
	OrgUpdate:          RoleAdmin,
	OrgDelete:          RoleOwner,
	MembersRead:        RoleViewer,
	MembersInvite:      RoleAdmin,
	MembersUpdate:      RoleAdmin,
	MembersRemove:      RoleAdmin,
	ProjectsRead:       RoleViewer,
	ProjectsCreate:     RoleAdmin,
	ProjectsUpdate:     RoleAdmin,
	ProjectsDelete:     RoleAdmin,
	ApplicationsRead:   RoleViewer,
	ApplicationsManage: RoleDeveloper,
	RepositoriesManage: RoleAdmin,
	DeploymentsRead:    RoleViewer,
	DeploymentsCreate:  RoleDeveloper,
	DeploymentsCancel:  RoleDeveloper,
	EnvironmentRead:    RoleViewer,
	EnvironmentWrite:   RoleDeveloper,
	RuntimeOperate:     RoleDeveloper,
	AuditRead:          RoleAdmin,
	OperationsRead:     RoleAdmin,
}

// Allowed reports whether role may perform action.
func Allowed(role Role, action Action) bool {
	minRole, ok := minimumRole[action]
	if !ok || !role.Valid() {
		return false
	}
	return role.Rank() >= minRole.Rank()
}

// Require returns nil if role may perform action, otherwise a FORBIDDEN
// application error naming the action (never leaking resource existence).
func Require(role Role, action Action) error {
	if Allowed(role, action) {
		return nil
	}
	return apperr.Forbidden(fmt.Sprintf("role %q is not permitted to perform %s", role, action))
}
