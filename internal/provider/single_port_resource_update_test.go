// Copyright (c) HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"errors"
	"strings"
	"testing"

	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	megaport "github.com/megaport/megaportgo"
)

// singlePortUpdateService answers the port calls Update makes. GetPort returns the port as
// the API holds it after the modify.
type singlePortUpdateService struct {
	megaport.PortService

	port      megaport.Port
	modifyErr error
	getErr    error
	modified  []megaport.ModifyPortRequest
}

func (s *singlePortUpdateService) ModifyPort(_ context.Context, req *megaport.ModifyPortRequest) (*megaport.ModifyPortResponse, error) {
	s.modified = append(s.modified, *req)
	if s.modifyErr != nil {
		return nil, s.modifyErr
	}
	return &megaport.ModifyPortResponse{IsUpdated: true}, nil
}

func (s *singlePortUpdateService) GetPort(_ context.Context, _ string) (*megaport.Port, error) {
	if s.getErr != nil {
		return nil, s.getErr
	}
	port := s.port
	return &port, nil
}

func (s *singlePortUpdateService) ListPortResourceTags(_ context.Context, _ string) (map[string]string, error) {
	return nil, nil
}

func (s *singlePortUpdateService) UpdatePortResourceTags(_ context.Context, _ string, _ map[string]string) error {
	return nil
}

func TestSinglePortUpdate_PendingApproval(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		modifyErr   error
		getErr      error
		apiPort     megaport.Port
		wantError   string
		wantWarning bool
		wantAPI     bool
	}{
		{
			name:        "a term increase pending approval completes with a warning and keeps the plan",
			modifyErr:   megaport.ErrModifyPendingApproval,
			apiPort:     megaport.Port{UID: "port-1", Name: "port-old", ContractTermMonths: 12, CostCentre: "cc-1"},
			wantWarning: true,
		},
		{
			name:        "a failed read after a pending modify still warns",
			modifyErr:   megaport.ErrModifyPendingApproval,
			getErr:      errors.New("the stub rejects the read"),
			wantError:   "the stub rejects the read",
			wantWarning: true,
		},
		{
			name:      "a modify that fails for another reason errors with no warning",
			modifyErr: errors.New("the stub rejects the modify"),
			wantError: "Could not update port with ID port-1: the stub rejects the modify",
		},
		{
			name:    "a term increase with no approval completes with no warning",
			apiPort: megaport.Port{UID: "port-1", Name: "port-new", ContractTermMonths: 24, CostCentre: "cc-2", MarketplaceVisibility: true},
		},
		{
			name:    "a modify with no approval that the API did not apply takes the API values",
			apiPort: megaport.Port{UID: "port-1", Name: "port-old", ContractTermMonths: 12, CostCentre: "cc-1"},
			wantAPI: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()

			svc := &singlePortUpdateService{port: tc.apiPort, modifyErr: tc.modifyErr, getErr: tc.getErr}
			r := &portResource{client: &megaport.Client{PortService: svc}}

			schemaResp := fwresource.SchemaResponse{}
			r.Schema(ctx, fwresource.SchemaRequest{}, &schemaResp)

			stateModel := singlePortUpdateTestModel("port-old", 12, "cc-1", false)
			planModel := singlePortUpdateTestModel("port-new", 24, "cc-2", true)
			state := tfsdk.State{Schema: schemaResp.Schema, Raw: tftypes.NewValue(schemaResp.Schema.Type().TerraformType(ctx), nil)}
			plan := tfsdk.Plan{Schema: schemaResp.Schema, Raw: tftypes.NewValue(schemaResp.Schema.Type().TerraformType(ctx), nil)}
			if diags := state.Set(ctx, &stateModel); diags.HasError() {
				t.Fatalf("building state: %v", diags.Errors())
			}
			if diags := plan.Set(ctx, &planModel); diags.HasError() {
				t.Fatalf("building plan: %v", diags.Errors())
			}

			resp := fwresource.UpdateResponse{State: state}
			r.Update(ctx, fwresource.UpdateRequest{State: state, Plan: plan}, &resp)

			switch {
			case tc.wantError == "" && resp.Diagnostics.HasError():
				t.Fatalf("unexpected errors: %v", resp.Diagnostics.Errors())
			case tc.wantError != "" && !resp.Diagnostics.HasError():
				t.Fatal("expected an error, got none")
			case tc.wantError != "" && !strings.Contains(resp.Diagnostics.Errors()[0].Detail(), tc.wantError):
				t.Errorf("error %q does not contain %q", resp.Diagnostics.Errors()[0].Detail(), tc.wantError)
			}
			if len(svc.modified) != 1 {
				t.Fatalf("got %d modify calls, want 1", len(svc.modified))
			}
			if term := svc.modified[0].ContractTermMonths; term == nil || *term != 24 {
				t.Errorf("modify sent term %v, want 24", term)
			}
			if cc := svc.modified[0].CostCentre; cc == nil {
				t.Error("modify sent no cost centre, want cc-2")
			} else if *cc != "cc-2" {
				t.Errorf("modify sent cost centre %q, want cc-2", *cc)
			}

			warnings := resp.Diagnostics.Warnings()
			switch {
			case !tc.wantWarning && len(warnings) > 0:
				t.Errorf("unexpected warnings: %v", warnings)
			case tc.wantWarning && len(warnings) != 1:
				t.Fatalf("got %d warnings (%v), want 1", len(warnings), warnings)
			case tc.wantWarning && !strings.Contains(warnings[0].Detail(), "term increase on port port-1 needs order approval"):
				t.Errorf("warning %q does not name the port", warnings[0].Detail())
			}

			// A failed modify keeps the prior state, which the framework already holds.
			if tc.wantError != "" && !tc.wantWarning {
				return
			}

			var got singlePortResourceModel
			if diags := resp.State.Get(ctx, &got); diags.HasError() {
				t.Fatalf("reading state: %v", diags.Errors())
			}
			want := planModel
			if tc.wantAPI {
				want = stateModel
			}
			if !got.Name.Equal(want.Name) || !got.ContractTermMonths.Equal(want.ContractTermMonths) ||
				!got.CostCentre.Equal(want.CostCentre) || !got.MarketplaceVisibility.Equal(want.MarketplaceVisibility) {
				t.Errorf("state holds name %s, term %s, cost centre %s, visibility %s; want %s, %s, %s, %s",
					got.Name, got.ContractTermMonths, got.CostCentre, got.MarketplaceVisibility,
					want.Name, want.ContractTermMonths, want.CostCentre, want.MarketplaceVisibility)
			}
		})
	}
}

