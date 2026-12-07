package provider

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	megaport "github.com/megaport/megaportgo"
)

// Ensure the implementation satisfies the expected interfaces.
var (
	_ resource.Resource                = &ixResource{}
	_ resource.ResourceWithConfigure   = &ixResource{}
	_ resource.ResourceWithImportState = &ixResource{}
	_ resource.ResourceWithModifyPlan  = &ixResource{}

	interfaceAttrTypes = map[string]attr.Type{
		"demarcation":   types.StringType,
		"loa_template":  types.StringType,
		"media":         types.StringType,
		"port_speed":    types.Int64Type,
		"resource_name": types.StringType,
		"resource_type": types.StringType,
		"up":            types.Int64Type,
		"shutdown":      types.BoolType,
	}

	// BGP Connection object attributes
	bgpConnectionAttrTypes = map[string]attr.Type{
		"asn":                 types.Int64Type,
		"customer_asn":        types.Int64Type,
		"customer_ip_address": types.StringType,
		"isp_asn":             types.Int64Type,
		"isp_ip_address":      types.StringType,
		"ix_peer_policy":      types.StringType,
		"max_prefixes":        types.Int64Type,
		"resource_name":       types.StringType,
		"resource_type":       types.StringType,
	}

	// IP Address object attributes
	ipAddressAttrTypes = map[string]attr.Type{
		"address":       types.StringType,
		"resource_name": types.StringType,
		"resource_type": types.StringType,
		"version":       types.Int64Type,
		"reverse_dns":   types.StringType,
	}

	// VPLS Interface object attributes
	vplsInterfaceAttrTypes = map[string]attr.Type{
		"mac_address":     types.StringType,
		"rate_limit_mbps": types.Int64Type,
		"resource_name":   types.StringType,
		"resource_type":   types.StringType,
		"vlan":            types.Int64Type,
		"shutdown":        types.BoolType,
	}

	// Resources object attributes
	resourcesAttrTypes = map[string]attr.Type{
		"interface":       types.ObjectType{AttrTypes: interfaceAttrTypes},
		"bgp_connections": types.ListType{ElemType: types.ObjectType{AttrTypes: bgpConnectionAttrTypes}},
		"ip_addresses":    types.ListType{ElemType: types.ObjectType{AttrTypes: ipAddressAttrTypes}},
		"vpls_interface":  types.ObjectType{AttrTypes: vplsInterfaceAttrTypes},
	}
)

// ixResourceModel maps the resource schema data.
type ixResourceModel struct {
	RequestedProductUID types.String `tfsdk:"requested_product_uid"`
	ProductUID          types.String `tfsdk:"product_uid"`
	ProductID           types.Int64  `tfsdk:"product_id"`
	ProductName         types.String `tfsdk:"product_name"`
	NetworkServiceType  types.String `tfsdk:"network_service_type"`
	ASN                 types.Int64  `tfsdk:"asn"`
	MACAddress          types.String `tfsdk:"mac_address"`
	RateLimit           types.Int64  `tfsdk:"rate_limit"`
	VLAN                types.Int64  `tfsdk:"vlan"`
	Shutdown            types.Bool   `tfsdk:"shutdown"`
	PromoCode           types.String `tfsdk:"promo_code"`
	CostCentre          types.String `tfsdk:"cost_centre"`
	PublicGraph         types.Bool   `tfsdk:"public_graph"`
	ReverseDNS          types.String `tfsdk:"reverse_dns"`
	ProvisioningStatus  types.String `tfsdk:"provisioning_status"`
	CreateDate          types.String `tfsdk:"create_date"`
	Term                types.Int64  `tfsdk:"term"`
	LocationID          types.Int64  `tfsdk:"location_id"`
	AttributeTags       types.Map    `tfsdk:"attribute_tags"`
	DeployDate          types.String `tfsdk:"deploy_date"`
	SecondaryName       types.String `tfsdk:"secondary_name"`
	IXPeerMacro         types.String `tfsdk:"ix_peer_macro"`
	UsageAlgorithm      types.String `tfsdk:"usage_algorithm"`

	Resources types.Object `tfsdk:"resources"`
}

type ixResourcesModel struct {
	Interface      types.Object `tfsdk:"interface"`
	BGPConnections types.List   `tfsdk:"bgp_connections"`
	IPAddresses    types.List   `tfsdk:"ip_addresses"`
	VPLSInterface  types.Object `tfsdk:"vpls_interface"`
}

