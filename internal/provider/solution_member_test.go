package provider

import (
	"context"
	"strings"
	"testing"

	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	megaport "github.com/megaport/megaportgo"
)

const testSolutionUID = "123e4567-e89b-12d3-a456-426614174003"

func TestFromAPIPortSetsSolution(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name              string
		port              *megaport.Port
		wantUID, wantType types.String
	}{
		{"member", &megaport.Port{UID: "port-uid", SolutionUID: testSolutionUID, SolutionType: megaport.SolutionTypeDCI}, types.StringValue(testSolutionUID), types.StringValue("DCI")},
		{"not a member", &megaport.Port{UID: "port-uid"}, types.StringNull(), types.StringNull()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var m singlePortResourceModel
			if diags := m.fromAPIPort(ctx, tc.port, nil); diags.HasError() {
				t.Fatalf("fromAPIPort errors: %v", diags.Errors())
			}
			if !m.SolutionUID.Equal(tc.wantUID) || !m.SolutionType.Equal(tc.wantType) {
				t.Errorf("expected solution %s and %s, got %s and %s", tc.wantUID, tc.wantType, m.SolutionUID, m.SolutionType)
			}
		})
	}
}

// solutionPlanCase is one plan of a Port or VXC, and whether ModifyPlan refuses it.
// solution is the type of the Solution the Service belongs to, or empty for none.
// unknownUID sets solution_uid unknown, which Terraform never stores in state, to cover the guard against it.
type solutionPlanCase struct {
	name       string
	solution   string
	unknownUID bool
	create     bool
	destroy    bool
	change     bool
	status     string
	wantError  bool
}

var solutionPlanCases = []solutionPlanCase{
	{name: "DCI member unchanged", solution: "DCI"},
	{name: "DCI member changed", solution: "DCI", change: true, wantError: true},
	{name: "DCI member destroyed", solution: "DCI", destroy: true, wantError: true},
	{name: "cancelled member changed", solution: "DCI", status: "CANCELLED", change: true},
	{name: "cancelled member destroyed", solution: "DCI", status: "CANCELLED", destroy: true},
	{name: "member cancelled with its parent destroyed", solution: "DCI", status: "CANCELLED_PARENT", destroy: true},
	{name: "live member destroyed", solution: "DCI", status: "LIVE", destroy: true, wantError: true},
	{name: "DIA member changed", solution: "DIA", change: true, wantError: true},
	{name: "DIA member destroyed", solution: "DIA", destroy: true, wantError: true},
	{name: "unknown solution_uid changed", unknownUID: true, change: true},
	{name: "not a member changed", change: true},
	{name: "not a member destroyed", destroy: true},
	{name: "create", create: true, change: true},
}

// checkSolutionPlanError checks the error ModifyPlan returned for a solutionPlanCase.
// The error names the Solution, and points a DCI member to the megaport_dci resource, which no other type has.
func checkSolutionPlanError(t *testing.T, tc solutionPlanCase, kind string, resp *fwresource.ModifyPlanResponse) {
	t.Helper()
	if !tc.wantError {
		if resp.Diagnostics.HasError() {
			t.Fatalf("expected no error, got %v", resp.Diagnostics.Errors())
		}
		return
	}
	if !resp.Diagnostics.HasError() {
		t.Fatal("expected an error")
	}
	solution := tc.solution
	e := resp.Diagnostics.Errors()[0]
	if want := kind + " belongs to a " + solution; e.Summary() != want {
		t.Errorf("expected summary %q, got %q", want, e.Summary())
	}
	for _, want := range []string{solution + " " + testSolutionUID, "removed block"} {
		if !strings.Contains(e.Detail(), want) {
			t.Errorf("expected the error to mention %q, got %q", want, e.Detail())
		}
	}
	wantAction := "Undo the change"
	if tc.destroy {
		wantAction = "Deleting"
	}
	if !strings.Contains(e.Detail(), wantAction) {
		t.Errorf("expected the error to mention %q, got %q", wantAction, e.Detail())
	}
	if hint := strings.Contains(e.Detail(), "-target"); hint != (solution == "DCI" && !tc.destroy) {
		t.Errorf("expected the -target hint only for a change to a DCI member, got %q", e.Detail())
	}
	if dci := strings.Contains(e.Detail(), "megaport_dci"); dci != (solution == "DCI") {
		t.Errorf("expected the error to mention megaport_dci only for a DCI, got %q", e.Detail())
	}
	// Only a DCI has a Terraform resource, so no other type's error may send the user looking for one.
	if solution != "DCI" && strings.Contains(e.Detail(), solution+" resource") {
		t.Errorf("expected the error not to name a %s resource, got %q", solution, e.Detail())
	}
}