// TestSinglePortUpdate_PendingTermChangeWithoutModify covers a tag change on a port whose state holds the values Read kept.
func TestSinglePortUpdate_PendingTermChangeWithoutModify(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		apiTerm  int
		wantKept bool
	}{
		{
			name:     "a term the API has not applied keeps the requested values",
			apiTerm:  12,
			wantKept: true,
		},
		{
			name:    "a term that matches the API takes the API values",
			apiTerm: 24,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()

			apiPort := megaport.Port{UID: "port-1", Name: "port-old", ContractTermMonths: tc.apiTerm, CostCentre: "cc-1"}
			svc := &singlePortUpdateService{port: apiPort}
			r := &portResource{client: &megaport.Client{PortService: svc}}

			schemaResp := fwresource.SchemaResponse{}
			r.Schema(ctx, fwresource.SchemaRequest{}, &schemaResp)

			stateModel := singlePortUpdateTestModel("port-new", 24, "cc-2", true)
			planModel := stateModel
			tags, diags := types.MapValueFrom(ctx, types.StringType, map[string]string{"team": "net"})
			if diags.HasError() {
				t.Fatalf("building resource_tags: %v", diags.Errors())
			}
			planModel.ResourceTags = tags
			state := tfsdk.State{Schema: schemaResp.Schema, Raw: tftypes.NewValue(schemaResp.Schema.Type().TerraformType(ctx), nil)}
			plan := tfsdk.Plan{Schema: schemaResp.Schema, Raw: tftypes.NewValue(schemaResp.Schema.Type().TerraformType(ctx), nil)}
			if diags := state.Set(ctx, &stateModel); diags.HasError() {
				t.Fatalf("building state: %v", diags.Errors())
			}
			if diags := plan.Set(ctx, &planModel); diags.HasError() {
				t.Fatalf("building plan: %v", diags.Errors())
			}

			resp := fwresource.UpdateResponse{State: state}
			r.Update(ctx, fwresource.UpdateRequest{State: state, Plan: plan}, &resp)
			if resp.Diagnostics.HasError() {
				t.Fatalf("unexpected errors: %v", resp.Diagnostics.Errors())
			}
			if len(svc.modified) != 0 {
				t.Errorf("got %d modify calls (%v), want none", len(svc.modified), svc.modified)
			}
			if warnings := resp.Diagnostics.Warnings(); len(warnings) > 0 {
				t.Errorf("unexpected warnings: %v", warnings)
			}

			var got singlePortResourceModel
			if diags := resp.State.Get(ctx, &got); diags.HasError() {
				t.Fatalf("reading state: %v", diags.Errors())
			}
			// The response starts as the prior state, which holds the kept values.
			if got.LastUpdated.IsNull() {
				t.Fatal("Update wrote no state")
			}
			want := singlePortUpdateTestModel(apiPort.Name, int64(apiPort.ContractTermMonths), apiPort.CostCentre, apiPort.MarketplaceVisibility)
			if tc.wantKept {
				want = planModel
			}
			if !got.Name.Equal(want.Name) || !got.ContractTermMonths.Equal(want.ContractTermMonths) ||
				!got.CostCentre.Equal(want.CostCentre) || !got.MarketplaceVisibility.Equal(want.MarketplaceVisibility) {
				t.Errorf("state holds name %s, term %s, cost centre %s, visibility %s; want %s, %s, %s, %s",
					got.Name, got.ContractTermMonths, got.CostCentre, got.MarketplaceVisibility,
					want.Name, want.ContractTermMonths, want.CostCentre, want.MarketplaceVisibility)
			}
		})
	}
}