type ixInterfaceModel struct {
	Demarcation  types.String `tfsdk:"demarcation"`
	LOATemplate  types.String `tfsdk:"loa_template"`
	Media        types.String `tfsdk:"media"`
	PortSpeed    types.Int64  `tfsdk:"port_speed"`
	ResourceName types.String `tfsdk:"resource_name"`
	ResourceType types.String `tfsdk:"resource_type"`
	Up           types.Int64  `tfsdk:"up"`
	Shutdown     types.Bool   `tfsdk:"shutdown"`
}

type ixBGPConnectionModel struct {
	ASN               types.Int64  `tfsdk:"asn"`
	CustomerASN       types.Int64  `tfsdk:"customer_asn"`
	CustomerIPAddress types.String `tfsdk:"customer_ip_address"`
	ISPASN            types.Int64  `tfsdk:"isp_asn"`
	ISPIPAddress      types.String `tfsdk:"isp_ip_address"`
	IXPeerPolicy      types.String `tfsdk:"ix_peer_policy"`
	MaxPrefixes       types.Int64  `tfsdk:"max_prefixes"`
	ResourceName      types.String `tfsdk:"resource_name"`
	ResourceType      types.String `tfsdk:"resource_type"`
}

type ixIPAddressModel struct {
	Address      types.String `tfsdk:"address"`
	ResourceName types.String `tfsdk:"resource_name"`
	ResourceType types.String `tfsdk:"resource_type"`
	Version      types.Int64  `tfsdk:"version"`
	ReverseDNS   types.String `tfsdk:"reverse_dns"`
}

type ixVPLSInterfaceModel struct {
	MACAddress    types.String `tfsdk:"mac_address"`
	RateLimitMbps types.Int64  `tfsdk:"rate_limit_mbps"`
	ResourceName  types.String `tfsdk:"resource_name"`
	ResourceType  types.String `tfsdk:"resource_type"`
	VLAN          types.Int64  `tfsdk:"vlan"`
	Shutdown      types.Bool   `tfsdk:"shutdown"`
}

