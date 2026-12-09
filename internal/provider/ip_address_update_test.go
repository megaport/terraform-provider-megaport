package provider

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
)

// A DESIGN block awaiting partner approval clears purpose, remark,
// projected_utilization_months and tags on any update that omits them. A rename
// must therefore resend them, and must leave the term off (sending it back would
// restart the contract). CI cannot reach the DESIGN-approval state, so the
// update request is exercised here instead.
func TestBuildUpdateIPAddressRequestResendsFieldsOnRename(t *testing.T) {
	ctx := context.Background()
	tags, diags := types.MapValueFrom(ctx, types.StringType, map[string]string{"cost-centre": "eng"})
	if diags.HasError() {
		t.Fatalf("build tags: %v", diags)
	}
	block := func(name string) ipAddressResourceModel {
		return ipAddressResourceModel{
			ProductUID:                 types.StringValue("ip-uid-1"),
			ProductName:                types.StringValue(name),
			MetroID:                    types.Int64Value(1),
			IPFamily:                   types.StringValue("IPV4"),
			MaskLength:                 types.Int64Value(29),
			ContractTermMonths:         types.Int64Value(12),
			Purpose:                    types.StringValue("transit"),
			Remark:                     types.StringValue("primary block"),
			ProjectedUtilizationMonths: types.Int64Value(24),
			ResourceTags:               tags,
		}
	}
	state := block("old-name")
	plan := block("new-name") // the rename is the only change

	req, err := buildUpdateIPAddressRequest(ctx, plan, state)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}

	if req.Name != "new-name" {
		t.Errorf("Name = %q, want new-name", req.Name)
	}
	if req.ProductUID != "ip-uid-1" {
		t.Errorf("ProductUID = %q, want ip-uid-1 (from state)", req.ProductUID)
	}
	if req.Purpose != "transit" {
		t.Errorf("Purpose = %q, want transit (cleared on a DESIGN block if omitted)", req.Purpose)
	}
	if req.Remark != "primary block" {
		t.Errorf("Remark = %q, want primary block", req.Remark)
	}
	if req.ProjectedUtilizationMonths != 24 {
		t.Errorf("ProjectedUtilizationMonths = %d, want 24", req.ProjectedUtilizationMonths)
	}
	if len(req.ResourceTags) != 1 || req.ResourceTags[0].Key != "cost-centre" || req.ResourceTags[0].Value != "eng" {
		t.Errorf("ResourceTags = %+v, want the block's cost-centre=eng tag resent", req.ResourceTags)
	}
	if req.Term != nil {
		t.Errorf("Term = %d, want nil (an unchanged term must not restart the contract)", *req.Term)
	}
	if req.MetroID != 1 || req.IPFamily != "IPV4" || req.MaskLength != 29 {
		t.Errorf("immutable fields not echoed: metro=%d family=%q mask=%d", req.MetroID, req.IPFamily, req.MaskLength)
	}
}

// Term is sent only when contract_term_months actually changed. A block that
// rolled to month-to-month sits on term 1, and the schema only offers 12, so the
// one real change is 1 -> 12.
func TestBuildUpdateIPAddressRequestSendsTermOnlyWhenChanged(t *testing.T) {
	ctx := context.Background()
	base := ipAddressResourceModel{
		ProductUID:   types.StringValue("ip-uid-1"),
		ProductName:  types.StringValue("block"),
		MetroID:      types.Int64Value(1),
		IPFamily:     types.StringValue("IPV4"),
		MaskLength:   types.Int64Value(29),
		ResourceTags: types.MapNull(types.StringType),
	}
	state := base
	state.ContractTermMonths = types.Int64Value(1)

	plan := base
	plan.ContractTermMonths = types.Int64Value(1)
	req, err := buildUpdateIPAddressRequest(ctx, plan, state)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if req.Term != nil {
		t.Errorf("unchanged term sent Term=%d, want nil", *req.Term)
	}

	plan.ContractTermMonths = types.Int64Value(12)
	req, err = buildUpdateIPAddressRequest(ctx, plan, state)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if req.Term == nil || *req.Term != 12 {
		t.Errorf("re-term to 12: Term = %v, want 12", req.Term)
	}
}
