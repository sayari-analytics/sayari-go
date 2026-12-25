package clienttest

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	sayari "github.com/sayari-analytics/sayari-go/generated/go"
	"github.com/sayari-analytics/sayari-go/generated/go/client"
	"github.com/sayari-analytics/sayari-go/generated/go/core"
	"github.com/sayari-analytics/sayari-go/generated/go/option"
)

type endpoint struct {
	name       string
	method     string
	path       string
	errorCodes []int
	okBody     string
	call       func(ctx context.Context, c *client.Client) (interface{}, error)
}

func (e endpoint) successBody() string {
	if e.okBody == "" {
		return `{}`
	}
	return e.okBody
}

func codes(c ...int) []int { return c }

var endpoints = []endpoint{
	{name: "Attributes.PostAttribute", method: http.MethodPost, path: "/v1/attribute", errorCodes: codes(400, 401, 405, 429, 500, 502, 520), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Attributes.PostAttribute(ctx, &sayari.AddAttribute{})
	}},
	{name: "Attributes.PatchAttribute", method: http.MethodPatch, path: "/v1/attribute/attributeId-1", errorCodes: codes(400, 401, 404, 405, 429, 500, 502, 520), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Attributes.PatchAttribute(ctx, "attributeId-1", &sayari.UpdateAttribute{})
	}},
	{name: "Attributes.DeleteAttribute", method: http.MethodDelete, path: "/v1/attribute/attributeId-1", errorCodes: codes(400, 401, 404, 405, 429, 500, 502, 520), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Attributes.DeleteAttribute(ctx, "attributeId-1")
	}},
	{name: "Auth.GetToken", method: http.MethodPost, path: "/oauth/token", errorCodes: codes(400, 401, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Auth.GetToken(ctx, &sayari.GetToken{})
	}},
	{name: "Entity.GetEntity", method: http.MethodGet, path: "/v1/entity/id-1", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Entity.GetEntity(ctx, "id-1", &sayari.GetEntity{})
	}},
	{name: "Entity.EntitySummary", method: http.MethodGet, path: "/v1/entity_summary/id-1", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Entity.EntitySummary(ctx, "id-1")
	}},
	{name: "Info.GetUsage", method: http.MethodGet, path: "/v1/usage", errorCodes: codes(400, 401, 404, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Info.GetUsage(ctx, &sayari.GetUsage{})
	}},
	{name: "Info.GetHistory", method: http.MethodGet, path: "/v1/history", errorCodes: codes(400, 401, 404, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Info.GetHistory(ctx, &sayari.GetHistory{})
	}},
	{name: "Metadata.Metadata", method: http.MethodGet, path: "/metadata", errorCodes: codes(400, 401, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) { return c.Metadata.Metadata(ctx) }},
	{name: "NegativeNews.NegativeNews", okBody: `[]`, method: http.MethodGet, path: "/v1/negative_news", errorCodes: codes(400, 401, 404, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.NegativeNews.NegativeNews(ctx, &sayari.NegativeNews{})
	}},
	{name: "Notifications.ProjectNotifications", method: http.MethodGet, path: "/v1/notifications/projects/id-1", errorCodes: codes(400, 401, 404, 405, 429, 500, 502, 520), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Notifications.ProjectNotifications(ctx, "id-1", &sayari.ProjectNotifications{})
	}},
	{name: "Notifications.ResourceNotifications", method: http.MethodGet, path: "/v1/notifications/resources/id-1", errorCodes: codes(400, 401, 404, 405, 429, 500, 502, 520), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Notifications.ResourceNotifications(ctx, "id-1", &sayari.ResourceNotifications{})
	}},
	{name: "Notifications.DeleteProjectNotifications", method: http.MethodDelete, path: "/v1/notifications/projects/projectId-1", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return nil, c.Notifications.DeleteProjectNotifications(ctx, "projectId-1")
	}},
	{name: "Notifications.DeleteEntityNotifications", method: http.MethodDelete, path: "/v1/notifications/entity/entityId-1", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return nil, c.Notifications.DeleteEntityNotifications(ctx, "entityId-1")
	}},
	{name: "Notifications.DeleteResourceNotifications", method: http.MethodDelete, path: "/v1/notifications/resources/resourceId-1", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return nil, c.Notifications.DeleteResourceNotifications(ctx, "resourceId-1")
	}},
	{name: "Ontology.GetOntology", method: http.MethodGet, path: "/v1/ontology", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) { return c.Ontology.GetOntology(ctx) }},
	{name: "Ontology.GetAttributes", method: http.MethodGet, path: "/v1/ontology/attributes", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Ontology.GetAttributes(ctx, &sayari.GetOntologyAttributesRequest{})
	}},
	{name: "Ontology.GetCountries", method: http.MethodGet, path: "/v1/ontology/countries", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Ontology.GetCountries(ctx, &sayari.GetOntologyCountriesRequest{})
	}},
	{name: "Ontology.GetCurrencies", method: http.MethodGet, path: "/v1/ontology/currencies", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Ontology.GetCurrencies(ctx, &sayari.GetOntologyCurrenciesRequest{})
	}},
	{name: "Ontology.GetEntityTypes", method: http.MethodGet, path: "/v1/ontology/entity_types", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Ontology.GetEntityTypes(ctx, &sayari.GetOntologyEntityTypesRequest{})
	}},
	{name: "Ontology.GetEnums", method: http.MethodGet, path: "/v1/ontology/enums", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Ontology.GetEnums(ctx, &sayari.GetOntologyEnumsRequest{})
	}},
	{name: "Ontology.GetHsCodes", method: http.MethodGet, path: "/v1/hs_codes", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Ontology.GetHsCodes(ctx, &sayari.GetOntologyHsCodesRequest{})
	}},
	{name: "Ontology.GetIdentifiers", method: http.MethodGet, path: "/v1/ontology/identifiers", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Ontology.GetIdentifiers(ctx, &sayari.GetOntologyIdentifiersRequest{})
	}},
	{name: "Ontology.GetLanguages", method: http.MethodGet, path: "/v1/ontology/languages", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Ontology.GetLanguages(ctx, &sayari.GetOntologyLanguagesRequest{})
	}},
	{name: "Ontology.GetRegions", method: http.MethodGet, path: "/v1/ontology/regions", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Ontology.GetRegions(ctx, &sayari.GetOntologyRegionsRequest{})
	}},
	{name: "Ontology.GetRelationships", method: http.MethodGet, path: "/v1/ontology/relationships", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Ontology.GetRelationships(ctx, &sayari.GetOntologyRelationshipsRequest{})
	}},
	{name: "Ontology.GetRiskFactors", method: http.MethodGet, path: "/v1/ontology/risk_factors", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Ontology.GetRiskFactors(ctx, &sayari.GetOntologyRiskFactorsRequest{})
	}},
	{name: "Ontology.GetSources", method: http.MethodGet, path: "/v1/ontology/sources", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Ontology.GetSources(ctx, &sayari.GetOntologySourcesRequest{})
	}},
	{name: "Ontology.GetSourceTypes", method: http.MethodGet, path: "/v1/ontology/source_types", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Ontology.GetSourceTypes(ctx, &sayari.GetOntologySourceTypesRequest{})
	}},
	{name: "Project.CreateProject", method: http.MethodPost, path: "/v1/projects", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Project.CreateProject(ctx, &sayari.CreateProjectRequest{})
	}},
	{name: "Project.GetProjects", method: http.MethodGet, path: "/v1/projects", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Project.GetProjects(ctx, &sayari.GetProjects{})
	}},
	{name: "Project.DeleteProject", method: http.MethodDelete, path: "/v1/projects/projectId-1", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Project.DeleteProject(ctx, "projectId-1")
	}},
	{name: "ProjectEntity.CreateProjectEntity", method: http.MethodPost, path: "/v1/projects/projectId-1/entities/create", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.ProjectEntity.CreateProjectEntity(ctx, "projectId-1", &sayari.CreateResolvedProjectEntityRequestWrapper{})
	}},
	{name: "ProjectEntity.GetProjectEntities", method: http.MethodGet, path: "/v1/projects/projectId-1/entities", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.ProjectEntity.GetProjectEntities(ctx, "projectId-1", &sayari.GetProjectEntitiesRequest{})
	}},
	{name: "ProjectEntity.GetProjectEntity", method: http.MethodGet, path: "/v1/projects/projectId-1/entities/projectEntityId-2", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.ProjectEntity.GetProjectEntity(ctx, "projectId-1", "projectEntityId-2")
	}},
	{name: "ProjectEntity.AddProjectEntityMatches", method: http.MethodPost, path: "/v1/projects/projectId-1/entities/projectEntityId-2/matches", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.ProjectEntity.AddProjectEntityMatches(ctx, "projectId-1", "projectEntityId-2", &sayari.UpdateProjectEntityMatchesBody{})
	}},
	{name: "ProjectEntity.ReplaceProjectEntityMatches", method: http.MethodPatch, path: "/v1/projects/projectId-1/entities/projectEntityId-2/matches", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.ProjectEntity.ReplaceProjectEntityMatches(ctx, "projectId-1", "projectEntityId-2", &sayari.UpdateProjectEntityMatchesBody{})
	}},
	{name: "ProjectEntity.DeleteProjectEntity", method: http.MethodDelete, path: "/v1/projects/projectId-1/entities/projectEntityId-2", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return nil, c.ProjectEntity.DeleteProjectEntity(ctx, "projectId-1", "projectEntityId-2")
	}},
	{name: "ProjectEntity.DeleteProjectEntityMatch", method: http.MethodDelete, path: "/v1/projects/projectId-1/entities/projectEntityId-2/matches/matchId-3", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return nil, c.ProjectEntity.DeleteProjectEntityMatch(ctx, "projectId-1", "projectEntityId-2", "matchId-3")
	}},
	{name: "ProjectEntity.ProjectEntityExists", method: http.MethodPost, path: "/v1/projects/projectId-1/entities/exists", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.ProjectEntity.ProjectEntityExists(ctx, "projectId-1", &sayari.ResolutionAttributes{})
	}},
	{name: "ProjectEntity.SaveProjectEntity", method: http.MethodPost, path: "/v1/projects/projectId-1/entities/save", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.ProjectEntity.SaveProjectEntity(ctx, "projectId-1", &sayari.SaveProjectEntityBody{})
	}},
	{name: "ProjectEntity.GetProjectRiskChanges", method: http.MethodGet, path: "/v1/projects/projectId-1/entities/changes/risk", errorCodes: codes(400, 401, 404, 405, 422, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.ProjectEntity.GetProjectRiskChanges(ctx, "projectId-1", &sayari.GetProjectRiskChangesRequest{})
	}},
	{name: "ProjectEntity.GetProjectEntityRiskChanges", method: http.MethodGet, path: "/v1/projects/projectId-1/entities/projectEntityId-2/changes/risk", errorCodes: codes(400, 401, 404, 405, 422, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.ProjectEntity.GetProjectEntityRiskChanges(ctx, "projectId-1", "projectEntityId-2", &sayari.GetProjectEntityRiskChangesRequest{})
	}},
	{name: "ProjectEntity.DeleteProjectRiskChanges", method: http.MethodDelete, path: "/v1/projects/projectId-1/entities/changes/risk", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return nil, c.ProjectEntity.DeleteProjectRiskChanges(ctx, "projectId-1")
	}},
	{name: "ProjectEntity.DeleteProjectEntityRiskChanges", method: http.MethodDelete, path: "/v1/projects/projectId-1/entities/projectEntityId-2/changes/risk", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return nil, c.ProjectEntity.DeleteProjectEntityRiskChanges(ctx, "projectId-1", "projectEntityId-2")
	}},
	{name: "ProjectEntity.ProjectEntitySupplyChain", method: http.MethodGet, path: "/v1/projects/projectId-1/entities/projectEntityId-2/supply_chain/upstream", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.ProjectEntity.ProjectEntitySupplyChain(ctx, "projectId-1", "projectEntityId-2", &sayari.ProjectEntitySupplyChainRequest{})
	}},
	{name: "ProjectEntity.GetProjectEntityRiskSummary", method: http.MethodGet, path: "/v1/projects/projectId-1/entities/projectEntityId-2/risk_summary", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.ProjectEntity.GetProjectEntityRiskSummary(ctx, "projectId-1", "projectEntityId-2", &sayari.GetProjectEntityRiskSummaryRequest{})
	}},
	{name: "ProjectEntity.ProjectEntitySupplyChainSummary", method: http.MethodGet, path: "/v1/projects/projectId-1/entities/projectEntityId-2/supply_chain/upstream_summary", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.ProjectEntity.ProjectEntitySupplyChainSummary(ctx, "projectId-1", "projectEntityId-2", &sayari.ProjectEntitySupplyChainSummaryRequest{})
	}},
	{name: "ProjectEntityAttributes.GetProjectEntityAttributes", method: http.MethodGet, path: "/v1/projects/projectId-1/entities/projectEntityId-2/attributes", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.ProjectEntityAttributes.GetProjectEntityAttributes(ctx, "projectId-1", "projectEntityId-2")
	}},
	{name: "ProjectEntityAttributes.CreateProjectEntityAttribute", method: http.MethodPost, path: "/v1/projects/projectId-1/entities/projectEntityId-2/attributes", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.ProjectEntityAttributes.CreateProjectEntityAttribute(ctx, "projectId-1", "projectEntityId-2", &sayari.CreateProjectEntityAttributeRequest{})
	}},
	{name: "ProjectEntityAttributes.UpdateProjectEntityAttribute", method: http.MethodPut, path: "/v1/projects/projectId-1/entities/projectEntityId-2/attributes/attributeId-3", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.ProjectEntityAttributes.UpdateProjectEntityAttribute(ctx, "projectId-1", "projectEntityId-2", "attributeId-3", &sayari.UpdateProjectEntityAttributeRequest{})
	}},
	{name: "ProjectEntityAttributes.DeleteProjectEntityAttribute", method: http.MethodDelete, path: "/v1/projects/projectId-1/entities/projectEntityId-2/attributes/attributeId-3", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return nil, c.ProjectEntityAttributes.DeleteProjectEntityAttribute(ctx, "projectId-1", "projectEntityId-2", "attributeId-3")
	}},
	{name: "ProjectEntitySupplyChainSnapshots.GetProjectEntitySupplyChainSnapshots", method: http.MethodGet, path: "/v1/projects/projectId-1/entities/projectEntityId-2/supply_chain/snapshots", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.ProjectEntitySupplyChainSnapshots.GetProjectEntitySupplyChainSnapshots(ctx, "projectId-1", "projectEntityId-2")
	}},
	{name: "ProjectEntitySupplyChainSnapshots.GetProjectEntitySupplyChainSnapshotById", method: http.MethodGet, path: "/v1/projects/projectId-1/entities/projectEntityId-2/supply_chain/snapshots/snapshotId-3", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.ProjectEntitySupplyChainSnapshots.GetProjectEntitySupplyChainSnapshotById(ctx, "projectId-1", "projectEntityId-2", "snapshotId-3")
	}},
	{name: "ProjectEntitySupplyChainSnapshots.CreateProjectEntitySupplyChainSnapshot", method: http.MethodPost, path: "/v1/projects/projectId-1/entities/projectEntityId-2/supply_chain/snapshots", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.ProjectEntitySupplyChainSnapshots.CreateProjectEntitySupplyChainSnapshot(ctx, "projectId-1", "projectEntityId-2", &sayari.CreateProjectEntitySupplyChainSnapshotRequest{})
	}},
	{name: "ProjectEntitySupplyChainSnapshots.DeleteProjectEntitySupplyChainSnapshotById", method: http.MethodDelete, path: "/v1/projects/projectId-1/entities/projectEntityId-2/supply_chain/snapshots/snapshotId-3", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return nil, c.ProjectEntitySupplyChainSnapshots.DeleteProjectEntitySupplyChainSnapshotById(ctx, "projectId-1", "projectEntityId-2", "snapshotId-3")
	}},
	{name: "Record.GetRecord", method: http.MethodGet, path: "/v1/record/id-1", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Record.GetRecord(ctx, "id-1", &sayari.GetRecord{})
	}},
	{name: "Resolution.Resolution", method: http.MethodGet, path: "/v1/resolution", errorCodes: codes(400, 401, 405, 406, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Resolution.Resolution(ctx, &sayari.Resolution{})
	}},
	{name: "Resolution.ResolutionPost", method: http.MethodPost, path: "/v1/resolution", errorCodes: codes(400, 401, 405, 406, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Resolution.ResolutionPost(ctx, &sayari.ResolutionPost{})
	}},
	{name: "Resolution.ResolutionPersisted", method: http.MethodPost, path: "/v1/resolution/persisted/projectId-1", errorCodes: codes(400, 401, 405, 406, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Resolution.ResolutionPersisted(ctx, "projectId-1", &sayari.ResolutionPersisted{})
	}},
	{name: "Resolution.ResolutionUpload", method: http.MethodPost, path: "/v1/projects/projectId-1/resolutions", errorCodes: codes(400, 401, 405, 406, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Resolution.ResolutionUpload(ctx, "projectId-1", &sayari.ResolutionUploadBody{})
	}},
	{name: "Resource.SaveEntity", method: http.MethodPost, path: "/v1/resource/entity", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Resource.SaveEntity(ctx, &sayari.SaveEntityRequest{})
	}},
	{name: "Resource.DeleteResource", method: http.MethodDelete, path: "/v1/resource/entity/resourceId-1", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Resource.DeleteResource(ctx, sayari.ResourceTypeEntity, "resourceId-1")
	}},
	{name: "Search.SearchEntity", method: http.MethodPost, path: "/v1/search/entity", errorCodes: codes(400, 401, 405, 406, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Search.SearchEntity(ctx, &sayari.SearchEntity{})
	}},
	{name: "Search.SearchEntityGet", method: http.MethodGet, path: "/v1/search/entity", errorCodes: codes(400, 401, 405, 406, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Search.SearchEntityGet(ctx, &sayari.SearchEntityGet{})
	}},
	{name: "Search.SearchRecord", method: http.MethodPost, path: "/v1/search/record", errorCodes: codes(400, 401, 405, 406, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Search.SearchRecord(ctx, &sayari.SearchRecord{})
	}},
	{name: "Search.SearchRecordGet", method: http.MethodGet, path: "/v1/search/record", errorCodes: codes(400, 401, 405, 406, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Search.SearchRecordGet(ctx, &sayari.SearchRecordGet{})
	}},
	{name: "SupplyChain.UpstreamTradeTraversal", method: http.MethodGet, path: "/v1/supply_chain/upstream/id-1", errorCodes: codes(400, 401, 404, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.SupplyChain.UpstreamTradeTraversal(ctx, "id-1", &sayari.UpstreamTradeTraversalRequest{})
	}},
	{name: "Trade.SearchShipments", method: http.MethodPost, path: "/v1/trade/search/shipments", errorCodes: codes(400, 401, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Trade.SearchShipments(ctx, &sayari.SearchShipments{})
	}},
	{name: "Trade.SearchSuppliers", method: http.MethodPost, path: "/v1/trade/search/suppliers", errorCodes: codes(400, 401, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Trade.SearchSuppliers(ctx, &sayari.SearchSuppliers{})
	}},
	{name: "Trade.SearchBuyers", method: http.MethodPost, path: "/v1/trade/search/buyers", errorCodes: codes(400, 401, 405, 429, 500), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Trade.SearchBuyers(ctx, &sayari.SearchBuyers{})
	}},
	{name: "Traversal.Traversal", method: http.MethodGet, path: "/v1/traversal/id-1", errorCodes: codes(400, 401, 404, 405, 429, 500, 502, 520), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Traversal.Traversal(ctx, "id-1", &sayari.Traversal{})
	}},
	{name: "Traversal.Ubo", method: http.MethodGet, path: "/v1/ubo/id-1", errorCodes: codes(400, 401, 404, 405, 429, 500, 502, 520), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Traversal.Ubo(ctx, "id-1", &sayari.Ubo{})
	}},
	{name: "Traversal.Ownership", method: http.MethodGet, path: "/v1/downstream/id-1", errorCodes: codes(400, 401, 404, 405, 429, 500, 502, 520), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Traversal.Ownership(ctx, "id-1", &sayari.Ownership{})
	}},
	{name: "Traversal.Watchlist", method: http.MethodGet, path: "/v1/watchlist/id-1", errorCodes: codes(400, 401, 404, 405, 429, 500, 502, 520), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Traversal.Watchlist(ctx, "id-1", &sayari.Watchlist{})
	}},
	{name: "Traversal.ShortestPath", method: http.MethodGet, path: "/v1/shortest_path", errorCodes: codes(400, 401, 404, 405, 429, 500, 502, 520), call: func(ctx context.Context, c *client.Client) (interface{}, error) {
		return c.Traversal.ShortestPath(ctx, &sayari.ShortestPath{})
	}},
}