// fromAPI maps the API IX response to the resource schema.
func (orm *ixResourceModel) fromAPI(ctx context.Context, ix *megaport.IX) {
	// Map basic fields
	orm.ProductUID = types.StringValue(ix.ProductUID)
	orm.ProductID = types.Int64Value(int64(ix.ProductID))
	orm.ProductName = types.StringValue(ix.ProductName)
	orm.NetworkServiceType = types.StringValue(ix.NetworkServiceType)
	orm.ASN = types.Int64Value(int64(ix.ASN))
	orm.MACAddress = readBack(orm.MACAddress, ix.MACAddress, strings.EqualFold)
	orm.RateLimit = types.Int64Value(int64(ix.RateLimit))
	orm.VLAN = types.Int64Value(int64(ix.VLAN))
	orm.Shutdown = types.BoolValue(ix.Shutdown)
	orm.CostCentre = types.StringValue(ix.CostCentre)
	orm.PublicGraph = types.BoolValue(ix.PublicGraph)
	orm.ReverseDNS = readBack(orm.ReverseDNS, ix.ReverseDNS, sameReverseDNS)
	orm.ProvisioningStatus = types.StringValue(ix.ProvisioningStatus)
	orm.Term = types.Int64Value(int64(ix.Term))
	orm.LocationID = types.Int64Value(int64(ix.LocationID))
	orm.SecondaryName = types.StringValue(ix.SecondaryName)
	orm.IXPeerMacro = types.StringValue(ix.IXPeerMacro)
	orm.UsageAlgorithm = types.StringValue(ix.UsageAlgorithm)

	// Handle dates
	if ix.CreateDate != nil {
		orm.CreateDate = types.StringValue(ix.CreateDate.Format(time.RFC3339))
	} else {
		orm.CreateDate = types.StringNull()
	}

	if ix.DeployDate != nil {
		orm.DeployDate = types.StringValue(ix.DeployDate.Format(time.RFC3339))
	} else {
		orm.DeployDate = types.StringNull()
	}

	// Build a resources model
	res := &ixResourcesModel{}

	// Interface
	if ix.Resources.Interface.ResourceType != "" {
		iface := &ixInterfaceModel{
			Demarcation:  types.StringValue(ix.Resources.Interface.Demarcation),
			LOATemplate:  types.StringValue(ix.Resources.Interface.LOATemplate),
			Media:        types.StringValue(ix.Resources.Interface.Media),
			PortSpeed:    types.Int64Value(int64(ix.Resources.Interface.PortSpeed)),
			ResourceName: types.StringValue(ix.Resources.Interface.ResourceName),
			ResourceType: types.StringValue(ix.Resources.Interface.ResourceType),
			Up:           types.Int64Value(int64(ix.Resources.Interface.Up)),
			Shutdown:     types.BoolValue(ix.Resources.Interface.Shutdown),
		}
		ifObj, diags := types.ObjectValueFrom(ctx, interfaceAttrTypes, iface)
		if diags.HasError() {
			res.Interface = types.ObjectNull(interfaceAttrTypes)
		} else {
			res.Interface = ifObj
		}
	} else {
		res.Interface = types.ObjectNull(interfaceAttrTypes)
	}

	// BGP Connections
	if len(ix.Resources.BGPConnections) > 0 {
		bgpModels := make([]ixBGPConnectionModel, 0, len(ix.Resources.BGPConnections))
		for _, conn := range ix.Resources.BGPConnections {
			bgpModels = append(bgpModels, ixBGPConnectionModel{
				ASN:               types.Int64Value(int64(conn.ASN)),
				CustomerASN:       types.Int64Value(int64(conn.CustomerASN)),
				CustomerIPAddress: types.StringValue(conn.CustomerIPAddress),
				ISPASN:            types.Int64Value(int64(conn.ISPASN)),
				ISPIPAddress:      types.StringValue(conn.ISPIPAddress),
				IXPeerPolicy:      types.StringValue(conn.IXPeerPolicy),
				MaxPrefixes:       types.Int64Value(int64(conn.MaxPrefixes)),
				ResourceName:      types.StringValue(conn.ResourceName),
				ResourceType:      types.StringValue(conn.ResourceType),
			})
		}
		bgpList, diags := types.ListValueFrom(ctx, types.ObjectType{AttrTypes: bgpConnectionAttrTypes}, bgpModels)
		if diags.HasError() {
			res.BGPConnections = types.ListNull(types.ObjectType{AttrTypes: bgpConnectionAttrTypes})
		} else {
			res.BGPConnections = bgpList
		}
	} else {
		res.BGPConnections = types.ListNull(types.ObjectType{AttrTypes: bgpConnectionAttrTypes})
	}

	// IP Addresses
	if len(ix.Resources.IPAddresses) > 0 {
		ipModels := make([]ixIPAddressModel, 0, len(ix.Resources.IPAddresses))
		for _, addr := range ix.Resources.IPAddresses {
			ipModels = append(ipModels, ixIPAddressModel{
				Address:      types.StringValue(addr.Address),
				ResourceName: types.StringValue(addr.ResourceName),
				ResourceType: types.StringValue(addr.ResourceType),
				Version:      types.Int64Value(int64(addr.Version)),
				ReverseDNS:   types.StringValue(addr.ReverseDNS),
			})
		}
		ipList, diags := types.ListValueFrom(ctx, types.ObjectType{AttrTypes: ipAddressAttrTypes}, ipModels)
		if diags.HasError() {
			res.IPAddresses = types.ListNull(types.ObjectType{AttrTypes: ipAddressAttrTypes})
		} else {
			res.IPAddresses = ipList
		}
	} else {
		res.IPAddresses = types.ListNull(types.ObjectType{AttrTypes: ipAddressAttrTypes})
	}

	// VPLS Interface
	if ix.Resources.VPLSInterface.ResourceType != "" {
		vpls := &ixVPLSInterfaceModel{
			MACAddress:    types.StringValue(ix.Resources.VPLSInterface.MACAddress),
			RateLimitMbps: types.Int64Value(int64(ix.Resources.VPLSInterface.RateLimitMbps)),
			ResourceName:  types.StringValue(ix.Resources.VPLSInterface.ResourceName),
			ResourceType:  types.StringValue(ix.Resources.VPLSInterface.ResourceType),
			VLAN:          types.Int64Value(int64(ix.Resources.VPLSInterface.VLAN)),
			Shutdown:      types.BoolValue(ix.Resources.VPLSInterface.Shutdown),
		}
		vplsObj, diags := types.ObjectValueFrom(ctx, vplsInterfaceAttrTypes, vpls)
		if diags.HasError() {
			res.VPLSInterface = types.ObjectNull(vplsInterfaceAttrTypes)
		} else {
			res.VPLSInterface = vplsObj
		}
	} else {
		res.VPLSInterface = types.ObjectNull(vplsInterfaceAttrTypes)
	}

	// Convert ixResourcesModel to a Terraform object
	resObj, diags := types.ObjectValueFrom(ctx, resourcesAttrTypes, res)
	if diags.HasError() {
		orm.Resources = types.ObjectNull(resourcesAttrTypes)
	} else {
		orm.Resources = resObj
	}
}

