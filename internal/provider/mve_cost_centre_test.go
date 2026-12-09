package provider

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A rename that leaves cost_centre out of the configuration keeps the cost
// centre in state. Only an explicit empty string clears it.
func TestMVEResourceSchema_CostCentrePlanModifiers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := &mveResource{}
	base, objType := mveSchemaObjectType(t, ctx, r)

	attr, ok := base.Schema.(schema.Schema).Attributes["cost_centre"].(schema.StringAttribute)
	require.True(t, ok)
	assert.True(t, attr.Optional)
	assert.True(t, attr.Computed)
	assert.Nil(t, attr.Default, "a Default would plan its value for an unset cost centre")

	tests := []struct {
		name   string
		config types.String
		plan   types.String
		want   types.String
	}{
		{name: "left out of the configuration", config: types.StringNull(), plan: types.StringUnknown(), want: types.StringValue("cc-1")},
		{name: "set to empty in the configuration", config: types.StringValue(""), plan: types.StringValue(""), want: types.StringValue("")},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			stateAttrs := mvePriorStateAttrs(t, objType)
			state := tfsdk.State{Schema: base.Schema, Raw: tftypes.NewValue(objType, stateAttrs)}

			planRaw, err := tc.plan.ToTerraformValue(ctx)
			require.NoError(t, err)
			planAttrs := copyAttrs(stateAttrs)
			planAttrs["product_name"] = tftypes.NewValue(tftypes.String, "mve-renamed")
			planAttrs["cost_centre"] = planRaw

			req := planmodifier.StringRequest{
				Path:        path.Root("cost_centre"),
				Plan:        tfsdk.Plan{Schema: base.Schema, Raw: tftypes.NewValue(objType, planAttrs)},
				State:       state,
				ConfigValue: tc.config,
				PlanValue:   tc.plan,
				StateValue:  types.StringValue("cc-1"),
			}
			// Each modifier gets its own response and sees the previous plan value, as in the framework.
			replace := false
			for _, m := range attr.PlanModifiers {
				resp := &planmodifier.StringResponse{PlanValue: req.PlanValue}
				m.PlanModifyString(ctx, req, resp)
				require.False(t, resp.Diagnostics.HasError(), resp.Diagnostics)
				req.PlanValue = resp.PlanValue
				replace = replace || resp.RequiresReplace
			}

			assert.Equal(t, tc.want, req.PlanValue)
			assert.False(t, replace)
		})
	}
}