var typedErrors = map[int]func(err error) (int, bool){
	400: func(err error) (int, bool) {
		var e *sayari.BadRequest
		if errors.As(err, &e) {
			return e.StatusCode, true
		}
		return 0, false
	},
	401: func(err error) (int, bool) {
		var e *sayari.Unauthorized
		if errors.As(err, &e) {
			return e.StatusCode, true
		}
		return 0, false
	},
	404: func(err error) (int, bool) {
		var e *sayari.NotFound
		if errors.As(err, &e) {
			return e.StatusCode, true
		}
		return 0, false
	},
	405: func(err error) (int, bool) {
		var e *sayari.MethodNotAllowed
		if errors.As(err, &e) {
			return e.StatusCode, true
		}
		return 0, false
	},
	406: func(err error) (int, bool) {
		var e *sayari.NotAcceptable
		if errors.As(err, &e) {
			return e.StatusCode, true
		}
		return 0, false
	},
	422: func(err error) (int, bool) {
		var e *sayari.UnprocessableContent
		if errors.As(err, &e) {
			return e.StatusCode, true
		}
		return 0, false
	},
	429: func(err error) (int, bool) {
		var e *sayari.RateLimitExceeded
		if errors.As(err, &e) {
			return e.StatusCode, true
		}
		return 0, false
	},
	500: func(err error) (int, bool) {
		var e *sayari.InternalServerError
		if errors.As(err, &e) {
			return e.StatusCode, true
		}
		return 0, false
	},
	502: func(err error) (int, bool) {
		var e *sayari.BadGateway
		if errors.As(err, &e) {
			return e.StatusCode, true
		}
		return 0, false
	},
	520: func(err error) (int, bool) {
		var e *sayari.ConnectionError
		if errors.As(err, &e) {
			return e.StatusCode, true
		}
		return 0, false
	},
}