// readBack keeps the current value when the API returns the same value in
// another form. The API lowercases the MAC and adds a trailing dot to reverse DNS.
func readBack(current types.String, api string, same func(a, b string) bool) types.String {
	if !current.IsNull() && !current.IsUnknown() && same(current.ValueString(), api) {
		return current
	}
	return types.StringValue(api)
}

func sameReverseDNS(a, b string) bool {
	return strings.EqualFold(strings.TrimSuffix(a, "."), strings.TrimSuffix(b, "."))
}

// addSettingChanges adds cost_centre, public_graph, and reverse_dns to req
// where the plan sets a value that current does not have.
func (orm *ixResourceModel) addSettingChanges(req *megaport.UpdateIXRequest, current *ixResourceModel) bool {
	changed := false
	if !orm.CostCentre.IsUnknown() && !orm.CostCentre.Equal(current.CostCentre) {
		req.CostCentre = megaport.PtrTo(orm.CostCentre.ValueString())
		changed = true
	}
	if !orm.PublicGraph.IsUnknown() && !orm.PublicGraph.Equal(current.PublicGraph) {
		req.PublicGraph = megaport.PtrTo(orm.PublicGraph.ValueBool())
		changed = true
	}
	if !orm.ReverseDNS.IsUnknown() && !sameReverseDNS(orm.ReverseDNS.ValueString(), current.ReverseDNS.ValueString()) {
		req.ReverseDns = megaport.PtrTo(orm.ReverseDNS.ValueString())
		changed = true
	}
	return changed
}

// NewIXResource is a helper function to simplify the provider implementation.
func NewIXResource() resource.Resource {
	return &ixResource{}
}

// ixResource is the resource implementation.
type ixResource struct {
	client *megaport.Client
}

// Metadata returns the resource type name.
func (r *ixResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_ix"
}

