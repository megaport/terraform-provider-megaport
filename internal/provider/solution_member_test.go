package provider

import (
	"context"
	"strings"
	"testing"

	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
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
	wantError  bool
}

var solutionPlanCases = []solutionPlanCase{
	{name: "DCI member unchanged", solution: "DCI"},
	{name: "DCI member changed", solution: "DCI", change: true, wantError: true},
	{name: "DCI member destroyed", solution: "DCI", destroy: true, wantError: true},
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