func TestPortModifyPlan_SolutionMember(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := &portResource{}
	schemaResp := fwresource.SchemaResponse{}
	r.Schema(ctx, fwresource.SchemaRequest{}, &schemaResp)
	objType, ok := schemaResp.Schema.Type().TerraformType(ctx).(tftypes.Object)
	if !ok {
		t.Fatal("schema type is not tftypes.Object")
	}

	port := func(tc solutionPlanCase, name string) tftypes.Value {
		attrs := nullValueMap(objType)
		attrs["product_uid"] = tftypes.NewValue(tftypes.String, "port-uid")
		attrs["product_name"] = tftypes.NewValue(tftypes.String, name)
		attrs["port_speed"] = tftypes.NewValue(tftypes.Number, 10000)
		attrs["location_id"] = tftypes.NewValue(tftypes.Number, 5)
		if tc.unknownUID {
			attrs["solution_uid"] = tftypes.NewValue(tftypes.String, tftypes.UnknownValue)
		} else if tc.solution != "" {
			attrs["solution_uid"] = tftypes.NewValue(tftypes.String, testSolutionUID)
			attrs["solution_type"] = tftypes.NewValue(tftypes.String, tc.solution)
		}
		if tc.status != "" {
			attrs["provisioning_status"] = tftypes.NewValue(tftypes.String, tc.status)
		}
		return tftypes.NewValue(objType, attrs)
	}

	for _, tc := range solutionPlanCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			state, plan := port(tc, "port"), port(tc, "port")
			if tc.change {
				plan = port(tc, "renamed")
			}
			if tc.create {
				state = tftypes.NewValue(objType, nil)
			}
			if tc.destroy {
				plan = tftypes.NewValue(objType, nil)
			}
			req := fwresource.ModifyPlanRequest{
				State: tfsdk.State{Schema: schemaResp.Schema, Raw: state},
				Plan:  tfsdk.Plan{Schema: schemaResp.Schema, Raw: plan},
			}
			resp := fwresource.ModifyPlanResponse{Plan: req.Plan}
			r.ModifyPlan(ctx, req, &resp)
			checkSolutionPlanError(t, tc, "Port", &resp)
		})
	}
}

// TestVXCModifyPlan_SolutionMember goes through the whole VXC ModifyPlan,
// so an unchanged member also shows that the reconciled plan still equals the state.
func TestVXCModifyPlan_SolutionMember(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	b := newVXCValueBuilder(t)

	vxc := func(t *testing.T, tc solutionPlanCase, name string) tftypes.Value {
		t.Helper()
		set := map[string]tftypes.Value{"product_name": tftypes.NewValue(tftypes.String, name)}
		if tc.unknownUID {
			set["solution_uid"] = tftypes.NewValue(tftypes.String, tftypes.UnknownValue)
		} else if tc.solution != "" {
			set["solution_uid"] = tftypes.NewValue(tftypes.String, testSolutionUID)
			set["solution_type"] = tftypes.NewValue(tftypes.String, tc.solution)
		}
		if tc.status != "" {
			set["provisioning_status"] = tftypes.NewValue(tftypes.String, tc.status)
		}
		return b.with(t, b.liveVXC(t, vxcEndSpec{}, bEndAt(200, nil), nil, ""), set)
	}

	for _, tc := range solutionPlanCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			state, plan := vxc(t, tc, "vxc"), vxc(t, tc, "vxc")
			if tc.change {
				plan = vxc(t, tc, "renamed")
			}
			if tc.create {
				state = tftypes.NewValue(b.objType, nil)
			}
			if tc.destroy {
				plan = tftypes.NewValue(b.objType, nil)
			}
			req := fwresource.ModifyPlanRequest{
				State: tfsdk.State{Schema: b.schema, Raw: state},
				Plan:  tfsdk.Plan{Schema: b.schema, Raw: plan},
			}
			resp := fwresource.ModifyPlanResponse{Plan: req.Plan}
			(&vxcResource{}).ModifyPlan(ctx, req, &resp)
			checkSolutionPlanError(t, tc, "VXC", &resp)
		})
	}
}

// importedVXC returns the state that an import of the VXC writes.
func importedVXC(t *testing.T, ty vxcPartnerTestTypes, vxc *megaport.VXC) tftypes.Value {
	t.Helper()
	ctx := context.Background()
	b := newVXCValueBuilder(t)
	state := tfsdk.State{Schema: b.schema, Raw: objectWith(ty.obj, map[string]tftypes.Value{
		"product_uid": tftypes.NewValue(tftypes.String, vxc.UID),
	})}
	var m vxcResourceModel
	if diags := state.Get(ctx, &m); diags.HasError() {
		t.Fatalf("reading the state: %v", diags.Errors())
	}
	if diags := m.fromAPIVXC(ctx, vxc, nil, nil); diags.HasError() {
		t.Fatalf("fromAPIVXC errors: %v", diags.Errors())
	}
	if diags := state.Set(ctx, &m); diags.HasError() {
		t.Fatalf("writing the state: %v", diags.Errors())
	}
	return state.Raw
}