// Schema defines the schema for the resource.
func (r *ixResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages a Megaport Internet Exchange (IX).",
		Attributes: map[string]schema.Attribute{
			"requested_product_uid": schema.StringAttribute{
				Description: "UID identifier of the product to attach the IX to.",
				Required:    true,
			},
			"product_uid": schema.StringAttribute{
				Description: "UID identifier of the IX product.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"product_id": schema.Int64Attribute{
				Description: "Numeric ID of the IX product.",
				Computed:    true,
				PlanModifiers: []planmodifier.Int64{
					int64planmodifier.UseStateForUnknown(),
				},
			},
			"product_name": schema.StringAttribute{
				Description: "Name of the IX.",
				Required:    true,
			},
			"network_service_type": schema.StringAttribute{
				Description: "The type of IX service, e.g., 'Los Angeles IX', 'Sydney IX'.",
				Required:    true,
			},
			"asn": schema.Int64Attribute{
				Description: "The ASN (Autonomous System Number) for the IX connection.",
				Optional:    true,
				Computed:    true,
				PlanModifiers: []planmodifier.Int64{
					int64planmodifier.UseStateForUnknown(),
				},
			},
			"mac_address": schema.StringAttribute{
				Description: "The MAC address for the IX interface.",
				Required:    true,
			},
			"rate_limit": schema.Int64Attribute{
				Description: "The rate limit in Mbps for the IX connection.",
				Required:    true,
			},
			"vlan": schema.Int64Attribute{
				Description: "The VLAN ID for the IX connection.",
				Required:    true,
			},
			"shutdown": schema.BoolAttribute{
				Description: "Whether the IX connection is shut down. Default is false.",
				Optional:    true,
				Computed:    true,
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseNonNullStateForUnknown(),
				},
			},
			"promo_code": schema.StringAttribute{
				Description: "Promo code to apply to the IX.",
				Optional:    true,
			},
			"cost_centre": schema.StringAttribute{
				Description: "Cost centre for invoicing purposes.",
				Optional:    true,
				Computed:    true,
				Validators: []validator.String{
					stringvalidator.LengthAtMost(255),
				},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseNonNullStateForUnknown(),
				},
			},
			"public_graph": schema.BoolAttribute{
				Description: "Whether the IX usage statistics are publicly viewable.",
				Optional:    true,
				Computed:    true,
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"reverse_dns": schema.StringAttribute{
				Description: "Custom hostname for your IP address. Leave it unset on create to use the Megaport default, which follows the ASN.",
				Optional:    true,
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseNonNullStateForUnknown(),
				},
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
				},
			},
			"provisioning_status": schema.StringAttribute{
				Description: "The provisioning status of the IX. This field represents the current state (e.g., CONFIGURED, LIVE, DECOMMISSIONED) and may transition through multiple states during the IX lifecycle. During import, this field will populate from the API and may show as changing from unknown to its actual value on first apply - this is expected behavior.",
				Computed:    true,
			},
			"create_date": schema.StringAttribute{
				Description: "The date the IX was created. This timestamp is set by the Megaport API at creation time. During import, this field may show as changing from unknown to its actual value - this is expected behavior.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"term": schema.Int64Attribute{
				Description: "The term of the IX in months.",
				Computed:    true,
				PlanModifiers: []planmodifier.Int64{
					int64planmodifier.UseStateForUnknown(),
				},
			},
			"location_id": schema.Int64Attribute{
				Description: "The ID of the location where the IX is provisioned.",
				Computed:    true,
				PlanModifiers: []planmodifier.Int64{
					int64planmodifier.UseStateForUnknown(),
				},
			},
			"attribute_tags": schema.MapAttribute{
				Description: "Attribute tags associated with the IX.",
				Optional:    true,
				ElementType: types.StringType,
			},
			"deploy_date": schema.StringAttribute{
				Description: "The date the IX was deployed.",
				Computed:    true,
			},
			"secondary_name": schema.StringAttribute{
				Description: "Secondary name for the IX.",
				Computed:    true,
			},
			"ix_peer_macro": schema.StringAttribute{
				Description: "IX peer macro configuration.",
				Computed:    true,
			},
			"usage_algorithm": schema.StringAttribute{
				Description: "Usage algorithm for the IX.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"resources": schema.SingleNestedAttribute{
				Description: "Resources associated with the IX.",
				Computed:    true,
				Attributes: map[string]schema.Attribute{
					"interface": schema.SingleNestedAttribute{
						Description: "Interface details for the IX.",
						Computed:    true,
						Attributes: map[string]schema.Attribute{
							"demarcation": schema.StringAttribute{
								Description: "Demarcation point for the interface.",
								Computed:    true,
							},
							"loa_template": schema.StringAttribute{
								Description: "LOA template for the interface.",
								Computed:    true,
							},
							"media": schema.StringAttribute{
								Description: "Media type for the interface.",
								Computed:    true,
							},
							"port_speed": schema.Int64Attribute{
								Description: "Port speed in Mbps.",
								Computed:    true,
							},
							"resource_name": schema.StringAttribute{
								Description: "Resource name.",
								Computed:    true,
							},
							"resource_type": schema.StringAttribute{
								Description: "Resource type.",
								Computed:    true,
							},
							"up": schema.Int64Attribute{
								Description: "Interface up status.",
								Computed:    true,
							},
							"shutdown": schema.BoolAttribute{
								Description: "Whether the interface is shut down.",
								Computed:    true,
							},
						},
					},
					"bgp_connections": schema.ListNestedAttribute{
						Description: "BGP connections for the IX.",
						Computed:    true,
						NestedObject: schema.NestedAttributeObject{
							Attributes: map[string]schema.Attribute{
								"asn": schema.Int64Attribute{
									Description: "ASN for the BGP connection.",
									Computed:    true,
								},
								"customer_asn": schema.Int64Attribute{
									Description: "Customer ASN for the BGP connection.",
									Computed:    true,
								},
								"customer_ip_address": schema.StringAttribute{
									Description: "Customer IP address for the BGP connection.",
									Computed:    true,
								},
								"isp_asn": schema.Int64Attribute{
									Description: "ISP ASN for the BGP connection.",
									Computed:    true,
								},
								"isp_ip_address": schema.StringAttribute{
									Description: "ISP IP address for the BGP connection.",
									Computed:    true,
								},
								"ix_peer_policy": schema.StringAttribute{
									Description: "IX peer policy.",
									Computed:    true,
								},
								"max_prefixes": schema.Int64Attribute{
									Description: "Maximum prefixes.",
									Computed:    true,
								},
								"resource_name": schema.StringAttribute{
									Description: "Resource name.",
									Computed:    true,
								},
								"resource_type": schema.StringAttribute{
									Description: "Resource type.",
									Computed:    true,
								},
							},
						},
					},
					"ip_addresses": schema.ListNestedAttribute{
						Description: "IP addresses for the IX.",
						Computed:    true,
						NestedObject: schema.NestedAttributeObject{
							Attributes: map[string]schema.Attribute{
								"address": schema.StringAttribute{
									Description: "IP address.",
									Computed:    true,
								},
								"resource_name": schema.StringAttribute{
									Description: "Resource name.",
									Computed:    true,
								},
								"resource_type": schema.StringAttribute{
									Description: "Resource type.",
									Computed:    true,
								},
								"version": schema.Int64Attribute{
									Description: "IP version (4 or 6).",
									Computed:    true,
								},
								"reverse_dns": schema.StringAttribute{
									Description: "Reverse DNS for this IP address.",
									Computed:    true,
								},
							},
						},
					},
					"vpls_interface": schema.SingleNestedAttribute{
						Description: "VPLS interface details for the IX.",
						Computed:    true,
						Attributes: map[string]schema.Attribute{
							"mac_address": schema.StringAttribute{
								Description: "MAC address for the VPLS interface.",
								Computed:    true,
							},
							"rate_limit_mbps": schema.Int64Attribute{
								Description: "Rate limit in Mbps for the VPLS interface.",
								Computed:    true,
							},
							"resource_name": schema.StringAttribute{
								Description: "Resource name.",
								Computed:    true,
							},
							"resource_type": schema.StringAttribute{
								Description: "Resource type.",
								Computed:    true,
							},
							"vlan": schema.Int64Attribute{
								Description: "VLAN ID for the VPLS interface.",
								Computed:    true,
							},
							"shutdown": schema.BoolAttribute{
								Description: "Whether the VPLS interface is shut down.",
								Computed:    true,
							},
						},
					},
				},
			},
		},
	}
}