func retrierRetries(code int) bool {
	return code == http.StatusTooManyRequests || code == http.StatusRequestTimeout || code >= 500
}

func errorBody(code int) string {
	b, _ := json.Marshal(map[string]interface{}{"status": code, "message": []string{"generated failure"}, "success": false})
	return string(b)
}

func TestEndpointsCoverEveryServiceMethod(t *testing.T) {
	generated := map[string]bool{}
	rootType := reflect.TypeOf(client.Client{})
	for i := 0; i < rootType.NumField(); i++ {
		field := rootType.Field(i)
		if field.PkgPath != "" || field.Type.Kind() != reflect.Ptr {
			continue
		}
		for j := 0; j < field.Type.NumMethod(); j++ {
			generated[field.Name+"."+field.Type.Method(j).Name] = true
		}
	}
	require.NotEmpty(t, generated)

	tested := map[string]bool{}
	for _, e := range endpoints {
		assert.False(t, tested[e.name], "duplicate endpoint %s", e.name)
		tested[e.name] = true
	}

	var untested, unknown []string
	for name := range generated {
		if !tested[name] {
			untested = append(untested, name)
		}
	}
	for name := range tested {
		if !generated[name] {
			unknown = append(unknown, name)
		}
	}
	sort.Strings(untested)
	sort.Strings(unknown)
	assert.Empty(t, untested, "generated methods with no endpoints entry")
	assert.Empty(t, unknown, "endpoints entries with no generated method")
}

