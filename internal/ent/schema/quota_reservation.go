package schema

import (
	"entgo.io/contrib/entgql"
	"entgo.io/ent"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// QuotaReservation holds the estimated cost of an in-flight request against the
// cost quotas it is charged to (the API key profile and the project). It exists
// so asynchronous charges (video generation) and concurrent requests cannot
// overshoot a quota before usage is recorded.
type QuotaReservation struct {
	ent.Schema
}

func (QuotaReservation) Mixin() []ent.Mixin {
	return []ent.Mixin{
		TimeMixin{},
	}
}

func (QuotaReservation) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("api_key_id", "expires_at").
			StorageKey("quota_reservations_by_api_key_id_expires_at"),
		index.Fields("project_id", "expires_at").
			StorageKey("quota_reservations_by_project_id_expires_at"),
		index.Fields("request_id").
			StorageKey("quota_reservations_by_request_id").
			Unique(),
	}
}

func (QuotaReservation) Fields() []ent.Field {
	return []ent.Field{
		field.Int("api_key_id").Immutable(),
		field.Int("project_id").
			Optional().
			Nillable().
			Immutable().
			Comment("The project whose quota also holds the reservation, when the project has a cost quota"),
		field.Int("request_id").
			Immutable().
			Comment("The request that holds the reservation"),
		field.Float("cost").Comment("Estimated cost held against every quota the request is charged to"),
		field.Time("expires_at").Comment("The reservation stops counting after this time"),
		field.String("model_id").Default(""),
		field.String("reference_id").Default(""),
	}
}

func (QuotaReservation) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entgql.Skip(entgql.SkipAll),
	}
}

func (QuotaReservation) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("request", Request.Type).
			Ref("quota_reservations").
			Field("request_id").
			Unique().
			Required().
			Immutable(),
	}
}
