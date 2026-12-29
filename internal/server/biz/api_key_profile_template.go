package biz

import (
	"context"
	"fmt"
	"reflect"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"github.com/samber/lo"
	"go.uber.org/fx"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/apikeyprofiletemplate"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xerrors"
	"github.com/looplj/axonhub/internal/scopes"
)

type APIKeyProfileTemplateServiceParams struct {
	fx.In

	Ent *ent.Client
}

type APIKeyProfileTemplateService struct {
	*AbstractService
}

func NewAPIKeyProfileTemplateService(params APIKeyProfileTemplateServiceParams) *APIKeyProfileTemplateService {
	return &APIKeyProfileTemplateService{
		AbstractService: &AbstractService{
			db: params.Ent,
		},
	}
}

func (s *APIKeyProfileTemplateService) CreateTemplate(ctx context.Context, input ent.CreateAPIKeyProfileTemplateInput, profile *objects.APIKeyProfile) (*ent.APIKeyProfileTemplate, error) {
	client := s.entFromContext(ctx)

	if profile != nil {
		profile.TemplateID = nil
		profile.TemplateName = ""
		profile.Name = input.Name
		if err := normalizeAndValidateProfileRoutingPolicy(profile); err != nil {
			return nil, err
		}
	}

	create := client.APIKeyProfileTemplate.Create().
		SetInput(input).
		SetProfile(profile)

	template, err := create.Save(ctx)
	if err != nil {
		// Name uniqueness is enforced by the (project_id, name, deleted_at) unique
		// index; surface a friendly error instead of a raw constraint violation.
		if ent.IsConstraintError(err) {
			return nil, xerrors.DuplicateNameError("Template", input.Name)
		}

		return nil, fmt.Errorf("failed to create template: %w", err)
	}

	return template, nil
}

func (s *APIKeyProfileTemplateService) GetTemplate(ctx context.Context, id int) (*ent.APIKeyProfileTemplate, error) {
	client := s.entFromContext(ctx)

	template, err := client.APIKeyProfileTemplate.Get(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("failed to get template: %w", err)
	}

	return template, nil
}

// GetForRead loads a template by id or name for read-only access. Exactly one
// of id or name must be non-nil.
//
// The caller can resolve a template in its own project or a global template.
// A project-local name takes precedence over a matching global name.
func (s *APIKeyProfileTemplateService) GetForRead(ctx context.Context, id *int, name *string) (*ent.APIKeyProfileTemplate, error) {
	if (id == nil) == (name == nil) {
		return nil, fmt.Errorf("exactly one of template id or name must be provided")
	}

	client := s.entFromContext(ctx)
	q := client.APIKeyProfileTemplate.Query()

	switch {
	case id != nil:
		q = q.Where(apikeyprofiletemplate.IDEQ(*id))
	case name != nil:
		q = q.Where(apikeyprofiletemplate.NameEQ(*name))
		projectID, hasProject := contexts.GetProjectID(ctx)
		if key, ok := contexts.GetAPIKey(ctx); ok && key != nil {
			projectID, hasProject = key.ProjectID, true
		}
		if hasProject && projectID > 0 {
			local, err := q.Clone().Where(apikeyprofiletemplate.ProjectIDEQ(projectID)).Only(ctx)
			if err == nil || !ent.IsNotFound(err) {
				return local, err
			}
			q = q.Where(apikeyprofiletemplate.ProjectIDIsNil())
		}
	}

	template, err := q.Only(ctx)
	if err != nil {
		return nil, err
	}

	return template, nil
}

func (s *APIKeyProfileTemplateService) ListTemplates(ctx context.Context, projectID int) ([]*ent.APIKeyProfileTemplate, error) {
	client := s.entFromContext(ctx)

	q := client.APIKeyProfileTemplate.Query()
	if projectID > 0 {
		q.Where(apikeyprofiletemplate.Or(
			apikeyprofiletemplate.ProjectIDIsNil(), apikeyprofiletemplate.ProjectIDEQ(projectID),
		))
	} else {
		q.Where(apikeyprofiletemplate.ProjectIDIsNil())
	}
	templates, err := q.All(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to list templates: %w", err)
	}

	return templates, nil
}

func (s *APIKeyProfileTemplateService) UpdateTemplate(ctx context.Context, id int, input ent.UpdateAPIKeyProfileTemplateInput, profile *objects.APIKeyProfile) (*ent.APIKeyProfileTemplate, error) {
	return s.UpdateTemplateScope(ctx, id, input, profile, false, nil)
}