func TestEndpoints_SendMethodPathAndHeaders(t *testing.T) {
	for _, e := range endpoints {
		e := e
		t.Run(e.name, func(t *testing.T) {
			srv := newServer(t, always(http.StatusOK, e.successBody()))
			c := srv.newClient(option.WithHTTPHeader(http.Header{"Authorization": {"Bearer test"}, "X-Client": {"clienttest"}}))

			resp, err := e.call(context.Background(), c)
			require.NoError(t, err)
			if resp != nil {
				v := reflect.ValueOf(resp)
				if v.Kind() == reflect.Ptr {
					assert.False(t, v.IsNil(), "a 200 with a JSON body must decode into a response")
				}
			}

			reqs := srv.requests()
			require.Len(t, reqs, 1)
			got := reqs[0]
			assert.Equal(t, e.method, got.Method)
			assert.Equal(t, e.path, got.Path)
			assert.Equal(t, "Bearer test", got.Header.Get("Authorization"))
			assert.Equal(t, "clienttest", got.Header.Get("X-Client"))
			assert.Equal(t, "application/json", got.Header.Get("Content-Type"))
			if len(got.Body) > 0 {
				assert.True(t, json.Valid(got.Body), "request body must be JSON: %s", got.Body)
			}
		})
	}
}

func TestEndpoints_MapDocumentedStatusesToTypedErrors(t *testing.T) {
	for _, e := range endpoints {
		e := e
		for _, code := range e.errorCodes {
			code := code
			if retrierRetries(code) {
				continue
			}
			t.Run(e.name+"/"+http.StatusText(code), func(t *testing.T) {
				srv := newServer(t, always(code, errorBody(code)))
				_, err := e.call(context.Background(), srv.newClient())
				require.Error(t, err)
				gotStatus, ok := typedErrors[code](err)
				require.True(t, ok, "status %d should decode to its typed error, got %T: %v", code, err, err)
				assert.Equal(t, code, gotStatus)
				assert.Contains(t, err.Error(), "generated failure")
				assert.Len(t, srv.requests(), 1, "client errors must not be retried")
			})
		}
	}
}

