package scopes

import (
	"context"

	"entgo.io/ent/dialect/sql"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/privacy"
)

func canManageProjectTemplate(ctx context.Context, user *ent.User, projectID int) bool {
	return projectID > 0 && userIsProjectOwner(user, projectID) &&
		EffectiveProjectScope(ctx, user, projectID, ScopeWriteAPIKeys)
}

// CanManageAPIKeyProfileTemplate checks write access to a concrete template
// scope. Project mutations also require the matching current project.
func CanManageAPIKeyProfileTemplate(ctx context.Context, scopeProjectID int) bool {
	user, err := getUserFromContext(ctx)
	if err != nil {
		return false
	}
	if scopeProjectID == 0 {
		return EffectiveSystemScope(ctx, user, ScopeWriteAPIKeys)
	}
	projectID, ok := contexts.GetProjectID(ctx)
	return ok && projectID == scopeProjectID && canManageProjectTemplate(ctx, user, projectID)
}

// APIKeyProfileTemplateReadRule exposes global templates and the caller's
// project templates together. Other project-owned entities retain their policies.
func APIKeyProfileTemplateReadRule() privacy.QueryRule {
	return privacy.APIKeyProfileTemplateQueryRuleFunc(func(ctx context.Context, q *ent.APIKeyProfileTemplateQuery) error {
		projectID, hasProject := contexts.GetProjectID(ctx)
		if user, err := getUserFromContext(ctx); err == nil {
			systemRead := EffectiveSystemScope(ctx, user, ScopeReadAPIKeys)
			systemWrite := EffectiveSystemScope(ctx, user, ScopeWriteAPIKeys)
			if !hasProject || projectID <= 0 {
				if systemRead {
					return privacy.Allow
				}
				if systemWrite {
					q.Where(func(s *sql.Selector) { s.Where(sql.IsNull(s.C("project_id"))) })
					return privacy.Allow
				}
				return privacy.Denyf("template access requires a project or system scope")
			}
			if systemRead || EffectiveProjectScope(ctx, user, projectID, ScopeReadAPIKeys) ||
				canManageProjectTemplate(ctx, user, projectID) {
				q.Where(func(s *sql.Selector) {
					s.Where(sql.Or(sql.IsNull(s.C("project_id")), sql.EQ(s.C("project_id"), projectID)))
				})
				return privacy.Allow
			}
			if systemWrite {
				q.Where(func(s *sql.Selector) { s.Where(sql.IsNull(s.C("project_id"))) })
				return privacy.Allow
			}
			return privacy.Denyf("template access requires API key read scope")
		}
		key, err := getAPIKeyFromContext(ctx)
		if err != nil {
			return privacy.Denyf("template access requires an authenticated principal")
		}
		if key.ProjectID <= 0 || !hasScope(key.Scopes, string(ScopeReadAPIKeys)) {
			return privacy.Denyf("template access requires API key read scope and project")
		}
		q.Where(func(s *sql.Selector) {
			s.Where(sql.Or(sql.IsNull(s.C("project_id")), sql.EQ(s.C("project_id"), key.ProjectID)))
		})
		return privacy.Allow
	})
}

// APIKeyProfileTemplateWriteRule authorizes the stored template scope and any new scope,
// not the project header alone. Project writers cannot change global templates.
func APIKeyProfileTemplateWriteRule() privacy.MutationRule {
	return privacy.APIKeyProfileTemplateMutationRuleFunc(func(ctx context.Context, m *ent.APIKeyProfileTemplateMutation) error {
		user, err := getUserFromContext(ctx)
		if err != nil {
			return privacy.Denyf("template management requires a user principal")
		}
		projectID, hasProject := contexts.GetProjectID(ctx)
		global := EffectiveSystemScope(ctx, user, ScopeWriteAPIKeys)
		project := hasProject && canManageProjectTemplate(ctx, user, projectID)

		if m.Op().Is(ent.OpCreate) {
			target, exists := m.ProjectID()
			if !exists && global {
				return privacy.Allow
			}
			if exists && target > 0 && project && target == projectID {
				return privacy.Allow
			}
			return privacy.Denyf("template scope does not match the caller's management rights")
		}
		target, changingProject := m.ProjectID()
		clearingProject := m.FieldCleared("project_id")
		if changingProject || clearingProject {
			if !m.Op().Is(ent.OpUpdateOne) || !global || !project || (changingProject && clearingProject) {
				return privacy.Denyf("template level conversion requires both scope permissions")
			}
			if changingProject {
				if target != projectID || target <= 0 {
					return privacy.Denyf("template level conversion requires the current target project")
				}
				m.WhereP(func(s *sql.Selector) { s.Where(sql.IsNull(s.C("project_id"))) })
			} else {
				m.WhereP(func(s *sql.Selector) { s.Where(sql.EQ(s.C("project_id"), projectID)) })
			}
			return privacy.Allow
		}
		if !global && !project {
			return privacy.Denyf("template scope does not match the caller's management rights")
		}

		switch m.Op() {
		case ent.OpUpdate, ent.OpUpdateOne, ent.OpDelete, ent.OpDeleteOne:
			m.WhereP(func(s *sql.Selector) {
				switch {
				case global && project:
					s.Where(sql.Or(sql.IsNull(s.C("project_id")), sql.EQ(s.C("project_id"), projectID)))
				case global:
					s.Where(sql.IsNull(s.C("project_id")))
				default:
					s.Where(sql.EQ(s.C("project_id"), projectID))
				}
			})
			return privacy.Allow
		default:
			return privacy.Denyf("unsupported template mutation: %s", m.Op())
		}
	})
}