// lockedTemplate serializes scope conversion with template loading and
// publishing. SQLite serializes writes without row-lock syntax.
func (s *APIKeyProfileTemplateService) lockedTemplate(ctx context.Context, id int) (*ent.APIKeyProfileTemplate, error) {
	client := s.entFromContext(ctx)
	q := client.APIKeyProfileTemplate.Query().Where(apikeyprofiletemplate.IDEQ(id))
	if client.Driver().Dialect() != dialect.SQLite {
		q.Modify(func(s *sql.Selector) { s.ForUpdate() })
	}
	return q.Only(ctx)
}

func (s *APIKeyProfileTemplateService) UpdateTemplateScope(ctx context.Context, id int, input ent.UpdateAPIKeyProfileTemplateInput, profile *objects.APIKeyProfile, scopeChange bool, scopeProjectID *int) (*ent.APIKeyProfileTemplate, error) {
	var template *ent.APIKeyProfileTemplate
	err := s.RunInTransaction(ctx, func(ctx context.Context) error {
		client := s.entFromContext(ctx)
		existing, getErr := s.lockedTemplate(ctx, id)
		if getErr != nil {
			return fmt.Errorf("failed to get template: %w", getErr)
		}

		update := client.APIKeyProfileTemplate.UpdateOneID(id).
			SetInput(input)

		if scopeChange {
			target := lo.FromPtr(scopeProjectID)
			if scopeProjectID != nil && target <= 0 {
				return fmt.Errorf("A valid target project is required for a project template.")
			}
			if existing.ProjectID > 0 && target > 0 && existing.ProjectID != target {
				return fmt.Errorf("A project template cannot be moved directly to a different project.")
			}
			if !scopes.CanManageAPIKeyProfileTemplate(ctx, existing.ProjectID) ||
				!scopes.CanManageAPIKeyProfileTemplate(ctx, target) {
				return fmt.Errorf("Changing the template level requires write permission for both the current and target scopes.")
			}
			if existing.ProjectID != target {
				if target == 0 {
					update.Mutation().ClearProjectID()
				} else {
					if err := s.checkGlobalTemplateDowngrade(ctx, existing, target); err != nil {
						return err
					}
					update.Mutation().SetProjectID(target)
				}
			}
		}

		publishedProfile := profile
		if publishedProfile == nil && input.Name != nil {
			publishedProfile = existing.Profile.Clone()
		}

		if publishedProfile != nil {
			publishedProfile.TemplateID = nil
			publishedProfile.TemplateName = ""
			if err := normalizeAndValidateProfileRoutingPolicy(publishedProfile); err != nil {
				return err
			}

			if input.Name != nil {
				publishedProfile.Name = *input.Name
			} else {
				publishedProfile.Name = existing.Name
			}
			update.SetProfile(publishedProfile)
		}

		var saveErr error
		template, saveErr = update.Save(ctx)
		if saveErr != nil {
			if ent.IsConstraintError(saveErr) {
				name := existing.Name
				if input.Name != nil {
					name = *input.Name
				}
				return xerrors.DuplicateNameError("Template", name)
			}

			return fmt.Errorf("failed to update template: %w", saveErr)
		}

		if publishedProfile != nil {
			if syncErr := s.syncLinkedProfiles(ctx, existing, template, publishedProfile); syncErr != nil {
				return syncErr
			}
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return template, nil
}

func (s *APIKeyProfileTemplateService) DeleteTemplate(ctx context.Context, id int) (*ent.APIKeyProfileTemplate, error) {
	var template *ent.APIKeyProfileTemplate
	err := s.RunInTransaction(ctx, func(ctx context.Context) error {
		client := s.entFromContext(ctx)

		var getErr error
		template, getErr = s.lockedTemplate(ctx, id)
		if getErr != nil {
			return fmt.Errorf("failed to get template for deletion: %w", getErr)
		}

		getErr = client.APIKeyProfileTemplate.DeleteOneID(id).Exec(ctx)
		if getErr != nil {
			return fmt.Errorf("failed to delete template: %w", getErr)
		}

		return s.detachLinkedProfiles(ctx, template)
	})
	if err != nil {
		return nil, err
	}

	return template, nil
}

func (s *APIKeyProfileTemplateService) LoadTemplate(ctx context.Context, templateID, apiKeyID int) (*ent.APIKey, error) {
	var updatedKey *ent.APIKey
	err := s.RunInTransaction(ctx, func(ctx context.Context) error {
		client := s.entFromContext(ctx)

		template, err := s.lockedTemplate(ctx, templateID)
		if err != nil {
			return fmt.Errorf("failed to get template: %w", err)
		}

		apiKey, getErr := client.APIKey.Get(ctx, apiKeyID)
		if getErr != nil {
			return fmt.Errorf("failed to get API key: %w", getErr)
		}

		if template.ProjectID != 0 && template.ProjectID != apiKey.ProjectID {
			return fmt.Errorf("template and API key must belong to the same project")
		}

		if apiKey.Type == apikey.TypePersonal {
			user, ok := contexts.GetUser(ctx)
			if !ok {
				return fmt.Errorf("user not found in context")
			}
			if apiKey.UserID != user.ID && !user.IsOwner {
				return fmt.Errorf("personal API key can only be modified by its creator or a system owner")
			}
		}

		templateProfile := template.Profile.Clone()
		if templateProfile == nil {
			return fmt.Errorf("template has no profile")
		}
		if err := normalizeAndValidateProfileRoutingPolicy(templateProfile); err != nil {
			return err
		}

		existingProfiles := apiKey.Profiles
		if existingProfiles == nil {
			existingProfiles = &objects.APIKeyProfiles{}
		}

		profileName := templateProfile.Name
		if profileName == "" {
			profileName = template.Name
		}
		resolvedName := resolveProfileNameConflict(existingProfiles.Profiles, profileName)
		templateProfile.Name = resolvedName
		templateProfile.TemplateID = lo.ToPtr(template.ID)
		templateProfile.TemplateName = template.Name

		existingProfiles.Profiles = append(existingProfiles.Profiles, *templateProfile)

		updatedKey, err = client.APIKey.UpdateOneID(apiKeyID).
			SetProfiles(existingProfiles).
			Save(ctx)
		if err != nil {
			return fmt.Errorf("failed to update API key profiles: %w", err)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return updatedKey, nil
}

// CountLinkedProfiles returns an aggregate over the caller's visible projects.
// Site-wide API key administrators may see the complete global aggregate.
func (s *APIKeyProfileTemplateService) CountLinkedProfiles(ctx context.Context, template *ent.APIKeyProfileTemplate) (int, error) {
	client := s.entFromContext(ctx)
	q := client.APIKey.Query().Select(apikey.FieldID, apikey.FieldProfiles)
	if scopes.UserHasScope(ctx, scopes.ScopeReadAPIKeys) {
		ctx = authz.WithScopeDecision(ctx, scopes.ScopeReadAPIKeys)
	} else if template.ProjectID == 0 && scopes.UserHasScope(ctx, scopes.ScopeWriteAPIKeys) {
		ctx = authz.WithScopeDecision(ctx, scopes.ScopeWriteAPIKeys)
	}

	if template.ProjectID > 0 {
		q.Where(apikey.ProjectIDEQ(template.ProjectID))
	}
	keys, err := q.All(ctx)
	if err != nil {
		return 0, fmt.Errorf("failed to list API keys linked to template: %w", err)
	}

	count := 0
	for _, key := range keys {
		if key.Profiles == nil {
			continue
		}
		for i := range key.Profiles.Profiles {
			profile := &key.Profiles.Profiles[i]
			if (profile.TemplateID != nil && *profile.TemplateID == template.ID) ||
				(template.ProjectID > 0 && isLegacyTemplateMatch(profile, template)) {
				count++
			}
		}
	}

	return count, nil
}

// checkGlobalTemplateDowngrade is called while the global template is locked
// and the caller has both management grants. It checks every other project for
// explicit links; unrelated profiles cannot prevent conversion.
func (s *APIKeyProfileTemplateService) checkGlobalTemplateDowngrade(ctx context.Context, template *ent.APIKeyProfileTemplate, targetProjectID int) error {
	client := s.entFromContext(ctx)
	ctx = authz.WithScopeDecision(ctx, scopes.ScopeWriteAPIKeys)
	keys, err := client.APIKey.Query().
		Where(apikey.ProjectIDNEQ(targetProjectID)).
		Select(apikey.FieldID, apikey.FieldProfiles).
		All(ctx)
	if err != nil {
		return fmt.Errorf("failed to check template links: %w", err)
	}
	for _, key := range keys {
		if key.Profiles == nil {
			continue
		}
		for _, profile := range key.Profiles.Profiles {
			if profile.TemplateID != nil && *profile.TemplateID == template.ID {
				return fmt.Errorf("This global template is linked to API key profiles in other projects. Unlink those profiles before changing its level.")
			}
		}
	}
	return nil
}

// linkedKeyQuery is used only after a template mutation has passed its own
// scope privacy rule. A global template reaches all projects, while
// a project template remains isolated regardless of the caller's wider grants.
func (s *APIKeyProfileTemplateService) linkedKeyQuery(ctx context.Context, template *ent.APIKeyProfileTemplate) *ent.APIKeySelect {
	q := s.entFromContext(ctx).APIKey.Query().Select(apikey.FieldID, apikey.FieldProfiles)
	if template.ProjectID > 0 {
		q.Where(apikey.ProjectIDEQ(template.ProjectID))
	}
	return q
}

func (s *APIKeyProfileTemplateService) syncLinkedProfiles(ctx context.Context, previousTemplate, template *ent.APIKeyProfileTemplate, publishedProfile *objects.APIKeyProfile) error {
	client := s.entFromContext(ctx)
	// The authorized publish updates only profiles linked to this template. The
	// access decision permits internal propagation to linked keys across projects.
	ctx = authz.WithScopeDecision(ctx, scopes.ScopeWriteAPIKeys)
	keys, err := s.linkedKeyQuery(ctx, template).All(ctx)
	if err != nil {
		return fmt.Errorf("failed to list API keys linked to template: %w", err)
	}

	for _, key := range keys {
		if key.Profiles == nil {
			continue
		}

		changed := false
		for i := range key.Profiles.Profiles {
			current := &key.Profiles.Profiles[i]
			isLinked := current.TemplateID != nil && *current.TemplateID == template.ID
			sameProject := template.ProjectID > 0 && template.ProjectID == previousTemplate.ProjectID
			if !isLinked && !(sameProject && isLegacyTemplateMatch(current, previousTemplate)) {
				continue
			}

			// The API key profile name is an alias local to that key. Preserve it
			// during publishing so renamed templates and conflict suffixes never
			// invalidate activeProfile or collide with neighboring profiles.
			profileName := current.Name
			next := publishedProfile.Clone()
			next.Name = profileName
			next.TemplateID = lo.ToPtr(template.ID)
			next.TemplateName = template.Name
			key.Profiles.Profiles[i] = *next
			changed = true
		}

		if changed {
			if _, err := client.APIKey.UpdateOneID(key.ID).SetProfiles(key.Profiles).Save(ctx); err != nil {
				return fmt.Errorf("failed to publish template to API key %d: %w", key.ID, err)
			}
		}
	}

	return nil
}

// isLegacyTemplateMatch recognizes profiles created before explicit template
// linkage existed. Only an unchanged profile with the template's original name
// is adopted, so previously customized profiles remain independent.
func isLegacyTemplateMatch(profile *objects.APIKeyProfile, template *ent.APIKeyProfileTemplate) bool {
	if profile == nil || profile.TemplateID != nil || template == nil || template.Profile == nil {
		return false
	}
	if profile.Name != template.Name && profile.Name != template.Profile.Name {
		return false
	}

	left := normalizeProfileForComparison(profile)
	right := normalizeProfileForComparison(template.Profile)
	left.Name = ""
	right.Name = ""
	left.TemplateID = nil
	right.TemplateID = nil
	left.TemplateName = ""
	right.TemplateName = ""

	return reflect.DeepEqual(left, right)
}

func (s *APIKeyProfileTemplateService) detachLinkedProfiles(ctx context.Context, template *ent.APIKeyProfileTemplate) error {
	client := s.entFromContext(ctx)
	ctx = authz.WithScopeDecision(ctx, scopes.ScopeWriteAPIKeys)
	keys, err := s.linkedKeyQuery(ctx, template).All(ctx)
	if err != nil {
		return fmt.Errorf("failed to list API keys linked to template: %w", err)
	}

	for _, key := range keys {
		if key.Profiles == nil {
			continue
		}

		changed := false
		for i := range key.Profiles.Profiles {
			profile := &key.Profiles.Profiles[i]
			if profile.TemplateID != nil && *profile.TemplateID == template.ID {
				profile.TemplateID = nil
				profile.TemplateName = ""
				changed = true
			}
		}

		if changed {
			if _, err := client.APIKey.UpdateOneID(key.ID).SetProfiles(key.Profiles).Save(ctx); err != nil {
				return fmt.Errorf("failed to detach template from API key %d: %w", key.ID, err)
			}
		}
	}

	return nil
}

func resolveProfileNameConflict(existingProfiles []objects.APIKeyProfile, newName string) string {
	nameSet := make(map[string]bool, len(existingProfiles))
	for _, p := range existingProfiles {
		nameSet[p.Name] = true
	}

	if !nameSet[newName] {
		return newName
	}

	for i := 1; ; i++ {
		candidate := fmt.Sprintf("%s (%d)", newName, i)
		if !nameSet[candidate] {
			return candidate
		}
	}
}