func TestEndpoints_RetriedStatusesSurfaceTypedErrors(t *testing.T) {
	if testing.Short() {
		t.Skip("each retried status waits out the retrier's >=500ms backoff")
	}
	for _, e := range endpoints {
		e := e
		for _, code := range e.errorCodes {
			code := code
			if !retrierRetries(code) {
				continue
			}
			t.Run(e.name+"/"+http.StatusText(code), func(t *testing.T) {
				t.Parallel()
				srv := newServer(t, always(code, errorBody(code)))
				_, err := e.call(context.Background(), srv.newClient(option.WithMaxAttempts(1)))
				require.Error(t, err)
				gotStatus, ok := typedErrors[code](err)
				require.True(t, ok, "status %d should decode to its typed error, got %T: %v", code, err, err)
				assert.Equal(t, code, gotStatus)
				assert.Len(t, srv.requests(), 1, "MaxAttempts(1) allows exactly one request")
			})
		}
	}
}

func TestEndpoints_UndocumentedStatusIsAPIError(t *testing.T) {
	for _, e := range endpoints {
		e := e
		t.Run(e.name, func(t *testing.T) {
			srv := newServer(t, always(http.StatusTeapot, `short and stout`))
			_, err := e.call(context.Background(), srv.newClient())
			var apiErr *core.APIError
			require.ErrorAs(t, err, &apiErr)
			assert.Equal(t, http.StatusTeapot, apiErr.StatusCode)
			assert.Equal(t, "418: short and stout", err.Error())
			for code, check := range typedErrors {
				_, ok := check(err)
				assert.False(t, ok, "an undocumented 418 must not be reported as typed %d", code)
			}
		})
	}
}

