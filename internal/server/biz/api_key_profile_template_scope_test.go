package biz

import (
	"context"
	"fmt"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/apikeyprofiletemplate"
	"github.com/looplj/axonhub/internal/ent/project"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/scopes"
)

func TestAPIKeyProfileTemplateScopeAndPropagation(t *testing.T) {
	svc, db := setupTestTemplateService(t)
	defer db.Close()
	base := ent.NewContext(context.Background(), db)
	setup := authz.WithTestBypass(base)
	p1, err := db.Project.Create().SetName("scope-one").SetDescription("one").SetStatus(project.StatusActive).Save(setup)
	require.NoError(t, err)
	p2, err := db.Project.Create().SetName("scope-two").SetDescription("two").SetStatus(project.StatusActive).Save(setup)
	require.NoError(t, err)

	makeUser := func(name string, systemScopes []string, projectID int, owner bool, projectScopes []string) *ent.User {
		u, err := db.User.Create().SetEmail(name + "@example.com").SetPassword("password").
			SetStatus(user.StatusActivated).SetScopes(systemScopes).Save(setup)
		require.NoError(t, err)
		if projectID != 0 {
			_, err := db.UserProject.Create().SetUserID(u.ID).SetProjectID(projectID).
				SetIsOwner(owner).SetScopes(projectScopes).Save(setup)
			require.NoError(t, err)
		}
		u, err = db.User.Query().Where(user.IDEQ(u.ID)).WithProjectUsers().Only(setup)
		require.NoError(t, err)
		return u
	}
	read := string(scopes.ScopeReadAPIKeys)
	write := string(scopes.ScopeWriteAPIKeys)
	systemWriter := makeUser("system-writer", []string{read, write}, 0, false, nil)
	owner1 := makeUser("owner-one", nil, p1.ID, true, nil)
	owner2 := makeUser("owner-two", nil, p2.ID, true, nil)
	member := makeUser("member-one", nil, p1.ID, false, []string{read, write})

	userCtx := func(u *ent.User, projectID int) context.Context {
		ctx := authz.NewUserContext(contexts.WithUser(base, u), u.ID)
		if projectID > 0 {
			ctx = contexts.WithProjectID(ctx, projectID)
		}
		return ctx
	}
	sys := userCtx(systemWriter, 0)
	one := userCtx(owner1, p1.ID)
	two := userCtx(owner2, p2.ID)
	ordinary := userCtx(member, p1.ID)
	profile := func(model string) *objects.APIKeyProfile {
		return &objects.APIKeyProfile{Name: "Shared", ModelMappings: []objects.ModelMapping{{From: "llm", To: model}}}
	}
	create := func(ctx context.Context, name string, projectID *int) (*ent.APIKeyProfileTemplate, error) {
		return svc.CreateTemplate(ctx, ent.CreateAPIKeyProfileTemplateInput{Name: name, ProjectID: projectID}, profile("old"))
	}

	global, err := create(sys, "Shared", nil)
	require.NoError(t, err)
	require.Zero(t, global.ProjectID)
	_, err = create(sys, "Shared", nil)
	require.Error(t, err, "global names must be unique")

	local, err := create(one, "Shared", &p1.ID)
	require.NoError(t, err)
	require.Equal(t, p1.ID, local.ProjectID)
	foreign, err := create(two, "Foreign", &p2.ID)
	require.NoError(t, err)
	_, err = create(one, "invalid-global", nil)
	require.Error(t, err)
	_, err = create(one, "invalid-zero", lo.ToPtr(0))
	require.Error(t, err)
	_, err = create(one, "invalid-project", &p2.ID)
	require.Error(t, err)
	_, err = create(ordinary, "invalid-member", &p1.ID)
	require.Error(t, err)
	_, err = create(userCtx(systemWriter, p2.ID), "invalid-nonowner", &p2.ID)
	require.Error(t, err)

	visible, err := db.APIKeyProfileTemplate.Query().IDs(one)
	require.NoError(t, err)
	require.ElementsMatch(t, []int{global.ID, local.ID}, visible)
	visible, err = db.APIKeyProfileTemplate.Query().IDs(sys)
	require.NoError(t, err)
	require.ElementsMatch(t, []int{global.ID, local.ID, foreign.ID}, visible)
	_, err = svc.UpdateTemplate(one, global.ID, ent.UpdateAPIKeyProfileTemplateInput{}, profile("forbidden"))
	require.Error(t, err)
	_, err = svc.UpdateTemplate(two, local.ID, ent.UpdateAPIKeyProfileTemplateInput{}, profile("forbidden"))
	require.Error(t, err)
	_, err = svc.UpdateTemplate(ordinary, local.ID, ent.UpdateAPIKeyProfileTemplateInput{}, profile("forbidden"))
	require.Error(t, err)
	_, err = svc.DeleteTemplate(one, global.ID)
	require.Error(t, err)
	_, err = svc.DeleteTemplate(sys, local.ID)
	require.Error(t, err)

	makeKey := func(p int, name string, pr *objects.APIKeyProfile) *ent.APIKey {
		key, err := db.APIKey.Create().SetName(name).SetKey(fmt.Sprintf("ah-%s-%d", name, p)).
			SetProjectID(p).SetType(apikey.TypeUser).
			SetProfiles(&objects.APIKeyProfiles{Profiles: []objects.APIKeyProfile{*pr}}).
			Save(setup)
		require.NoError(t, err)
		return key
	}
	key1 := makeKey(p1.ID, "one-key", &objects.APIKeyProfile{Name: "Original"})
	key2 := makeKey(p2.ID, "two-key", &objects.APIKeyProfile{Name: "Original"})
	// Identical but unlinked profiles must never be adopted by a global template.
	unlinked := makeKey(p2.ID, "unlinked", profile("old"))
	_, err = svc.LoadTemplate(one, global.ID, key1.ID)
	require.NoError(t, err)
	_, err = svc.LoadTemplate(two, global.ID, key2.ID)
	require.NoError(t, err)
	_, err = svc.LoadTemplate(two, local.ID, key2.ID)
	require.Error(t, err)
	_, err = svc.LoadTemplate(one, local.ID, key1.ID)
	require.NoError(t, err)

	// Name lookup resolves the project-local override, then falls back to global.
	oneKeyCtx := contexts.WithAPIKey(base, &ent.APIKey{ID: key1.ID, ProjectID: p1.ID, Scopes: []string{read}})
	twoKeyCtx := contexts.WithAPIKey(base, &ent.APIKey{ID: key2.ID, ProjectID: p2.ID, Scopes: []string{read}})
	lookup, err := svc.GetForRead(oneKeyCtx, nil, lo.ToPtr("Shared"))
	require.NoError(t, err)
	require.Equal(t, local.ID, lookup.ID)
	lookup, err = svc.GetForRead(twoKeyCtx, nil, lo.ToPtr("Shared"))
	require.NoError(t, err)
	require.Equal(t, global.ID, lookup.ID)
	_, err = svc.GetForRead(oneKeyCtx, &foreign.ID, nil)
	require.Error(t, err)

	count, err := svc.CountLinkedProfiles(sys, global)
	require.NoError(t, err)
	require.Equal(t, 2, count)
	count, err = svc.CountLinkedProfiles(one, global)
	require.NoError(t, err)
	require.Equal(t, 1, count)

	_, err = svc.UpdateTemplate(sys, global.ID, ent.UpdateAPIKeyProfileTemplateInput{}, profile("global-new"))
	require.NoError(t, err)
	_, err = svc.UpdateTemplate(one, local.ID, ent.UpdateAPIKeyProfileTemplateInput{}, profile("local-new"))
	require.NoError(t, err)
	got1, err := db.APIKey.Get(setup, key1.ID)
	require.NoError(t, err)
	require.Equal(t, "global-new", got1.Profiles.Profiles[1].ModelMappings[0].To)
	require.Equal(t, "local-new", got1.Profiles.Profiles[2].ModelMappings[0].To)
	got2, err := db.APIKey.Get(setup, key2.ID)
	require.NoError(t, err)
	require.Equal(t, "global-new", got2.Profiles.Profiles[1].ModelMappings[0].To)
	gotUnlinked, err := db.APIKey.Get(setup, unlinked.ID)
	require.NoError(t, err)
	require.Equal(t, "old", gotUnlinked.Profiles.Profiles[0].ModelMappings[0].To)
	require.Nil(t, gotUnlinked.Profiles.Profiles[0].TemplateID)

	_, err = svc.DeleteTemplate(sys, global.ID)
	require.NoError(t, err)
	for _, id := range []int{key1.ID, key2.ID} {
		key, err := db.APIKey.Get(setup, id)
		require.NoError(t, err)
		require.Nil(t, key.Profiles.Profiles[1].TemplateID)
		require.Equal(t, "global-new", key.Profiles.Profiles[1].ModelMappings[0].To)
	}
	require.True(t, db.APIKeyProfileTemplate.Query().Where(apikeyprofiletemplate.IDEQ(local.ID)).ExistX(setup))

	t.Run("convert scope with both grants and preserve explicit links", func(t *testing.T) {
		dual := makeUser("dual-scope", []string{read, write}, p1.ID, true, nil)
		both := userCtx(dual, p1.ID)
		conversion, err := create(one, "Conversion", &p1.ID)
		require.NoError(t, err)
		conflict, err := create(sys, "Conversion", nil)
		require.NoError(t, err)
		linked := makeKey(p1.ID, "conversion-linked", &objects.APIKeyProfile{Name: "Original"})
		legacy := profile("old")
		legacy.Name = "Conversion"
		localLegacy := makeKey(p1.ID, "conversion-local-legacy", legacy)
		foreignLegacy := makeKey(p2.ID, "conversion-foreign-legacy", legacy)
		_, err = svc.LoadTemplate(one, conversion.ID, linked.ID)
		require.NoError(t, err)

		_, err = svc.UpdateTemplateScope(one, conversion.ID, ent.UpdateAPIKeyProfileTemplateInput{}, nil, true, nil)
		require.ErrorContains(t, err, "write permission for both")
		_, err = svc.UpdateTemplateScope(userCtx(systemWriter, p1.ID), conversion.ID, ent.UpdateAPIKeyProfileTemplateInput{}, nil, true, nil)
		require.ErrorContains(t, err, "write permission for both")
		_, err = svc.UpdateTemplateScope(userCtx(dual, p2.ID), conversion.ID, ent.UpdateAPIKeyProfileTemplateInput{}, nil, true, nil)
		require.Error(t, err)
		_, err = svc.UpdateTemplateScope(both, conversion.ID, ent.UpdateAPIKeyProfileTemplateInput{}, nil, true, &p2.ID)
		require.ErrorContains(t, err, "cannot be moved directly")
		raw := db.APIKeyProfileTemplate.UpdateOneID(conversion.ID)
		raw.Mutation().ClearProjectID()
		_, err = raw.Save(one)
		require.Error(t, err)

		_, err = svc.UpdateTemplateScope(both, conversion.ID, ent.UpdateAPIKeyProfileTemplateInput{}, profile("promoted"), true, nil)
		require.Error(t, err, "duplicate destination name forbids conversion")
		current, err := db.APIKeyProfileTemplate.Get(setup, conversion.ID)
		require.NoError(t, err)
		require.Equal(t, p1.ID, current.ProjectID)
		require.Equal(t, "old", current.Profile.ModelMappings[0].To)

		_, err = svc.DeleteTemplate(sys, conflict.ID)
		require.NoError(t, err)
		promoted, err := svc.UpdateTemplateScope(both, conversion.ID, ent.UpdateAPIKeyProfileTemplateInput{}, profile("promoted"), true, nil)
		require.NoError(t, err)
		require.Zero(t, promoted.ProjectID)
		require.True(t, db.APIKeyProfileTemplate.Query().Where(apikeyprofiletemplate.IDEQ(conversion.ID), apikeyprofiletemplate.ProjectIDIsNil()).ExistX(setup))

		got, err := db.APIKey.Get(setup, linked.ID)
		require.NoError(t, err)
		require.Equal(t, "promoted", got.Profiles.Profiles[1].ModelMappings[0].To)
		for _, key := range []*ent.APIKey{localLegacy, foreignLegacy} {
			got, err := db.APIKey.Get(setup, key.ID)
			require.NoError(t, err)
			require.Equal(t, "old", got.Profiles.Profiles[0].ModelMappings[0].To)
			require.Nil(t, got.Profiles.Profiles[0].TemplateID)
		}

		raw = db.APIKeyProfileTemplate.UpdateOneID(conversion.ID)
		raw.Mutation().SetProjectID(p2.ID)
		_, err = raw.Save(both)
		require.Error(t, err)

		_, err = svc.LoadTemplate(two, conversion.ID, key2.ID)
		require.NoError(t, err)
		_, err = svc.UpdateTemplateScope(both, conversion.ID, ent.UpdateAPIKeyProfileTemplateInput{}, profile("downgraded"), true, &p1.ID)
		require.ErrorContains(t, err, "linked to API key profiles in other projects")
		current, err = db.APIKeyProfileTemplate.Get(setup, conversion.ID)
		require.NoError(t, err)
		require.Zero(t, current.ProjectID)
		require.Equal(t, "promoted", current.Profile.ModelMappings[0].To)
		crossKey, err := db.APIKey.Get(setup, key2.ID)
		require.NoError(t, err)
		last := &crossKey.Profiles.Profiles[len(crossKey.Profiles.Profiles)-1]
		require.Equal(t, conversion.ID, *last.TemplateID)
		require.Equal(t, "promoted", last.ModelMappings[0].To)
		last.TemplateID = nil
		last.TemplateName = ""
		_, err = db.APIKey.UpdateOneID(crossKey.ID).SetProfiles(crossKey.Profiles).Save(setup)
		require.NoError(t, err)

		localConflict, err := create(one, "Conversion", &p1.ID)
		require.NoError(t, err)
		_, err = svc.UpdateTemplateScope(both, conversion.ID, ent.UpdateAPIKeyProfileTemplateInput{}, profile("downgraded"), true, &p1.ID)
		require.Error(t, err)
		_, err = svc.DeleteTemplate(one, localConflict.ID)
		require.NoError(t, err)
		downgraded, err := svc.UpdateTemplateScope(both, conversion.ID, ent.UpdateAPIKeyProfileTemplateInput{}, profile("downgraded"), true, &p1.ID)
		require.NoError(t, err)
		require.Equal(t, p1.ID, downgraded.ProjectID)
		got, err = db.APIKey.Get(setup, linked.ID)
		require.NoError(t, err)
		require.Equal(t, "downgraded", got.Profiles.Profiles[1].ModelMappings[0].To)
		got, err = db.APIKey.Get(setup, crossKey.ID)
		require.NoError(t, err)
		require.Nil(t, got.Profiles.Profiles[len(got.Profiles.Profiles)-1].TemplateID)
		require.Equal(t, "promoted", got.Profiles.Profiles[len(got.Profiles.Profiles)-1].ModelMappings[0].To)
		_, err = svc.GetTemplate(two, conversion.ID)
		require.Error(t, err)
	})
}
