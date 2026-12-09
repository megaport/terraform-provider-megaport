package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/mapplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	megaport "github.com/megaport/megaportgo"
)

// Ensure the implementation satisfies the expected interfaces.
var (
	_ resource.Resource                = &ipAddressResource{}
	_ resource.ResourceWithConfigure   = &ipAddressResource{}
	_ resource.ResourceWithImportState = &ipAddressResource{}
	_ resource.ResourceWithModifyPlan  = &ipAddressResource{}
)

// ipAddressResourceModel maps the resource schema data.
type ipAddressResourceModel struct {
	ProductUID                 types.String `tfsdk:"product_uid"`
	ProductShortUID            types.String `tfsdk:"product_short_uid"`
	ProductName                types.String `tfsdk:"product_name"`
	ProductType                types.String `tfsdk:"product_type"`
	WellKnownSupplier          types.String `tfsdk:"well_known_supplier"`
	ProvisioningStatus         types.String `tfsdk:"provisioning_status"`
	MetroID                    types.Int64  `tfsdk:"metro_id"`
	IPFamily                   types.String `tfsdk:"ip_family"`
	MaskLength                 types.Int64  `tfsdk:"mask_length"`
	IPNetwork                  types.String `tfsdk:"ip_network"`
	ContractTermMonths         types.Int64  `tfsdk:"contract_term_months"`
	AutoRenewTerm              types.Bool   `tfsdk:"auto_renew_term"`
	ServiceLevelReference      types.String `tfsdk:"service_level_reference"`
	Purpose                    types.String `tfsdk:"purpose"`
	ProjectedUtilizationMonths types.Int64  `tfsdk:"projected_utilization_months"`
	Remark                     types.String `tfsdk:"remark"`
	ContractEndDate            types.String `tfsdk:"contract_end_date"`
	CreateDate                 types.String `tfsdk:"create_date"`
	CreatedBy                  types.String `tfsdk:"created_by"`
	Locked                     types.Bool   `tfsdk:"locked"`
	AdminLocked                types.Bool   `tfsdk:"admin_locked"`
	OrderApprovalStatus        types.String `tfsdk:"order_approval_status"`
	ResourceTags               types.Map    `tfsdk:"resource_tags"`
}

// fromAPIIPAddress maps the API IP Address response to the resource schema.
func (m *ipAddressResourceModel) fromAPIIPAddress(addr *megaport.IPAddress) diag.Diagnostics {
	m.ProductUID = types.StringValue(addr.ProductUID)
	m.ProductShortUID = types.StringValue(addr.ProductShortUID)
	m.ProductName = types.StringValue(addr.ProductName)
	m.ProductType = types.StringValue(addr.ProductType)
	m.WellKnownSupplier = types.StringValue(addr.WellKnownSupplier)
	m.ProvisioningStatus = types.StringValue(addr.ProvisioningStatus)
	m.MetroID = types.Int64Value(int64(addr.MetroID))
	m.IPFamily = types.StringValue(addr.IPFamily)
	m.MaskLength = types.Int64Value(int64(addr.MaskLength))
	m.IPNetwork = types.StringValue(addr.IPNetwork)
	m.ContractTermMonths = types.Int64Value(int64(addr.Term))
	m.AutoRenewTerm = types.BoolValue(addr.AutoRenewTerm)
	m.ServiceLevelReference = types.StringValue(addr.ServiceLevelReference)
	m.Purpose = types.StringValue(addr.Purpose)
	m.ProjectedUtilizationMonths = types.Int64Value(int64(addr.ProjectedUtilizationMonths))
	m.Remark = types.StringValue(addr.Remark)
	m.ContractEndDate = types.StringValue(addr.ContractEndDate)
	m.CreateDate = types.StringValue(addr.CreateDate)
	m.CreatedBy = types.StringValue(addr.CreatedBy)
	m.Locked = types.BoolValue(addr.Locked)
	m.AdminLocked = types.BoolValue(addr.AdminLocked)
	m.OrderApprovalStatus = types.StringValue(addr.OrderApprovalStatus)

	var diags diag.Diagnostics
	if len(addr.ResourceTags) > 0 {
		tagMap := make(map[string]attr.Value, len(addr.ResourceTags))
		for _, tag := range addr.ResourceTags {
			tagMap[tag.Key] = types.StringValue(tag.Value)
		}
		tagVal, tagDiags := types.MapValue(types.StringType, tagMap)
		diags.Append(tagDiags...)
		m.ResourceTags = tagVal
	} else {
		m.ResourceTags = types.MapNull(types.StringType)
	}
	return diags
}