// TestVXCPlan_ImportedSolutionMember plans an imported DCI member whose configuration matches the live VXC.
// The plan must be empty: the Solution check refuses anything else, and the user has no change to undo.
func TestVXCPlan_ImportedSolutionMember(t *testing.T) {
	t.Parallel()
	ty := newVXCPartnerTestTypes(context.Background(), t)
	prior := importedVXC(t, ty, &megaport.VXC{
		UID: "vxc-uid-1", Name: "vxc-one", RateLimit: 1000, ContractTermMonths: 12, ProvisioningStatus: "LIVE",
		SolutionUID: testSolutionUID, SolutionType: megaport.SolutionTypeDCI,
		AEndConfiguration: megaport.VXCEndConfiguration{UID: "port-a", VLAN: 100},
		BEndConfiguration: megaport.VXCEndConfiguration{UID: "port-b", VLAN: 200},
	})

	end := func(uid string, vlan any) tftypes.Value {
		return objectWith(ty.end, map[string]tftypes.Value{
			"requested_product_uid": tftypes.NewValue(tftypes.String, uid),
			"ordered_vlan":          tftypes.NewValue(tftypes.Number, vlan),
		})
	}
	for _, tc := range []struct {
		name         string
		aVLAN, bVLAN any
	}{
		{"no VLANs in the configuration", nil, nil},
		{"live VLANs in the configuration", 100, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			config := ty.configVXC(1000, end("port-a", tc.aVLAN), end("port-b", tc.bVLAN), tftypes.NewValue(ty.partner, nil))
			planned := planVXC(t, ty, prior, proposedNewState(prior, config), config)
			if !planned.Equal(prior) {
				diffs, _ := prior.Diff(planned)
				t.Errorf("expected no changes, got %v", diffs)
			}
		})
	}
}

// TestVXCPlan_UnrecordedSolutionStaysUnknown covers state from a provider version without solution_uid,
// planned without a refresh. A known null would fail the apply once the API returns the Solution.
func TestVXCPlan_UnrecordedSolutionStaysUnknown(t *testing.T) {
	t.Parallel()
	ty := newVXCPartnerTestTypes(context.Background(), t)
	null := tftypes.NewValue(ty.partner, nil)
	prior := ty.priorVXC(ty.priorEnd("port-uid-2", "port-two", "Location Two", 69), null)
	config := ty.configVXC(300, ty.configEnd("port-uid-1"), ty.configEnd("port-uid-2"), null)

	planned := planVXC(t, ty, prior, proposedNewState(prior, config), config)
	for _, name := range []string{"solution_uid", "solution_type"} {
		if v := plannedAt(t, planned, name); v.IsKnown() {
			t.Errorf("expected %s unknown, got %s", name, v)
		}
	}
}

// TestFromAPIVXC_SolutionMemberRequestedUID checks that a member takes its current ports only where state has none.
func TestFromAPIVXC_SolutionMemberRequestedUID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	end, diags := types.ObjectValueFrom(ctx, vxcEndConfigurationAttrs, &vxcEndConfigurationModel{RequestedProductUID: types.StringValue("configured")})
	if diags.HasError() {
		t.Fatalf("build end config: %v", diags.Errors())
	}
	m := vxcResourceModel{AEndConfiguration: end}
	vxc := &megaport.VXC{
		SolutionUID:       testSolutionUID,
		AEndConfiguration: megaport.VXCEndConfiguration{UID: "port-a"},
		BEndConfiguration: megaport.VXCEndConfiguration{UID: "port-b"},
	}
	if diags := m.fromAPIVXC(ctx, vxc, nil, nil); diags.HasError() {
		t.Fatalf("fromAPIVXC errors: %v", diags.Errors())
	}
	for want, obj := range map[string]types.Object{"configured": m.AEndConfiguration, "port-b": m.BEndConfiguration} {
		var got vxcEndConfigurationModel
		if diags := obj.As(ctx, &got, basetypes.ObjectAsOptions{}); diags.HasError() {
			t.Fatalf("decode end config: %v", diags.Errors())
		}
		if got.RequestedProductUID.ValueString() != want {
			t.Errorf("expected requested_product_uid %q, got %s", want, got.RequestedProductUID)
		}
	}
}
