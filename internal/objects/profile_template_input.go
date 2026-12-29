package objects

// CreateProfileTemplateInput preserves the nullable project GUID at the API boundary.
type CreateProfileTemplateInput struct {
	Name        string
	Description *string
	ProjectID   *GUID
}

type UpdateProfileTemplateInput struct {
	Name           *string
	Description    *string
	ScopeChange    *bool
	ScopeProjectID *GUID
}