// NewIPAddressResource is a helper function to simplify the provider implementation.
func NewIPAddressResource() resource.Resource {
	return &ipAddressResource{}
}

// ipAddressResource is the resource implementation.
type ipAddressResource struct {
	client *megaport.Client
}

// Metadata returns the resource type name.
func (r *ipAddressResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_ip_address"
}

// Schema defines the schema for the resource.
func (r *ipAddressResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "IP Address Resource for the Megaport Terraform Provider. This can be used to create, modify, and delete standalone Megaport IP Address blocks. " +
			"Creating this resource places an IP Address order: the design record is created, validated, and purchased, and the provider waits for the block to be provisioned and its network allocated before returning. " +
			"Fields fixed at order time (metro, address family, mask length, purpose, projected utilization and remark) require the resource to be replaced if changed.",
		Attributes: map[string]schema.Attribute{
			"product_uid": schema.StringAttribute{
				Description: "The unique identifier of the IP Address block.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"product_short_uid": schema.StringAttribute{
				Description: "The short unique identifier of the IP Address block.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"product_name": schema.StringAttribute{
				Description: "The name of the IP Address block.",
				Required:    true,
			},
			"product_type": schema.StringAttribute{
				Description: "The product type of the block.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"well_known_supplier": schema.StringAttribute{
				Description: "The well-known supplier of the block, if any.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"metro_id": schema.Int64Attribute{
				Description: "The numeric metro ID the block is ordered into. Fixed at order time; changing it replaces the block.",
				Required:    true,
				PlanModifiers: []planmodifier.Int64{
					int64planmodifier.RequiresReplace(),
				},
			},
			"ip_family": schema.StringAttribute{
				Description: "The address family of the block: IPV4 or IPV6. Fixed at order time; changing it replaces the block.",
				Required:    true,
				Validators: []validator.String{
					stringvalidator.OneOf(megaport.IPAddressFamilyIPv4, megaport.IPAddressFamilyIPv6),
				},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"mask_length": schema.Int64Attribute{
				Description: "The prefix length (mask) of the block. Fixed at order time; changing it replaces the block.",
				Required:    true,
				PlanModifiers: []planmodifier.Int64{
					int64planmodifier.RequiresReplace(),
				},
			},
			"ip_network": schema.StringAttribute{
				Description: "The assigned CIDR of the block. Empty until the block is allocated during provisioning.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"contract_term_months": schema.Int64Attribute{
				Description: "The contract term in months. Only 12 is offered at order time; the block rolls to month-to-month at term end. Changing this value re-terms the block, starting a new contract from today.",
				Optional:    true,
				Computed:    true,
				Validators: []validator.Int64{
					int64validator.OneOf(megaport.IPAddressTermMonths),
				},
				PlanModifiers: []planmodifier.Int64{
					int64planmodifier.UseStateForUnknown(),
				},
			},
			"auto_renew_term": schema.BoolAttribute{
				Description: "Whether the block auto-renews for another term instead of rolling to month-to-month. Defaults to the company setting when omitted.",
				Optional:    true,
				Computed:    true,
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"service_level_reference": schema.StringAttribute{
				Description: "A free-text cost centre label used for billing and reporting.",
				Optional:    true,
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"purpose": schema.StringAttribute{
				Description: "RIR justification describing the intended use of the allocation. Fixed at order time; changing it replaces the block.",
				Optional:    true,
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
					stringplanmodifier.RequiresReplace(),
				},
			},
			"projected_utilization_months": schema.Int64Attribute{
				Description: "Projected number of months the block will be utilised, supporting the RIR justification. Fixed at order time; changing it replaces the block.",
				Optional:    true,
				Computed:    true,
				Validators: []validator.Int64{
					int64validator.OneOf(12, 24, 36),
				},
				PlanModifiers: []planmodifier.Int64{
					int64planmodifier.UseStateForUnknown(),
					int64planmodifier.RequiresReplace(),
				},
			},
			"remark": schema.StringAttribute{
				Description: "A free-text remark recorded against the order. Fixed at order time; changing it replaces the block.",
				Optional:    true,
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
					stringplanmodifier.RequiresReplace(),
				},
			},
			"contract_end_date": schema.StringAttribute{
				Description: "The end date of the block's contract. Empty until the block is purchased.",
				Computed:    true,
			},
			"create_date": schema.StringAttribute{
				Description: "The date the block was ordered.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"created_by": schema.StringAttribute{
				Description: "The user who ordered the block.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"locked": schema.BoolAttribute{
				Description: "Whether the block is locked by a user.",
				Computed:    true,
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"admin_locked": schema.BoolAttribute{
				Description: "Whether the block is locked by an administrator.",
				Computed:    true,
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"order_approval_status": schema.StringAttribute{
				Description: "The approval status of the most recent approval request for the block, if any.",
				Computed:    true,
			},
			"provisioning_status": schema.StringAttribute{
				Description: "The provisioning status of the block (e.g. CONFIGURED, LIVE).",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"resource_tags": schema.MapAttribute{
				Description: "Resource tags for the block.",
				Optional:    true,
				ElementType: types.StringType,
				PlanModifiers: []planmodifier.Map{
					mapplanmodifier.UseStateForUnknown(),
				},
			},
		},
	}
}

// Create a new resource.
func (r *ipAddressResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan ipAddressResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	createReq := &megaport.CreateIPAddressRequest{
		Name:       plan.ProductName.ValueString(),
		MetroID:    int(plan.MetroID.ValueInt64()),
		IPFamily:   plan.IPFamily.ValueString(),
		MaskLength: int(plan.MaskLength.ValueInt64()),
	}
	if !plan.ContractTermMonths.IsNull() && !plan.ContractTermMonths.IsUnknown() {
		createReq.Term = int(plan.ContractTermMonths.ValueInt64())
	}
	if !plan.AutoRenewTerm.IsNull() && !plan.AutoRenewTerm.IsUnknown() {
		createReq.AutoRenewTerm = megaport.PtrTo(plan.AutoRenewTerm.ValueBool())
	}
	if !plan.ServiceLevelReference.IsNull() && !plan.ServiceLevelReference.IsUnknown() {
		createReq.ServiceLevelReference = plan.ServiceLevelReference.ValueString()
	}
	if !plan.Purpose.IsNull() && !plan.Purpose.IsUnknown() {
		createReq.Purpose = plan.Purpose.ValueString()
	}
	if !plan.ProjectedUtilizationMonths.IsNull() && !plan.ProjectedUtilizationMonths.IsUnknown() {
		createReq.ProjectedUtilizationMonths = int(plan.ProjectedUtilizationMonths.ValueInt64())
	}
	if !plan.Remark.IsNull() && !plan.Remark.IsUnknown() {
		createReq.Remark = plan.Remark.ValueString()
	}
	if !plan.ResourceTags.IsNull() {
		tags, err := toResourceTagSlice(ctx, plan.ResourceTags)
		if err != nil {
			resp.Diagnostics.AddError("Error converting resource tags", err.Error())
			return
		}
		createReq.ResourceTags = tags
	}

	tflog.Debug(ctx, "Creating IP Address", map[string]interface{}{
		"product_name": plan.ProductName.ValueString(),
		"metro_id":     plan.MetroID.ValueInt64(),
		"ip_family":    plan.IPFamily.ValueString(),
		"mask_length":  plan.MaskLength.ValueInt64(),
	})

	// CreateIPAddress registers the block in DESIGN. Validate the order
	// (surfaces pricing/config issues before charging the account), then submit
	// the purchase, and wait for the block to be allocated a network.
	created, err := r.client.IPAddressService.CreateIPAddress(ctx, createReq)
	if err != nil {
		resp.Diagnostics.AddError(
			"Error creating IP Address",
			"Could not create IP Address with name "+plan.ProductName.ValueString()+": "+err.Error(),
		)
		return
	}
	createdUID := created.ProductUID

	// Save the UID now so a failure in validate, buy or the wait leaves a tracked
	// (tainted) resource rather than an orphan the next apply would duplicate.
	if !saveCreatedUID(ctx, resp, "IP Address", plan.ProductName.ValueString(), createdUID, nil) {
		return
	}

	if err := r.client.IPAddressService.ValidateIPAddressOrder(ctx, createdUID); err != nil {
		resp.Diagnostics.AddError(
			"Error validating IP Address order",
			"Could not validate IP Address order for "+createdUID+": "+err.Error(),
		)
		return
	}

	_, err = r.client.IPAddressService.BuyIPAddress(ctx, &megaport.BuyIPAddressRequest{ProductUID: createdUID})
	if err != nil {
		// A managed account with partner approval turned on holds the order:
		// the block stays in DESIGN. Record it in state with a warning so the
		// user can track it; a later refresh picks up the live state once approved.
		if errors.Is(err, megaport.ErrIPAddressBuyPendingApproval) {
			resp.Diagnostics.AddWarning(
				"IP Address order pending approval",
				"The IP Address order for "+createdUID+" is held for partner approval and is not yet provisioned. "+
					"It becomes active once approved; run terraform apply again after approval to pick up the assigned network.",
			)
			design, getErr := r.client.IPAddressService.GetIPAddress(ctx, createdUID)
			if getErr != nil {
				resp.Diagnostics.AddError("Error reading pending IP Address", getErr.Error())
				return
			}
			resp.Diagnostics.Append(plan.fromAPIIPAddress(design)...)
			if resp.Diagnostics.HasError() {
				return
			}
			resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
			return
		}
		resp.Diagnostics.AddError(
			"Error purchasing IP Address",
			"Could not purchase IP Address order for "+createdUID+": "+err.Error(),
		)
		return
	}

	addr, err := r.waitForIPAddressAllocated(ctx, createdUID)
	if !saveCreatedUID(ctx, resp, "IP Address", plan.ProductName.ValueString(), createdUID, err) {
		return
	}

	resp.Diagnostics.Append(plan.fromAPIIPAddress(addr)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

// waitForIPAddressAllocated polls the block until it reaches CONFIGURED/LIVE
// with a network allocated, or returns an error on timeout, terminal state, or
// context cancellation.
func (r *ipAddressResource) waitForIPAddressAllocated(ctx context.Context, productUID string) (*megaport.IPAddress, error) {
	const pollInterval = 10 * time.Second

	pollCtx, cancel := context.WithTimeout(ctx, waitForTime)
	defer cancel()

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	var lastStatus string
	for {
		addr, err := r.client.IPAddressService.GetIPAddress(pollCtx, productUID)
		if err != nil {
			return nil, fmt.Errorf("polling IP Address %s: %w", productUID, err)
		}
		lastStatus = addr.ProvisioningStatus
		for _, ready := range megaport.SERVICE_STATE_READY {
			if lastStatus == ready && addr.IPNetwork != "" {
				return addr, nil
			}
		}
		if lastStatus == megaport.STATUS_DECOMMISSIONED || lastStatus == megaport.STATUS_CANCELLED {
			return nil, fmt.Errorf("IP Address %s reached terminal state %q before provisioning", productUID, lastStatus)
		}

		select {
		case <-pollCtx.Done():
			return nil, fmt.Errorf("IP Address %s did not reach CONFIGURED/LIVE with a network within %s (last status %q)", productUID, waitForTime, lastStatus)
		case <-ticker.C:
		}
	}
}

// Read resource information.
func (r *ipAddressResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state ipAddressResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	productUID := state.ProductUID.ValueString()

	addr, err := r.client.IPAddressService.GetIPAddress(ctx, productUID)
	if err != nil {
		if mpErr, ok := err.(*megaport.ErrorResponse); ok {
			if mpErr.Response.StatusCode == http.StatusNotFound ||
				(mpErr.Response.StatusCode == http.StatusBadRequest && strings.Contains(mpErr.Message, "Could not find a service with UID")) {
				resp.State.RemoveResource(ctx)
				return
			}
		}
		resp.Diagnostics.AddError(
			"Error Reading IP Address",
			"Could not read IP Address with ID "+productUID+": "+err.Error(),
		)
		return
	}

	if addr.ProvisioningStatus == megaport.STATUS_DECOMMISSIONED || addr.ProvisioningStatus == megaport.STATUS_CANCELLED {
		resp.State.RemoveResource(ctx)
		return
	}

	resp.Diagnostics.Append(state.fromAPIIPAddress(addr)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

// Update the resource.
// buildUpdateIPAddressRequest assembles the update body from the plan and state.
// The API update takes the whole resource. The immutable fields (metro, family,
// mask) are RequiresReplace, so they arrive here only as unchanged values and
// just echo the current config.
//
// purpose, remark and projected_utilization_months are also RequiresReplace, so
// the plan always carries the block's current values. They are resent because a
// DESIGN block (one awaiting partner approval) clears any of them that are
// omitted; an ordered block accepts them unchanged. Term is sent only when the
// contract term actually changed: contract_term_months is computed, so the plan
// always carries a value, and sending the current term back on an unrelated
// update such as a rename would restart the contract.
func buildUpdateIPAddressRequest(ctx context.Context, plan, state ipAddressResourceModel) (*megaport.UpdateIPAddressRequest, error) {
	updateReq := &megaport.UpdateIPAddressRequest{
		ProductUID: state.ProductUID.ValueString(),
		Name:       plan.ProductName.ValueString(),
		MetroID:    int(plan.MetroID.ValueInt64()),
		IPFamily:   plan.IPFamily.ValueString(),
		MaskLength: int(plan.MaskLength.ValueInt64()),
	}
	if !plan.AutoRenewTerm.IsNull() && !plan.AutoRenewTerm.IsUnknown() {
		updateReq.AutoRenewTerm = megaport.PtrTo(plan.AutoRenewTerm.ValueBool())
	}
	if !plan.ServiceLevelReference.IsNull() && !plan.ServiceLevelReference.IsUnknown() {
		updateReq.ServiceLevelReference = megaport.PtrTo(plan.ServiceLevelReference.ValueString())
	}
	if !plan.Purpose.IsNull() && !plan.Purpose.IsUnknown() {
		updateReq.Purpose = plan.Purpose.ValueString()
	}
	if !plan.Remark.IsNull() && !plan.Remark.IsUnknown() {
		updateReq.Remark = plan.Remark.ValueString()
	}
	if !plan.ProjectedUtilizationMonths.IsNull() && !plan.ProjectedUtilizationMonths.IsUnknown() {
		updateReq.ProjectedUtilizationMonths = int(plan.ProjectedUtilizationMonths.ValueInt64())
	}
	if !plan.ContractTermMonths.Equal(state.ContractTermMonths) &&
		!plan.ContractTermMonths.IsNull() && !plan.ContractTermMonths.IsUnknown() {
		updateReq.Term = megaport.PtrTo(int(plan.ContractTermMonths.ValueInt64()))
	}

	// The API replaces the block's tags with what's sent, and both an omitted
	// and an empty list clear them. Send the plan's tags, or an empty slice when
	// the user removed them all.
	if plan.ResourceTags.IsNull() {
		updateReq.ResourceTags = []megaport.ResourceTag{}
	} else {
		tags, err := toResourceTagSlice(ctx, plan.ResourceTags)
		if err != nil {
			return nil, err
		}
		updateReq.ResourceTags = tags
	}
	return updateReq, nil
}

func (r *ipAddressResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state ipAddressResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	productUID := state.ProductUID.ValueString()

	updateReq, err := buildUpdateIPAddressRequest(ctx, plan, state)
	if err != nil {
		resp.Diagnostics.AddError("Error converting resource tags", err.Error())
		return
	}

	if _, err := r.client.IPAddressService.UpdateIPAddress(ctx, updateReq); err != nil {
		resp.Diagnostics.AddError(
			"Error Updating IP Address",
			"Could not update IP Address with ID "+productUID+": "+err.Error(),
		)
		return
	}

	addr, err := r.client.IPAddressService.GetIPAddress(ctx, productUID)
	if err != nil {
		resp.Diagnostics.AddError(
			"Error Reading IP Address",
			"Could not read IP Address with ID "+productUID+": "+err.Error(),
		)
		return
	}

	resp.Diagnostics.Append(plan.fromAPIIPAddress(addr)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

// Delete the resource.
func (r *ipAddressResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state ipAddressResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	productUID := state.ProductUID.ValueString()

	// DeleteIPAddress inspects ProvisioningStatus and routes DESIGN-state
	// records to the design-only DELETE and provisioned records through
	// CANCEL_NOW. Relying on the SDK routing keeps the provider correct even if
	// a create failed mid-way and left the record in DESIGN.
	if err := r.client.IPAddressService.DeleteIPAddress(ctx, productUID); err != nil {
		resp.Diagnostics.AddError(
			"Error Deleting IP Address",
			"Could not delete IP Address with ID "+productUID+": "+err.Error(),
		)
		return
	}
}

// Configure adds the provider configured client to the resource.
func (r *ipAddressResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}

	data, ok := req.ProviderData.(*megaportProviderData)
	if !ok {
		resp.Diagnostics.AddError(
			"Unexpected Provider Data Type",
			fmt.Sprintf("Expected *megaportProviderData, got: %T. Please report this issue to the provider developers.", req.ProviderData),
		)
		return
	}

	r.client = data.client
}

func (r *ipAddressResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("product_uid"), req, resp)
}

// ModifyPlan rejects a mask length that isn't valid for the chosen IP family at
// plan time, rather than waiting for the order to be rejected on apply. IPV4
// blocks use a /24 to /30 mask; IPV6 blocks use /48, /56, /60 or /64. Fields
// that are unknown (e.g. driven by another resource) or absent are left to the
// server to validate.
func (r *ipAddressResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return // destroy
	}

	var plan ipAddressResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if plan.IPFamily.IsUnknown() || plan.IPFamily.IsNull() ||
		plan.MaskLength.IsUnknown() || plan.MaskLength.IsNull() {
		return
	}

	family := plan.IPFamily.ValueString()
	mask := plan.MaskLength.ValueInt64()

	var valid bool
	switch family {
	case megaport.IPAddressFamilyIPv4:
		valid = mask >= 24 && mask <= 30
	case megaport.IPAddressFamilyIPv6:
		valid = slices.Contains([]int64{48, 56, 60, 64}, mask)
	default:
		return // an unknown family is already caught by the schema validator
	}

	if !valid {
		resp.Diagnostics.AddAttributeError(
			path.Root("mask_length"),
			"Invalid mask length for IP family",
			fmt.Sprintf("mask_length %d is not valid for %s. IPV4 allows a /24 to /30 mask; IPV6 allows /48, /56, /60 or /64.", mask, family),
		)
	}
}