// TestSinglePortUpdate_ModifiesOnEachField covers a plan that changes one modify field and nothing else.
func TestSinglePortUpdate_ModifiesOnEachField(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		change func(m *singlePortResourceModel)
	}{
		{"product_name", func(m *singlePortResourceModel) { m.Name = types.StringValue("port-new") }},
		{"contract_term_months", func(m *singlePortResourceModel) { m.ContractTermMonths = types.Int64Value(24) }},
		{"cost_centre", func(m *singlePortResourceModel) { m.CostCentre = types.StringValue("cc-2") }},
		{"marketplace_visibility", func(m *singlePortResourceModel) { m.MarketplaceVisibility = types.BoolValue(true) }},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()

			svc := &singlePortUpdateService{}
			r := &portResource{client: &megaport.Client{PortService: svc}}

			schemaResp := fwresource.SchemaResponse{}
			r.Schema(ctx, fwresource.SchemaRequest{}, &schemaResp)

			stateModel := singlePortUpdateTestModel("port-old", 12, "cc-1", false)
			planModel := stateModel
			tc.change(&planModel)
			state := tfsdk.State{Schema: schemaResp.Schema, Raw: tftypes.NewValue(schemaResp.Schema.Type().TerraformType(ctx), nil)}
			plan := tfsdk.Plan{Schema: schemaResp.Schema, Raw: tftypes.NewValue(schemaResp.Schema.Type().TerraformType(ctx), nil)}
			if diags := state.Set(ctx, &stateModel); diags.HasError() {
				t.Fatalf("building state: %v", diags.Errors())
			}
			if diags := plan.Set(ctx, &planModel); diags.HasError() {
				t.Fatalf("building plan: %v", diags.Errors())
			}

			resp := fwresource.UpdateResponse{State: state}
			r.Update(ctx, fwresource.UpdateRequest{State: state, Plan: plan}, &resp)
			if len(svc.modified) != 1 {
				t.Errorf("got %d modify calls, want 1", len(svc.modified))
			}
		})
	}
}

func singlePortUpdateTestModel(name string, term int64, costCentre string, visibility bool) singlePortResourceModel {
	return singlePortResourceModel{
		UID:                   types.StringValue("port-1"),
		Name:                  types.StringValue(name),
		ContractTermMonths:    types.Int64Value(term),
		CostCentre:            types.StringValue(costCentre),
		MarketplaceVisibility: types.BoolValue(visibility),
		PortSpeed:             types.Int64Value(10000),
		LocationID:            types.Int64Value(5),
		Resources:             types.ObjectNull(portResourcesAttrs),
		ResourceTags:          types.MapNull(types.StringType),
	}
}