func TestEndpoints_ErrorCodesAreKnown(t *testing.T) {
	var unknown []int
	for _, e := range endpoints {
		for _, code := range e.errorCodes {
			if _, ok := typedErrors[code]; !ok {
				unknown = append(unknown, code)
			}
		}
	}
	sort.Ints(unknown)
	assert.Empty(t, unknown, "add a typed error check for these status codes")
}

// TestEndpoints_EncodeQueryParameters drives every service method through
// reflection with its request struct's first scalar `url:` field populated, and
// asserts the value reaches the wire as a query parameter. This covers the
// "request has query parameters" branch of every generated client method, which
// the zero-value requests in the endpoints table never take.
func TestEndpoints_EncodeQueryParameters(t *testing.T) {
	ctxType := reflect.TypeOf((*context.Context)(nil)).Elem()
	rootType := reflect.TypeOf(client.Client{})
	exercised := 0
	for i := 0; i < rootType.NumField(); i++ {
		field := rootType.Field(i)
		if field.PkgPath != "" || field.Type.Kind() != reflect.Ptr {
			continue
		}
		for j := 0; j < field.Type.NumMethod(); j++ {
			method := field.Type.Method(j)
			name := field.Name + "." + method.Name
			mt := method.Type // receiver is arg 0

			reqIdx := -1
			for k := 1; k < mt.NumIn(); k++ {
				if mt.In(k).Kind() == reflect.Ptr && mt.In(k).Elem().Kind() == reflect.Struct && mt.In(k) != reflect.TypeOf((*core.APIError)(nil)) {
					reqIdx = k
				}
			}
			if reqIdx < 0 || mt.In(1) != ctxType {
				continue
			}
			reqType := mt.In(reqIdx).Elem()
			queryField, queryName, want, expect, ok := firstQueryField(reqType)
			if !ok {
				continue
			}

			t.Run(name, func(t *testing.T) {
				// Reply with an empty value of the shape the endpoint decodes into, so
				// the response decodes cleanly (slice results need `[]`, not `{}`).
				body := `{}`
				if mt.NumOut() > 1 && mt.Out(0).Kind() == reflect.Slice {
					body = `[]`
				}
				srv := newServer(t, always(http.StatusOK, body))
				c := srv.newClient()
				args := []reflect.Value{reflect.ValueOf(c).Elem().FieldByName(field.Name), reflect.ValueOf(context.Background())}
				for k := 2; k < mt.NumIn(); k++ {
					switch {
					case k == reqIdx:
						req := reflect.New(reqType)
						req.Elem().Field(queryField).Set(want)
						args = append(args, req)
					case mt.In(k).Kind() == reflect.String:
						args = append(args, reflect.ValueOf("id-1"))
					case mt.IsVariadic() && k == mt.NumIn()-1:
						// no per-call options
					default:
						t.Skipf("unsupported argument %s", mt.In(k))
					}
				}
				var out []reflect.Value
				if mt.IsVariadic() {
					out = method.Func.CallSlice(append(args, reflect.Zero(mt.In(mt.NumIn()-1))))
				} else {
					out = method.Func.Call(args)
				}
				if errv := out[len(out)-1]; !errv.IsNil() {
					// The request shape is what this test asserts, but the
					// empty fixture must decode, so a failure here is a real one.
					t.Errorf("call returned %v", errv.Interface())
				}
				reqs := srv.requests()
				require.Len(t, reqs, 1)
				assert.Equal(t, expect, reqs[0].Query.Get(queryName),
					"query %q on %s", queryName, name)
			})
			exercised++
		}
	}
	assert.Greater(t, exercised, 40, "expected most list endpoints to take query parameters")
}