// Create a new resource.
func (r *ixResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	// Retrieve values from plan
	var plan ixResourceModel
	diags := req.Plan.Get(ctx, &plan)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Generate API request body from plan
	buyReq := &megaport.BuyIXRequest{
		ProductUID:         plan.RequestedProductUID.ValueString(),
		Name:               plan.ProductName.ValueString(),
		NetworkServiceType: plan.NetworkServiceType.ValueString(),
		ASN:                int(plan.ASN.ValueInt64()),
		MACAddress:         plan.MACAddress.ValueString(),
		RateLimit:          int(plan.RateLimit.ValueInt64()),
		VLAN:               int(plan.VLAN.ValueInt64()),
		Shutdown:           plan.Shutdown.ValueBool(),
		PromoCode:          plan.PromoCode.ValueString(),
		WaitForProvision:   true,
		WaitForTime:        waitForTime,
	}

	// Create the IX
	ixResp, err := r.client.IXService.BuyIX(ctx, buyReq)
	if err != nil && ixResp == nil {
		resp.Diagnostics.AddError(
			"Error creating IX",
			"Could not create IX, unexpected error: "+err.Error(),
		)
		return
	}

	createdID := ixResp.TechnicalServiceUID
	// Save the product UID now, so Read does not need to look it up after a failed create.
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("requested_product_uid"), plan.RequestedProductUID)...)
	if !saveCreatedUID(ctx, resp, "IX", plan.ProductName.ValueString(), createdID, err) {
		return
	}

	// Get the created IX
	ix, err := r.client.IXService.GetIX(ctx, createdID)
	if err != nil {
		resp.Diagnostics.AddError(
			"Error reading IX",
			"Could not read IX after creation, unexpected error: "+err.Error(),
		)
		return
	}

	// The SDK buy request cannot carry these settings, so set them with an update.
	var created ixResourceModel
	created.fromAPI(ctx, ix)
	settingsReq := &megaport.UpdateIXRequest{
		WaitForUpdate: true,
		WaitForTime:   waitForTime,
	}
	if plan.addSettingChanges(settingsReq, &created) {
		if _, err := r.client.IXService.UpdateIX(ctx, createdID, settingsReq); err != nil {
			resp.Diagnostics.AddError(
				"IX ordered but settings not applied",
				fmt.Sprintf("IX %s (%s) was ordered successfully but cost_centre, public_graph, or reverse_dns could not be set: %s. Its UID has been saved to state.", plan.ProductName.ValueString(), createdID, err),
			)
			return
		}
		ix, err = r.client.IXService.GetIX(ctx, createdID)
		if err != nil {
			resp.Diagnostics.AddError(
				"Error reading IX",
				"Could not read IX after creation, unexpected error: "+err.Error(),
			)
			return
		}
	}

	// Update the plan with the IX info
	plan.fromAPI(ctx, ix)

	// Set state to fully populated data
	diags = resp.State.Set(ctx, plan)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
}

