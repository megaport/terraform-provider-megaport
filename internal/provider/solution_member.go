package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	megaport "github.com/megaport/megaportgo"
)

// A Solution, such as a DCI, is a group of products ordered, billed, and managed as a single unit,
// where the solution type dictates which products it contains. Because Megaport refuses to change or
// cancel a member on its own, a megaport_port or megaport_vxc holding an imported member refuses the change at plan time instead.
func solutionUIDSchemaAttribute(kind string) schema.StringAttribute {
	return solutionComputedAttribute(fmt.Sprintf("The UID of the Solution, such as a DCI, this %[1]s belongs to, or null when it belongs to none. "+
		"A Solution is managed as a whole, with the megaport_dci resource for a DCI: a plan that changes or deletes this %[1]s fails while it belongs to one that is not cancelled. "+
		"The plan does not catch a replacement forced with -replace, a taint or replace_triggered_by: Megaport refuses that one during the apply.", kind))
}

// solutionTypeSchemaAttribute is the read-only solution_type attribute that goes with solution_uid.
func solutionTypeSchemaAttribute(kind string) schema.StringAttribute {
	return solutionComputedAttribute(fmt.Sprintf("The type of the Solution this %s belongs to, such as DCI, or null when it belongs to none.", kind))
}

func solutionComputedAttribute(description string) schema.StringAttribute {
	return schema.StringAttribute{
		Description: description,
		Computed:    true,
		PlanModifiers: []planmodifier.String{
			// State from a provider version without this attribute holds null, which must not be planned as known:
			// the apply then reads the real value, and Terraform rejects it as an inconsistent result.
			stringplanmodifier.UseNonNullStateForUnknown(),
		},
	}
}

// refuseSolutionMemberChange fails a plan that changes, replaces or deletes a member of a Solution.
// Call it at the end of ModifyPlan, after any change to resp.Plan: a plan equal to the state changes nothing.
// It cannot see a forced replacement: Terraform plans a tainted resource with no state, and applies -replace and
// replace_triggered_by after the provider has planned.
// kind names the Service: Port or VXC.
func refuseSolutionMemberChange(ctx context.Context, kind string, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	// A create has no state, and so no Solution.
	if req.State.Raw.IsNull() {
		return
	}
	var solutionUID, solutionType, uid, status types.String
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("solution_uid"), &solutionUID)...)
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("solution_type"), &solutionType)...)
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("product_uid"), &uid)...)
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("provisioning_status"), &status)...)
	if resp.Diagnostics.HasError() || solutionUID.IsNull() || solutionUID.IsUnknown() || solutionUID.ValueString() == "" {
		return
	}

	// Megaport still reports the Solution of a cancelled member. There is nothing left to manage it with,
	// so refusing would leave no way to remove it from the configuration.
	if s := status.ValueString(); s == megaport.STATUS_CANCELLED || s == vxcStatusCancelledParent {
		return
	}

	// The type names the Solution in the messages, as Megaport's own refusal does.
	solution := solutionType.ValueString()
	manage, hint := fmt.Sprintf("the %s", solution), ""
	if solution == megaport.SolutionTypeDCI {
		manage = "the megaport_dci resource"
		hint = "The megaport_dci resource has no resource_tags or promo_code. " +
			"If this change follows one to the DCI, such as a cost_centre they share, apply the megaport_dci resource first with -target. "
	}
	summary := fmt.Sprintf("%s belongs to a %s", kind, solution)
	const stopManaging = "To stop managing it with this resource without deleting it, remove it from the state: " +
		"with a removed block that sets lifecycle { destroy = false }, or with terraform state rm."

	if resp.Plan.Raw.IsNull() {
		resp.Diagnostics.AddError(summary,
			fmt.Sprintf("%[1]s %[2]s belongs to %[3]s %[4]s, and Megaport does not delete a member of a %[3]s on its own. "+
				"Deleting %[3]s %[4]s with %[5]s deletes this %[1]s too. %[6]s",
				kind, uid.ValueString(), solution, solutionUID.ValueString(), manage, stopManaging),
		)
		return
	}
	if resp.Plan.Raw.Equal(req.State.Raw) {
		return
	}
	resp.Diagnostics.AddError(summary,
		fmt.Sprintf("%[1]s %[2]s belongs to %[3]s %[4]s, and Megaport does not change or replace a member of a %[3]s on its own. "+
			"Undo the change to this resource, and make it with %[5]s. %[6]s%[7]s",
			kind, uid.ValueString(), solution, solutionUID.ValueString(), manage, hint, stopManaging),
	)
}