// firstQueryField finds a *int/*string/*bool field tagged `url:"name,..."` and a
// non-zero value for it.
func firstQueryField(t reflect.Type) (index int, name string, value reflect.Value, expect string, ok bool) {
	for i := 0; i < t.NumField(); i++ {
		sf := t.Field(i)
		tag := sf.Tag.Get("url")
		// json:"-" marks query-only fields; others belong to the JSON body.
		if tag == "" || tag == "-" || sf.Tag.Get("json") != "-" {
			continue
		}
		n := strings.Split(tag, ",")[0]
		if sf.Type.Kind() == reflect.Slice && sf.Type.Elem().Kind() == reflect.String {
			v := reflect.MakeSlice(sf.Type, 1, 1)
			v.Index(0).SetString("slice-value")
			return i, n, v, "slice-value", true
		}
		if sf.Type.Kind() != reflect.Ptr {
			continue
		}
		switch sf.Type.Elem().Kind() {
		case reflect.Int:
			v := reflect.New(sf.Type.Elem())
			v.Elem().SetInt(7)
			return i, n, v, "7", true
		case reflect.String:
			v := reflect.New(sf.Type.Elem())
			v.Elem().SetString("q-value")
			return i, n, v, "q-value", true
		case reflect.Bool:
			v := reflect.New(sf.Type.Elem())
			v.Elem().SetBool(true)
			return i, n, v, "true", true
		}
	}
	return 0, "", reflect.Value{}, "", false
}