// Read resource information.
func (r *ixResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	// Get current state
	var state ixResourceModel
	diags := req.State.Get(ctx, &state)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Get refreshed IX value from API
	ix, err := r.client.IXService.GetIX(ctx, state.ProductUID.ValueString())
	if err != nil {
		if megaport.IsServiceNotFoundError(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError(
			"Error Reading IX",
			"Could not read IX with ID "+state.ProductUID.ValueString()+": "+err.Error(),
		)
		return
	}

	// If the IX has been deleted
	if ix.ProvisioningStatus == megaport.STATUS_DECOMMISSIONED {
		resp.State.RemoveResource(ctx)
		return
	}

	// Update the state with the IX info
	state.fromAPI(ctx, ix)

	// The IX read has no requested_product_uid, and an import leaves it null.
	if state.RequestedProductUID.IsNull() {
		if state.ProductUID.ValueString() == "" {
			resp.Diagnostics.AddError("Error Reading IX", "The API returned no product_uid for the IX, so Read cannot look up its product.")
			return
		}
		productUID, err := r.findRequestedProductUID(ctx, state.ProductUID.ValueString())
		if err != nil {
			resp.Diagnostics.AddError(
				"Error Reading IX",
				fmt.Sprintf("Could not find the product of IX %s: %s", state.ProductUID.ValueString(), err),
			)
			return
		}
		state.RequestedProductUID = types.StringValue(productUID)
	}

	// Set refreshed state
	diags = resp.State.Set(ctx, &state)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
}

// findRequestedProductUID returns the UID of the product that lists the IX in associatedIxs.
func (r *ixResource) findRequestedProductUID(ctx context.Context, ixUID string) (string, error) {
	products, err := r.client.ProductService.ListProducts(ctx)
	if err != nil {
		return "", err
	}
	for _, product := range products {
		for _, ix := range product.GetAssociatedIXs() {
			if ix.ProductUID == ixUID {
				return product.GetUID(), nil
			}
		}
	}
	return "", errors.New("no product lists the IX")
}

// ModifyPlan rejects a requested_product_uid that differs from state, because an IX cannot move to another
// product. It also handles an ASN change when state holds a default reverse_dns: it marks an unset
// reverse_dns unknown, or rejects a Megaport reverse_dns in the configuration.
func (r *ixResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return
	}

	var plan, state ixResourceModel
	var configReverseDNS types.String
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("reverse_dns"), &configReverseDNS)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if !state.RequestedProductUID.IsNull() && !plan.RequestedProductUID.IsUnknown() && !plan.RequestedProductUID.Equal(state.RequestedProductUID) {
		resp.Diagnostics.AddAttributeError(path.Root("requested_product_uid"), "Cannot change requested_product_uid",
			fmt.Sprintf("State records IX %s on product %s, but the configuration names product %s. An IX cannot move to another product.",
				state.ProductUID.ValueString(), state.RequestedProductUID.ValueString(), plan.RequestedProductUID.ValueString()))
		return
	}

	// The API rebuilds a Megaport default reverse DNS when the ASN changes, and refuses any other megaport.com name.
	if !plan.ASN.Equal(state.ASN) && isMegaportReverseDNS(state.ReverseDNS.ValueString()) {
		if configReverseDNS.IsNull() {
			resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("reverse_dns"), types.StringUnknown())...)
		} else if !plan.ASN.IsUnknown() && isMegaportReverseDNS(configReverseDNS.ValueString()) {
			resp.Diagnostics.AddAttributeError(path.Root("reverse_dns"), "Cannot set a Megaport reverse_dns when the ASN changes",
				"The API rebuilds the default reverse_dns when the ASN changes. Remove reverse_dns from the configuration to use the new default.")
		}
	}
}

func isMegaportReverseDNS(name string) bool {
	return strings.HasSuffix(strings.ToLower(strings.TrimSuffix(name, ".")), ".megaport.com")
}

