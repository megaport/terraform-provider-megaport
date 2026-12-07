package provider

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	megaport "github.com/megaport/megaportgo"
)

// The read returns an Azure bandwidth of 2000 where state holds 200, as when
// the API changed it after the last refresh.
func TestVXCUpdate_KeepsPlannedCSPConnections(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	b := newVXCValueBuilder(t)
	vrouterAzure := [][2]string{{"a_csp_connection", "VROUTER"}, {"b_csp_connection", "AZURE"}}
	vrouterVRouter := [][2]string{{"a_csp_connection", "VROUTER"}, {"b_csp_connection", "VROUTER"}}
	vrouter := func(name, ip string) megaport.CSPConnectionVirtualRouter {
		return megaport.CSPConnectionVirtualRouter{
			ConnectType:  "VROUTER",
			ResourceName: name,
			Interfaces:   []megaport.CSPConnectionVirtualRouterInterface{{IPAddresses: []string{ip}}},
			IPAddresses:  []string{ip},
		}
	}
	vrouterA := vrouter("a_csp_connection", "10.0.0.1/30")
	vrouterB := vrouter("b_csp_connection", "10.0.0.2/30")
	azure := megaport.CSPConnectionAzure{ConnectType: "AZURE", ResourceName: "b_csp_connection", Bandwidth: 2000}
	aws := megaport.CSPConnectionAWS{ConnectType: "AWS", ResourceName: "c_csp_connection"}

	tests := []struct {
		name     string
		conns    [][2]string
		nullPlan bool
		unknown  bool
		read     []megaport.CSPConnectionConfig
		// fill maps a planned resource_name to the read entry that supplies its interfaces and ip_addresses.
		fill     map[string]megaport.CSPConnectionVirtualRouter
		wantRead bool
	}{
		{name: "known plan", conns: vrouterAzure, read: []megaport.CSPConnectionConfig{vrouterA, azure}},
		{name: "empty plan", conns: [][2]string{}, read: []megaport.CSPConnectionConfig{vrouterA, azure}},
		{name: "known plan and a longer read", conns: vrouterAzure, read: []megaport.CSPConnectionConfig{vrouterA, azure, aws}},
		{name: "null plan", conns: vrouterAzure, nullPlan: true, read: []megaport.CSPConnectionConfig{vrouterA, azure}},
		{
			name: "unknown vrouter interfaces", conns: vrouterAzure, unknown: true,
			read: []megaport.CSPConnectionConfig{vrouterA, azure},
			fill: map[string]megaport.CSPConnectionVirtualRouter{"a_csp_connection": vrouterA},
		},
		{
			name: "unknown vrouter interfaces on both ends of a reordered read", conns: vrouterVRouter, unknown: true,
			read: []megaport.CSPConnectionConfig{vrouterB, vrouterA},
			fill: map[string]megaport.CSPConnectionVirtualRouter{"a_csp_connection": vrouterA, "b_csp_connection": vrouterB},
		},
		{name: "unknown vrouter interfaces and no matching read entry", conns: vrouterAzure, unknown: true, read: []megaport.CSPConnectionConfig{}, wantRead: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			state := b.liveVXC(t, vxcEndSpec{}, bEndAt(200, nil), tc.conns, "")
			plan := tfsdk.Plan{Schema: b.schema, Raw: b.with(t, state, map[string]tftypes.Value{
				"rate_limit": tftypes.NewValue(tftypes.Number, 500),
			})}
			var diags diag.Diagnostics
			toModel := func(c megaport.CSPConnectionConfig) cspConnectionModel {
				obj, d := fromAPICSPConnection(ctx, c)
				diags.Append(d...)
				var m cspConnectionModel
				diags.Append(obj.As(ctx, &m, basetypes.ObjectAsOptions{})...)
				return m
			}

			// The fixture leaves list attributes null. Give them values the read does not return, so a dropped value fails.
			// Every entry gets the same lists whatever its connect_type, because the helper does not check connect_type.
			var planned types.List
			diags.Append(plan.GetAttribute(ctx, path.Root("csp_connections"), &planned)...)
			var plannedModels []cspConnectionModel
			diags.Append(planned.ElementsAs(ctx, &plannedModels, false)...)
			stale := toModel(vrouter("", "10.9.9.1/30"))
			for i := range plannedModels {
				plannedModels[i].Interfaces = stale.Interfaces
				plannedModels[i].IPAddresses = stale.IPAddresses
				plannedModels[i].Bandwidths = types.ListValueMust(types.Int64Type, []attr.Value{types.Int64Value(100)})
			}
			planned, d := types.ListValueFrom(ctx, planned.ElementType(ctx), plannedModels)
			diags.Append(d...)
			if tc.nullPlan {
				planned = types.ListNull(planned.ElementType(ctx))
			}
			if tc.unknown {
				planned = vrouterInterfacesUnknown(ctx, planned, &diags)
			}
			diags.Append(plan.SetAttribute(ctx, path.Root("csp_connections"), planned)...)

			vxc := &megaport.VXC{
				UID:                "vxc-uid",
				RateLimit:          500,
				ProvisioningStatus: megaport.SERVICE_LIVE,
				Resources:          &megaport.VXCResources{CSPConnection: &megaport.CSPConnection{CSPConnection: tc.read}},
			}
			mock := &MockVXCService{UpdateVXCResult: vxc, GetVXCResult: vxc}
			r := &vxcResource{client: &megaport.Client{VXCService: mock, ProductService: &stubProductService{}}}
			resp := fwresource.UpdateResponse{State: tfsdk.State{Schema: b.schema, Raw: state}}
			r.Update(ctx, fwresource.UpdateRequest{Plan: plan, State: tfsdk.State{Schema: b.schema, Raw: state}}, &resp)
			if resp.Diagnostics.HasError() {
				t.Fatalf("Update: %v", resp.Diagnostics)
			}
			var got types.List
			diags.Append(resp.State.GetAttribute(ctx, path.Root("csp_connections"), &got)...)

			want := planned
			switch {
			case tc.wantRead:
				readModels := []cspConnectionModel{}
				for _, c := range tc.read {
					readModels = append(readModels, toModel(c))
				}
				var d diag.Diagnostics
				want, d = types.ListValueFrom(ctx, planned.ElementType(ctx), readModels)
				diags.Append(d...)
			case tc.fill != nil:
				var models []cspConnectionModel
				diags.Append(planned.ElementsAs(ctx, &models, false)...)
				for i := range models {
					if src, ok := tc.fill[models[i].ResourceName.ValueString()]; ok {
						m := toModel(src)
						models[i].Interfaces = m.Interfaces
						models[i].IPAddresses = m.IPAddresses
					}
				}
				var d diag.Diagnostics
				want, d = types.ListValueFrom(ctx, planned.ElementType(ctx), models)
				diags.Append(d...)
			}
			if diags.HasError() {
				t.Fatalf("building the test values: %v", diags)
			}
			if !got.Equal(want) {
				t.Errorf("csp_connections =\n%v\nwant\n%v", got, want)
			}
		})
	}
}