// Update the resource.
func (r *ixResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state ixResourceModel

	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)

	if resp.Diagnostics.HasError() {
		return
	}

	// Apply with -refresh=false skips Read, so state from the previous release can still hold a null requested_product_uid.
	if state.RequestedProductUID.IsNull() {
		if state.ProductUID.ValueString() == "" {
			resp.Diagnostics.AddError("Error updating IX", "State has no product_uid for the IX, so Update cannot look up its product.")
			return
		}
		productUID, err := r.findRequestedProductUID(ctx, state.ProductUID.ValueString())
		if err != nil {
			resp.Diagnostics.AddError("Error updating IX",
				fmt.Sprintf("Could not find the product of IX %s: %s", state.ProductUID.ValueString(), err))
			return
		}
		if productUID != plan.RequestedProductUID.ValueString() {
			resp.Diagnostics.AddAttributeError(path.Root("requested_product_uid"), "Cannot change requested_product_uid",
				fmt.Sprintf("IX %s is on product %s, but the configuration names product %s. An IX cannot move to another product.",
					state.ProductUID.ValueString(), productUID, plan.RequestedProductUID.ValueString()))
			return
		}
		state.RequestedProductUID = types.StringValue(productUID)
	}

	// Create update request with only fields that have changed
	updateReq := &megaport.UpdateIXRequest{
		WaitForUpdate: true,
		WaitForTime:   waitForTime,
	}

	if !plan.ProductName.Equal(state.ProductName) {
		name := plan.ProductName.ValueString()
		updateReq.Name = &name
	}
	if !plan.RateLimit.Equal(state.RateLimit) {
		rateLimit := int(plan.RateLimit.ValueInt64())
		updateReq.RateLimit = &rateLimit
	}
	if !plan.VLAN.Equal(state.VLAN) {
		vlan := int(plan.VLAN.ValueInt64())
		updateReq.VLAN = &vlan
	}
	if !strings.EqualFold(plan.MACAddress.ValueString(), state.MACAddress.ValueString()) {
		macAddress := plan.MACAddress.ValueString()
		updateReq.MACAddress = &macAddress
	}
	if !plan.ASN.Equal(state.ASN) {
		asn := int(plan.ASN.ValueInt64())
		updateReq.ASN = &asn
	}
	if !plan.Shutdown.IsUnknown() && !plan.Shutdown.Equal(state.Shutdown) {
		shutdown := plan.Shutdown.ValueBool()
		updateReq.Shutdown = &shutdown
	}

	settingsChanged := plan.addSettingChanges(updateReq, &state)

	// Apply the update if any fields changed
	if settingsChanged ||
		updateReq.Name != nil ||
		updateReq.RateLimit != nil ||
		updateReq.VLAN != nil ||
		updateReq.MACAddress != nil ||
		updateReq.ASN != nil ||
		updateReq.Shutdown != nil {
		_, err := r.client.IXService.UpdateIX(ctx, state.ProductUID.ValueString(), updateReq)
		if err != nil {
			resp.Diagnostics.AddError(
				"Error updating IX",
				"Could not update IX, unexpected error: "+err.Error(),
			)
			return
		}
	}

	// Refetch the updated IX
	updatedIX, err := r.client.IXService.GetIX(ctx, state.ProductUID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError(
			"Error reading IX",
			"Could not read IX after update, unexpected error: "+err.Error(),
		)
		return
	}

	// Update the state with the IX info. The read-back keeps the planned form
	// of the MAC and reverse DNS.
	state.MACAddress = plan.MACAddress
	state.ReverseDNS = plan.ReverseDNS
	state.fromAPI(ctx, updatedIX)
	state.PromoCode = plan.PromoCode

	// Persist the new state
	diags := resp.State.Set(ctx, &state)
	resp.Diagnostics.Append(diags...)
}

// Delete deletes the resource and removes the Terraform state on success.
func (r *ixResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	// Retrieve values from state
	var state ixResourceModel
	diags := req.State.Get(ctx, &state)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Delete the IX
	err := retryTransientDelete(ctx, 3, func() error {
		return r.client.IXService.DeleteIX(ctx, state.ProductUID.ValueString(), &megaport.DeleteIXRequest{
			DeleteNow: true,
		})
	})
	if err != nil {
		resp.Diagnostics.AddError(
			"Error deleting IX",
			"Could not delete IX, unexpected error: "+err.Error(),
		)
		return
	}

	// Remove resource from state
	resp.State.RemoveResource(ctx)
}

func (r *ixResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	// Retrieve import ID and save to id attribute
	resource.ImportStatePassthroughID(ctx, path.Root("product_uid"), req, resp)
}

// Configure adds the provider configured client to the resource.
func (r *ixResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

	client := data.client

	r.client = client
}
