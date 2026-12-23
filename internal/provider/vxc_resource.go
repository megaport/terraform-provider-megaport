package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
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
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/mapplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	megaport "github.com/megaport/megaportgo"
)

// Update Timeout for VXC Update Verification - will be configurable in future release.
const updateTimeout = 120 * time.Second

// Approval statuses the API reports on vxcApproval while a cross-organization
// order waits for a party to approve it (megalith OpenAPI VxcApprovalStatus).
const (
	vxcApprovalPendingInternal = "PENDING_INTERNAL"
	vxcApprovalPendingExternal = "PENDING_EXTERNAL"
)

// vxcApprovalTypeNew is the vxcApproval.Type for a new-order approval, as
// opposed to a speed-change approval on an existing VXC.
const vxcApprovalTypeNew = "NEW"

// Provisioning statuses the SDK defines no constant for. FAILED follows a
// rejected or 60-day-expired order; CANCELLED_PARENT follows the cancellation
// of a parent service.
const (
	vxcStatusFailed          = "FAILED"
	vxcStatusCancelledParent = "CANCELLED_PARENT"
)

// vxcPendingApprovalError signals that an ordered VXC is waiting on order
// approval rather than provisioning.
type vxcPendingApprovalError struct {
	approval megaport.VXCApproval
}

func (e *vxcPendingApprovalError) Error() string {
	return fmt.Sprintf("VXC is pending approval (%s)", e.approval.Status)
}

// vxcOrderPendingApproval reports whether the API says a party still has to
// approve this VXC order.
func vxcOrderPendingApproval(approval *megaport.VXCApproval) bool {
	return approval != nil &&
		(approval.Status == vxcApprovalPendingInternal || approval.Status == vxcApprovalPendingExternal)
}

// approvingParty renders the trading name the API reports on a new-order
// approval. The name belongs to another organization, which chooses its own
// text, so quote it rather than pass control characters to the terminal.
func approvingParty(approval megaport.VXCApproval) string {
	const maxLen = 120
	if approval.Message == "" {
		return ""
	}
	name := approval.Message
	// Cut on runes, not bytes, so a multi-byte name does not end mid-character.
	if runes := []rune(name); len(runes) > maxLen {
		name = string(runes[:maxLen]) + "..."
	}
	return strconv.Quote(name)
}

// vxcPendingApprovalWarning builds the create-time warning detail for a VXC
// that was ordered but still needs approval. PENDING_INTERNAL means the
// caller's own organization must approve, PENDING_EXTERNAL the counterparty.
func vxcPendingApprovalWarning(name, uid string, approval megaport.VXCApproval) string {
	party := approvingParty(approval)
	if approval.Status == vxcApprovalPendingInternal {
		detail := "VXC " + name + " (" + uid + ") was ordered successfully but requires approval from your own organization"
		if party != "" {
			detail += " (" + party + ")"
		}
		return detail + " before it can deploy. Approve the order in the Megaport portal. Apply again afterward to see it go live. Unapproved orders expire after 60 days."
	}
	detail := "VXC " + name + " (" + uid + ") was ordered successfully and is waiting for approval"
	if party != "" {
		detail += " by " + party
	}
	return detail + ". It deploys once the order is approved. Apply again afterward to see it go live. Unapproved orders expire after 60 days."
}

// Private state key marking a b_end_partner_config the import rebuilt from the
// API. Only such a config may have a null setting filled on a later apply. The
// key stays set for the life of the resource, because the settings the import
// left null are never sent, however many applies pass.
const cloudPartnerConfigFromImportKey = "cloud_partner_config_from_import"

// Ensure the implementation satisfies the expected interfaces.
var (
	_ resource.Resource                   = &vxcResource{}
	_ resource.ResourceWithConfigure      = &vxcResource{}
	_ resource.ResourceWithImportState    = &vxcResource{}
	_ resource.ResourceWithValidateConfig = &vxcResource{}
	_ resource.ResourceWithModifyPlan     = &vxcResource{}

	vxcEndConfigurationAttrs = map[string]attr.Type{
		"owner_uid":             types.StringType,
		"requested_product_uid": types.StringType,
		"current_product_uid":   types.StringType,
		"product_name":          types.StringType,
		"location_id":           types.Int64Type,
		"location":              types.StringType,
		"ordered_vlan":          types.Int64Type,
		"vlan":                  types.Int64Type,
		"inner_vlan":            types.Int64Type,
		"vnic_index":            types.Int64Type,
		"secondary_name":        types.StringType,
	}

	cspConnectionFullAttrs = map[string]attr.Type{
		"connect_type":         types.StringType,
		"resource_name":        types.StringType,
		"resource_type":        types.StringType,
		"vlan":                 types.Int64Type,
		"account":              types.StringType,
		"account_id":           types.StringType,
		"amazon_address":       types.StringType,
		"asn":                  types.Int64Type,
		"customer_asn":         types.Int64Type,
		"auth_key":             types.StringType,
		"customer_address":     types.StringType,
		"customer_ip_address":  types.StringType,
		"provider_ip_address":  types.StringType,
		"customer_ip4_address": types.StringType,
		"id":                   types.Int64Type,
		"name":                 types.StringType,
		"owner_account":        types.StringType,
		"peer_asn":             types.Int64Type,
		"type":                 types.StringType,
		"vif_id":               types.StringType,
		"bandwidth":            types.Int64Type,
		"bandwidths":           types.ListType{}.WithElementType(types.Int64Type),
		"connection_id":        types.StringType,
		"managed":              types.BoolType,
		"service_key":          types.StringType,
		"csp_name":             types.StringType,
		"pairing_key":          types.StringType,
		"customer_ip6_network": types.StringType,
		"ipv4_gateway_address": types.StringType,
		"ipv6_gateway_address": types.StringType,
		"ip_addresses":         types.ListType{}.WithElementType(types.StringType),
		"virtual_router_name":  types.StringType,
		"interfaces":           types.ListType{}.WithElementType(types.ObjectType{}.WithAttributeTypes(cspConnectionInterfaceAttrs)),
	}

	cspConnectionInterfaceAttrs = map[string]attr.Type{
		"ip_addresses":     types.ListType{}.WithElementType(types.StringType),
		"ip_routes":        types.ListType{}.WithElementType(types.ObjectType{}.WithAttributeTypes(ipRouteAttrs)),
		"nat_ip_addresses": types.ListType{}.WithElementType(types.StringType),
		"bgp_connections":  types.ListType{}.WithElementType(types.ObjectType{}.WithAttributeTypes(cspConnectionBGPConnectionAttrs)),
	}

	cspConnectionBGPConnectionAttrs = map[string]attr.Type{
		"peer_type":             types.StringType,
		"peer_asn":              types.Int64Type,
		"local_asn":             types.Int64Type,
		"local_ip_address":      types.StringType,
		"peer_ip_address":       types.StringType,
		"shutdown":              types.BoolType,
		"description":           types.StringType,
		"med_in":                types.Int64Type,
		"med_out":               types.Int64Type,
		"bfd_enabled":           types.BoolType,
		"as_override":           types.BoolType,
		"export_policy":         types.StringType,
		"import_whitelist_id":   types.Int64Type,
		"import_blacklist_id":   types.Int64Type,
		"export_whitelist_id":   types.Int64Type,
		"export_blacklist_id":   types.Int64Type,
		"as_path_prepend_count": types.Int64Type,
	}

	vxcPartnerConfigAttrs = map[string]attr.Type{
		"partner":              types.StringType,
		"aws_config":           types.ObjectType{}.WithAttributeTypes(vxcPartnerConfigAWSAttrs),
		"azure_config":         types.ObjectType{}.WithAttributeTypes(vxcPartnerConfigAzureAttrs),
		"google_config":        types.ObjectType{}.WithAttributeTypes(vxcPartnerConfigGoogleAttrs),
		"oracle_config":        types.ObjectType{}.WithAttributeTypes(vxcPartnerConfigOracleAttrs),
		"vrouter_config":       types.ObjectType{}.WithAttributeTypes(vxcPartnerConfigVrouterAttrs),
		"partner_a_end_config": types.ObjectType{}.WithAttributeTypes(vxcPartnerConfigAEndAttrs),
		"ibm_config":           types.ObjectType{}.WithAttributeTypes(vxcPartnerConfigIbmAttrs),
	}

	vxcPartnerConfigAWSAttrs = map[string]attr.Type{
		"connect_type":        types.StringType,
		"type":                types.StringType,
		"owner_account":       types.StringType,
		"asn":                 types.Int64Type,
		"amazon_asn":          types.Int64Type,
		"auth_key":            types.StringType,
		"prefixes":            types.StringType,
		"customer_ip_address": types.StringType,
		"amazon_ip_address":   types.StringType,
		"name":                types.StringType,
	}

	vxcPartnerConfigAzureAttrs = map[string]attr.Type{
		"service_key": types.StringType,
		"port_choice": types.StringType,
		"peers":       types.ListType{}.WithElementType(types.ObjectType{}.WithAttributeTypes(partnerOrderAzurePeeringConfigAttrs)),
	}

	partnerOrderAzurePeeringConfigAttrs = map[string]attr.Type{
		"type":             types.StringType,
		"peer_asn":         types.StringType,
		"primary_subnet":   types.StringType,
		"secondary_subnet": types.StringType,
		"prefixes":         types.StringType,
		"shared_key":       types.StringType,
		"vlan":             types.Int64Type,
	}

	vxcPartnerConfigGoogleAttrs = map[string]attr.Type{
		"pairing_key": types.StringType,
	}

	vxcPartnerConfigOracleAttrs = map[string]attr.Type{
		"virtual_circuit_id": types.StringType,
	}

	vxcPartnerConfigIbmAttrs = map[string]attr.Type{
		"account_id":          types.StringType,
		"customer_asn":        types.Int64Type,
		"name":                types.StringType,
		"customer_ip_address": types.StringType,
		"provider_ip_address": types.StringType,
	}

	// the below structs are deprecated, but need to be here and different than the vrouter_partner_config, because we would need
	// to keep the schema updated for both if they used the same structs.

	// deprecated
	vxcPartnerConfigAEndAttrs = map[string]attr.Type{
		"interfaces": types.ListType{}.WithElementType(types.ObjectType{}.WithAttributeTypes(vxcPartnerConfigAEndInterfaceAttrs)),
	}

	// Must match aEndPartnerConfigSchema (vxc_schemas.go) and
	// vxcPartnerConfigAEndInterfaceModel. The framework pairs struct fields and
	// object attributes one for one in both directions, so an extra on either
	// side fails with a Value Conversion Error. The wider vrouter model cannot
	// decode this shape.
	vxcPartnerConfigAEndInterfaceAttrs = map[string]attr.Type{
		"ip_addresses":     types.ListType{}.WithElementType(types.StringType),
		"ip_routes":        types.ListType{}.WithElementType(types.ObjectType{}.WithAttributeTypes(ipRouteAttrs)),
		"nat_ip_addresses": types.ListType{}.WithElementType(types.StringType),
		"bfd":              types.ObjectType{}.WithAttributeTypes(bfdConfigAttrs),
		"bgp_connections":  types.ListType{}.WithElementType(types.ObjectType{}.WithAttributeTypes(bgpConnectionConfig)),
	}

	// deprecated
	bgpConnectionConfig = map[string]attr.Type{
		"peer_asn":              types.Int64Type,
		"local_asn":             types.Int64Type,
		"local_ip_address":      types.StringType,
		"peer_ip_address":       types.StringType,
		"password":              types.StringType,
		"shutdown":              types.BoolType,
		"description":           types.StringType,
		"med_in":                types.Int64Type,
		"med_out":               types.Int64Type,
		"bfd_enabled":           types.BoolType,
		"as_override":           types.BoolType,
		"export_policy":         types.StringType,
		"permit_export_to":      types.ListType{}.WithElementType(types.StringType),
		"deny_export_to":        types.ListType{}.WithElementType(types.StringType),
		"import_whitelist":      types.StringType,
		"import_blacklist":      types.StringType,
		"export_whitelist":      types.StringType,
		"export_blacklist":      types.StringType,
		"as_path_prepend_count": types.Int64Type,
	}

	vxcPartnerConfigVrouterAttrs = map[string]attr.Type{
		"interfaces": types.ListType{}.WithElementType(types.ObjectType{}.WithAttributeTypes(vxcVrouterInterfaceAttrs)),
	}

	vxcVrouterInterfaceAttrs = map[string]attr.Type{
		"ip_mtu":                types.Int64Type,
		"ip_addresses":          types.ListType{}.WithElementType(types.StringType),
		"ip_routes":             types.ListType{}.WithElementType(types.ObjectType{}.WithAttributeTypes(ipRouteAttrs)),
		"nat_ip_addresses":      types.ListType{}.WithElementType(types.StringType),
		"bfd":                   types.ObjectType{}.WithAttributeTypes(bfdConfigAttrs),
		"vlan":                  types.Int64Type,
		"bgp_connections":       types.ListType{}.WithElementType(types.ObjectType{}.WithAttributeTypes(bgpVrouterConnectionConfig)),
		"ip_sec_tunnel_options": types.ObjectType{}.WithAttributeTypes(ipSecTunnelOptionsAttrs),
		"dhcp_pools":            types.ListType{}.WithElementType(types.ObjectType{}.WithAttributeTypes(dhcpPoolAttrs)),
		"description":           types.StringType,
		"interface_type":        types.StringType,
		"packet_filter_in":      types.Int64Type,
		"packet_filter_out":     types.Int64Type,
	}

	dhcpPoolAttrs = map[string]attr.Type{
		"network":          types.StringType,
		"start_ip_address": types.StringType,
		"end_ip_address":   types.StringType,
		"default_gateway":  types.StringType,
		"description":      types.StringType,
		"dns_servers":      types.ListType{}.WithElementType(types.StringType),
	}

	ipSecTunnelOptionsAttrs = map[string]attr.Type{
		"source_ip_address":      types.StringType,
		"destination_ip_address": types.StringType,
		"pre_shared_key":         types.StringType,
		"passive":                types.BoolType,
		"local_id":               types.StringType,
		"remote_id":              types.StringType,
		"phase1_lifetime":        types.Int64Type,
		"phase2_lifetime":        types.Int64Type,
	}

	ipRouteAttrs = map[string]attr.Type{
		"prefix":      types.StringType,
		"description": types.StringType,
		"next_hop":    types.StringType,
	}

	bfdConfigAttrs = map[string]attr.Type{
		"tx_interval": types.Int64Type,
		"rx_interval": types.Int64Type,
		"multiplier":  types.Int64Type,
	}

	bgpVrouterConnectionConfig = map[string]attr.Type{
		"peer_type":             types.StringType,
		"peer_asn":              types.Int64Type,
		"local_asn":             types.Int64Type,
		"local_ip_address":      types.StringType,
		"peer_ip_address":       types.StringType,
		"password":              types.StringType,
		"shutdown":              types.BoolType,
		"description":           types.StringType,
		"med_in":                types.Int64Type,
		"med_out":               types.Int64Type,
		"bfd_enabled":           types.BoolType,
		"as_override":           types.BoolType,
		"export_policy":         types.StringType,
		"permit_export_to":      types.ListType{}.WithElementType(types.StringType),
		"deny_export_to":        types.ListType{}.WithElementType(types.StringType),
		"import_whitelist":      types.StringType,
		"import_blacklist":      types.StringType,
		"export_whitelist":      types.StringType,
		"export_blacklist":      types.StringType,
		"as_path_prepend_count": types.Int64Type,
	}
)

// vxcResourceModel maps the resource schema data.
type vxcResourceModel struct {
	LastUpdated types.String `tfsdk:"last_updated"`

	ID                 types.Int64  `tfsdk:"product_id"`
	UID                types.String `tfsdk:"product_uid"`
	ServiceID          types.Int64  `tfsdk:"service_id"`
	Name               types.String `tfsdk:"product_name"`
	Type               types.String `tfsdk:"product_type"`
	RateLimit          types.Int64  `tfsdk:"rate_limit"`
	DistanceBand       types.String `tfsdk:"distance_band"`
	ProvisioningStatus types.String `tfsdk:"provisioning_status"`
	PromoCode          types.String `tfsdk:"promo_code"`
	ServiceKey         types.String `tfsdk:"service_key"`

	SecondaryName  types.String `tfsdk:"secondary_name"`
	UsageAlgorithm types.String `tfsdk:"usage_algorithm"`
	CreatedBy      types.String `tfsdk:"created_by"`

	ContractTermMonths types.Int64  `tfsdk:"contract_term_months"`
	CompanyUID         types.String `tfsdk:"company_uid"`
	CompanyName        types.String `tfsdk:"company_name"`
	Locked             types.Bool   `tfsdk:"locked"`
	AdminLocked        types.Bool   `tfsdk:"admin_locked"`
	AttributeTags      types.Map    `tfsdk:"attribute_tags"`
	Cancelable         types.Bool   `tfsdk:"cancelable"`
	CostCentre         types.String `tfsdk:"cost_centre"`

	LiveDate          types.String `tfsdk:"live_date"`
	CreateDate        types.String `tfsdk:"create_date"`
	ContractStartDate types.String `tfsdk:"contract_start_date"`
	ContractEndDate   types.String `tfsdk:"contract_end_date"`
	Shutdown          types.Bool   `tfsdk:"shutdown"`

	AEndConfiguration types.Object `tfsdk:"a_end"`
	BEndConfiguration types.Object `tfsdk:"b_end"`

	AEndPartnerConfig types.Object `tfsdk:"a_end_partner_config"`
	BEndPartnerConfig types.Object `tfsdk:"b_end_partner_config"`

	CSPConnections types.List `tfsdk:"csp_connections"`

	ResourceTags types.Map `tfsdk:"resource_tags"`

	SolutionUID  types.String `tfsdk:"solution_uid"`
	SolutionType types.String `tfsdk:"solution_type"`
}

type cspConnectionModel struct {
	ConnectType        types.String `tfsdk:"connect_type"`
	ResourceName       types.String `tfsdk:"resource_name"`
	ResourceType       types.String `tfsdk:"resource_type"`
	VLAN               types.Int64  `tfsdk:"vlan"`
	Account            types.String `tfsdk:"account"`
	AmazonAddress      types.String `tfsdk:"amazon_address"`
	AccountID          types.String `tfsdk:"account_id"`
	CustomerASN        types.Int64  `tfsdk:"customer_asn"`
	ASN                types.Int64  `tfsdk:"asn"`
	AuthKey            types.String `tfsdk:"auth_key"`
	CustomerAddress    types.String `tfsdk:"customer_address"`
	CustomerIPAddress  types.String `tfsdk:"customer_ip_address"`
	ProviderIPAddress  types.String `tfsdk:"provider_ip_address"`
	ID                 types.Int64  `tfsdk:"id"`
	Name               types.String `tfsdk:"name"`
	OwnerAccount       types.String `tfsdk:"owner_account"`
	PeerASN            types.Int64  `tfsdk:"peer_asn"`
	Type               types.String `tfsdk:"type"`
	VIFID              types.String `tfsdk:"vif_id"`
	Bandwidth          types.Int64  `tfsdk:"bandwidth"`
	Bandwidths         types.List   `tfsdk:"bandwidths"`
	ConnectionID       types.String `tfsdk:"connection_id"`
	IPAddresses        types.List   `tfsdk:"ip_addresses"`
	VirtualRouterName  types.String `tfsdk:"virtual_router_name"`
	Managed            types.Bool   `tfsdk:"managed"`
	ServiceKey         types.String `tfsdk:"service_key"`
	CSPName            types.String `tfsdk:"csp_name"`
	PairingKey         types.String `tfsdk:"pairing_key"`
	CustomerIP4Address types.String `tfsdk:"customer_ip4_address"`
	CustomerIP6Network types.String `tfsdk:"customer_ip6_network"`
	IPv4GatewayAddress types.String `tfsdk:"ipv4_gateway_address"`
	IPv6GatewayAddress types.String `tfsdk:"ipv6_gateway_address"`
	Interfaces         types.List   `tfsdk:"interfaces"`
}

type cspConnectionInterfaceModel struct {
	IPAddresses    types.List `tfsdk:"ip_addresses"`
	IPRoutes       types.List `tfsdk:"ip_routes"`
	NatIPAddresses types.List `tfsdk:"nat_ip_addresses"`
	BGPConnections types.List `tfsdk:"bgp_connections"`
}

type cspConnectionBGPConnectionModel struct {
	PeerType           types.String `tfsdk:"peer_type"`
	PeerASN            types.Int64  `tfsdk:"peer_asn"`
	LocalASN           types.Int64  `tfsdk:"local_asn"`
	LocalIPAddress     types.String `tfsdk:"local_ip_address"`
	PeerIPAddress      types.String `tfsdk:"peer_ip_address"`
	Shutdown           types.Bool   `tfsdk:"shutdown"`
	Description        types.String `tfsdk:"description"`
	MedIn              types.Int64  `tfsdk:"med_in"`
	MedOut             types.Int64  `tfsdk:"med_out"`
	BFDEnabled         types.Bool   `tfsdk:"bfd_enabled"`
	AsOverride         types.Bool   `tfsdk:"as_override"`
	ExportPolicy       types.String `tfsdk:"export_policy"`
	ImportWhitelistID  types.Int64  `tfsdk:"import_whitelist_id"`
	ImportBlacklistID  types.Int64  `tfsdk:"import_blacklist_id"`
	ExportWhitelistID  types.Int64  `tfsdk:"export_whitelist_id"`
	ExportBlacklistID  types.Int64  `tfsdk:"export_blacklist_id"`
	AsPathPrependCount types.Int64  `tfsdk:"as_path_prepend_count"`
}

// vxcEndConfigurationModel maps the end configuration schema data.
type vxcEndConfigurationModel struct {
	OwnerUID              types.String `tfsdk:"owner_uid"`
	RequestedProductUID   types.String `tfsdk:"requested_product_uid"`
	CurrentProductUID     types.String `tfsdk:"current_product_uid"`
	Name                  types.String `tfsdk:"product_name"`
	LocationID            types.Int64  `tfsdk:"location_id"`
	Location              types.String `tfsdk:"location"`
	OrderedVLAN           types.Int64  `tfsdk:"ordered_vlan"`
	VLAN                  types.Int64  `tfsdk:"vlan"`
	InnerVLAN             types.Int64  `tfsdk:"inner_vlan"`
	NetworkInterfaceIndex types.Int64  `tfsdk:"vnic_index"`
	SecondaryName         types.String `tfsdk:"secondary_name"`
}

type vxcPartnerConfigurationModel struct {
	Partner              types.String `tfsdk:"partner"`
	AWSPartnerConfig     types.Object `tfsdk:"aws_config"`
	AzurePartnerConfig   types.Object `tfsdk:"azure_config"`
	GooglePartnerConfig  types.Object `tfsdk:"google_config"`
	OraclePartnerConfig  types.Object `tfsdk:"oracle_config"`
	VrouterPartnerConfig types.Object `tfsdk:"vrouter_config"`
	IBMPartnerConfig     types.Object `tfsdk:"ibm_config"`
	PartnerAEndConfig    types.Object `tfsdk:"partner_a_end_config"` // DEPRECATED: Use vrouter_config instead.
}

type vxcPartnerConfig interface {
	isPartnerConfig()
}

// vxcPartnerConfigAWSModel maps the partner configuration schema data for AWS.
type vxcPartnerConfigAWSModel struct {
	vxcPartnerConfig  `tfsdk:"-"`
	ConnectType       types.String `tfsdk:"connect_type"`
	Type              types.String `tfsdk:"type"`
	OwnerAccount      types.String `tfsdk:"owner_account"`
	ASN               types.Int64  `tfsdk:"asn"`
	AmazonASN         types.Int64  `tfsdk:"amazon_asn"`
	AuthKey           types.String `tfsdk:"auth_key"`
	Prefixes          types.String `tfsdk:"prefixes"`
	CustomerIPAddress types.String `tfsdk:"customer_ip_address"`
	AmazonIPAddress   types.String `tfsdk:"amazon_ip_address"`
	ConnectionName    types.String `tfsdk:"name"`
}

// vxcPartnerConfigAzureModel maps the partner configuration schema data for Azure.
type vxcPartnerConfigAzureModel struct {
	vxcPartnerConfig `tfsdk:"-"`
	ServiceKey       types.String `tfsdk:"service_key"`
	PortChoice       types.String `tfsdk:"port_choice"`
	Peers            types.List   `tfsdk:"peers"`
}

type partnerOrderAzurePeeringConfigModel struct {
	Type            types.String `tfsdk:"type"`
	PeerASN         types.String `tfsdk:"peer_asn"`
	PrimarySubnet   types.String `tfsdk:"primary_subnet"`
	SecondarySubnet types.String `tfsdk:"secondary_subnet"`
	Prefixes        types.String `tfsdk:"prefixes"`
	SharedKey       types.String `tfsdk:"shared_key"`
	VLAN            types.Int64  `tfsdk:"vlan"`
}

// vxcPartnerConfigGoogleModel maps the partner configuration schema data for Google.
type vxcPartnerConfigGoogleModel struct {
	vxcPartnerConfig `tfsdk:"-"`
	PairingKey       types.String `tfsdk:"pairing_key"`
}

// vxcPartnerConfigOracleModel maps the partner configuration schema data for Oracle.
type vxcPartnerConfigOracleModel struct {
	vxcPartnerConfig `tfsdk:"-"`
	VirtualCircuitId types.String `tfsdk:"virtual_circuit_id"`
}

// vxcPartnerConfigVrouterModel maps the partner configuration schema data for a vrouter configuration.
type vxcPartnerConfigVrouterModel struct {
	vxcPartnerConfig `tfsdk:"-"`
	Interfaces       types.List `tfsdk:"interfaces"`
}

// vxcPartnerConfigAEndModel maps the partner configuration schema data for an A end.
type vxcPartnerConfigAEndModel struct {
	vxcPartnerConfig `tfsdk:"-"`
	Interfaces       types.List `tfsdk:"interfaces"`
}

type vxcPartnerConfigIbmModel struct {
	vxcPartnerConfig  `tfsdk:"-"`
	AccountID         types.String `tfsdk:"account_id"`          // Customer's IBM Account ID.  32 Hexadecimal Characters. REQUIRED
	CustomerASN       types.Int64  `tfsdk:"customer_asn"`        // Customer's ASN. Valid ranges: 1-64495, 64999, 131072-4199999999, 4201000000-4201064511. Required unless the connection at the other end of the VXC is an MCR.
	Name              types.String `tfsdk:"name"`                // Description of this connection for identification purposes. Max 100 characters from 0-9 a-z A-Z / - _ , Defaults to "MEGAPORT".
	CustomerIPAddress types.String `tfsdk:"customer_ip_address"` // IPv4 network address including subnet mask. Default is /30 assigned from 169.254.0.0/16.
	ProviderIPAddress types.String `tfsdk:"provider_ip_address"` // IPv4 network address including subnet mask.
}

// vxcPartnerConfigInterfaceModel maps the partner configuration schema data for an interface.
type vxcPartnerConfigInterfaceModel struct {
	IpMtu              types.Int64  `tfsdk:"ip_mtu"`
	IPAddresses        types.List   `tfsdk:"ip_addresses"`
	IPRoutes           types.List   `tfsdk:"ip_routes"`
	NatIPAddresses     types.List   `tfsdk:"nat_ip_addresses"`
	Bfd                types.Object `tfsdk:"bfd"`
	BgpConnections     types.List   `tfsdk:"bgp_connections"`
	IpSecTunnelOptions types.Object `tfsdk:"ip_sec_tunnel_options"`
	DhcpPools          types.List   `tfsdk:"dhcp_pools"`
	VLAN               types.Int64  `tfsdk:"vlan"`
	Description        types.String `tfsdk:"description"`
	InterfaceType      types.String `tfsdk:"interface_type"`
	PacketFilterIn     types.Int64  `tfsdk:"packet_filter_in"`
	PacketFilterOut    types.Int64  `tfsdk:"packet_filter_out"`
}

// vxcPartnerConfigAEndInterfaceModel maps an interface in the deprecated A-End
// partner configuration. It must match vxcPartnerConfigAEndInterfaceAttrs one
// for one, so it cannot reuse the wider vxcPartnerConfigInterfaceModel.
type vxcPartnerConfigAEndInterfaceModel struct {
	IPAddresses    types.List   `tfsdk:"ip_addresses"`
	IPRoutes       types.List   `tfsdk:"ip_routes"`
	NatIPAddresses types.List   `tfsdk:"nat_ip_addresses"`
	Bfd            types.Object `tfsdk:"bfd"`
	BgpConnections types.List   `tfsdk:"bgp_connections"`
}

// dhcpPoolModel maps a single dhcp_pools entry.
type dhcpPoolModel struct {
	Network        types.String `tfsdk:"network"`
	StartIPAddress types.String `tfsdk:"start_ip_address"`
	EndIPAddress   types.String `tfsdk:"end_ip_address"`
	DefaultGateway types.String `tfsdk:"default_gateway"`
	Description    types.String `tfsdk:"description"`
	DNSServers     types.List   `tfsdk:"dns_servers"`
}

// ipSecTunnelOptionsModel maps a single ip_sec_tunnel_options block.
// PreSharedKey is a write-only argument, so it is null in plan and state and
// sourced from the configuration when ordering. The API returns the key in
// clear on a read, and megaportgo drops it before the provider sees it.
type ipSecTunnelOptionsModel struct {
	SourceIPAddress      types.String `tfsdk:"source_ip_address"`
	DestinationIPAddress types.String `tfsdk:"destination_ip_address"`
	PreSharedKey         types.String `tfsdk:"pre_shared_key"`
	Passive              types.Bool   `tfsdk:"passive"`
	LocalID              types.String `tfsdk:"local_id"`
	RemoteID             types.String `tfsdk:"remote_id"`
	Phase1Lifetime       types.Int64  `tfsdk:"phase1_lifetime"`
	Phase2Lifetime       types.Int64  `tfsdk:"phase2_lifetime"`
}

// ipRouteModel maps the IP route schema data.
type ipRouteModel struct {
	Prefix      types.String `tfsdk:"prefix"`
	Description types.String `tfsdk:"description"`
	NextHop     types.String `tfsdk:"next_hop"`
}

// BfdConfig represents the configuration of BFD.
type bfdConfigModel struct {
	TxInterval types.Int64 `tfsdk:"tx_interval"`
	RxInterval types.Int64 `tfsdk:"rx_interval"`
	Multiplier types.Int64 `tfsdk:"multiplier"`
}

// BgpConnectionConfig represents the configuration of a BGP connection.
type bgpConnectionConfigModel struct {
	PeerAsn            types.Int64  `tfsdk:"peer_asn"`
	LocalAsn           types.Int64  `tfsdk:"local_asn"`
	PeerType           types.String `tfsdk:"peer_type"`
	LocalIPAddress     types.String `tfsdk:"local_ip_address"`
	PeerIPAddress      types.String `tfsdk:"peer_ip_address"`
	Password           types.String `tfsdk:"password"`
	Shutdown           types.Bool   `tfsdk:"shutdown"`
	Description        types.String `tfsdk:"description"`
	MedIn              types.Int64  `tfsdk:"med_in"`
	MedOut             types.Int64  `tfsdk:"med_out"`
	BfdEnabled         types.Bool   `tfsdk:"bfd_enabled"`
	AsOverride         types.Bool   `tfsdk:"as_override"`
	ExportPolicy       types.String `tfsdk:"export_policy"`
	PermitExportTo     types.List   `tfsdk:"permit_export_to"`
	DenyExportTo       types.List   `tfsdk:"deny_export_to"`
	ImportWhitelist    types.String `tfsdk:"import_whitelist"`
	ImportBlacklist    types.String `tfsdk:"import_blacklist"`
	ExportWhitelist    types.String `tfsdk:"export_whitelist"`
	ExportBlacklist    types.String `tfsdk:"export_blacklist"`
	AsPathPrependCount types.Int64  `tfsdk:"as_path_prepend_count"`
}

// aEndBgpConnectionConfigModel represents a BGP connection in the deprecated
// A-End partner configuration. It must match bgpConnectionConfig one for one,
// which omits the peer_type that bgpConnectionConfigModel carries.
type aEndBgpConnectionConfigModel struct {
	PeerAsn            types.Int64  `tfsdk:"peer_asn"`
	LocalAsn           types.Int64  `tfsdk:"local_asn"`
	LocalIPAddress     types.String `tfsdk:"local_ip_address"`
	PeerIPAddress      types.String `tfsdk:"peer_ip_address"`
	Password           types.String `tfsdk:"password"`
	Shutdown           types.Bool   `tfsdk:"shutdown"`
	Description        types.String `tfsdk:"description"`
	MedIn              types.Int64  `tfsdk:"med_in"`
	MedOut             types.Int64  `tfsdk:"med_out"`
	BfdEnabled         types.Bool   `tfsdk:"bfd_enabled"`
	AsOverride         types.Bool   `tfsdk:"as_override"`
	ExportPolicy       types.String `tfsdk:"export_policy"`
	PermitExportTo     types.List   `tfsdk:"permit_export_to"`
	DenyExportTo       types.List   `tfsdk:"deny_export_to"`
	ImportWhitelist    types.String `tfsdk:"import_whitelist"`
	ImportBlacklist    types.String `tfsdk:"import_blacklist"`
	ExportWhitelist    types.String `tfsdk:"export_whitelist"`
	ExportBlacklist    types.String `tfsdk:"export_blacklist"`
	AsPathPrependCount types.Int64  `tfsdk:"as_path_prepend_count"`
}

// NewPortResource is a helper function to simplify the provider implementation.
func NewVXCResource() resource.Resource {
	return &vxcResource{}
}

// vxcResource is the resource implementation.
type vxcResource struct {
	client *megaport.Client
}

// Metadata returns the resource type name.
func (r *vxcResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_vxc"
}

// vrouterPrefixFilterListsForEndpoint returns the prefix filter lists owned
// by the given vrouter-class endpoint, normalised to []*megaport.PrefixFilterList
// so the shared description-to-ID lookup in createVrouterPartnerConfig /
// createAEndPartnerConfig works uniformly regardless of product type.
//
// At the NetAuto layer both MCRs and NAT Gateways are classified as
// VRouters and share the same BGP prefix-list semantics — the four
// importWhitelist/importBlacklist/exportWhitelist/exportBlacklist fields on
// a BGP connection accept any prefix-list ID belonging to the virtual
// router on the VXC's endpoint. The two products expose their lists on
// different REST endpoints (GET /v2/product/mcr2/{uid}/prefixLists vs
// GET /v3/products/nat_gateways/{uid}/prefix_list_summaries) but the
// resulting summary shape (id / description / addressFamily) is identical.
//
// Any other endpoint type (Port, MVE, etc.) has no prefix-list collection,
// so we return nil — the lookup loops then become no-ops, which is the
// correct behaviour for non-vrouter endpoints.
func (r *vxcResource) vrouterPrefixFilterListsForEndpoint(ctx context.Context, productUID string) ([]*megaport.PrefixFilterList, error) {
	productType, err := r.client.ProductService.GetProductType(ctx, productUID)
	if err != nil {
		return nil, err
	}
	switch {
	case strings.EqualFold(productType, megaport.PRODUCT_MCR):
		return r.client.MCRService.ListMCRPrefixFilterLists(ctx, productUID)
	case strings.EqualFold(productType, megaport.PRODUCT_NAT_GATEWAY):
		summaries, err := r.client.NATGatewayService.ListNATGatewayPrefixLists(ctx, productUID)
		if err != nil {
			return nil, err
		}
		out := make([]*megaport.PrefixFilterList, 0, len(summaries))
		for _, s := range summaries {
			if s == nil {
				continue
			}
			out = append(out, &megaport.PrefixFilterList{
				Id:            s.ID,
				Description:   s.Description,
				AddressFamily: s.AddressFamily,
			})
		}
		return out, nil
	default:
		return nil, nil
	}
}

// Schema defines the schema for the resource.
func (r *vxcResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Virtual Cross Connect (VXC) Resource for the Megaport Terraform Provider. This resource allows you to create, modify, and update VXCs. VXCs are Layer 2 Ethernet circuits providing private, flexible, and on-demand connections between any of the locations on the Megaport network with 1 Mbps to 100 Gbps of capacity.",
		Attributes: map[string]schema.Attribute{
			"last_updated": schema.StringAttribute{
				Description: "The last time the resource was updated.",
				Computed:    true,
			},
			"product_uid": schema.StringAttribute{
				Description: "The unique identifier for the resource.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"product_id": schema.Int64Attribute{
				Description: "The numeric ID of the product.",
				Computed:    true,
				PlanModifiers: []planmodifier.Int64{
					int64planmodifier.UseStateForUnknown(),
				},
			},
			"solution_uid":  solutionUIDSchemaAttribute("VXC"),
			"solution_type": solutionTypeSchemaAttribute("VXC"),
			"service_key": schema.StringAttribute{
				Description: "The service key used when the VXC is ordered. The API never returns it, so an imported VXC has it null until the next apply records the value from the configuration. That apply only records the key in state: it does not send the key to Megaport, so set it to the key the live VXC was ordered with. Changing a key already in state replaces the VXC. A VXC imported with an earlier provider version plans a replace when the key is added: remove it from state and import it again first.",
				Optional:    true,
				Sensitive:   true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplaceIf(
						requiresReplaceServiceKey,
						"Replace the VXC when a service key already in state changes.",
						"Replace the VXC when a service key already in state changes.",
					),
				},
			},
			"product_name": schema.StringAttribute{
				Description: "The name of the product.",
				Required:    true,
			},
			"service_id": schema.Int64Attribute{
				Description: "The service ID of the VXC.",
				Computed:    true,
				PlanModifiers: []planmodifier.Int64{
					int64planmodifier.UseStateForUnknown(),
				},
			},
			"rate_limit": schema.Int64Attribute{
				Description: "The rate limit of the product.",
				Required:    true,
			},
			"product_type": schema.StringAttribute{
				Description: "The type of the product.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"distance_band": schema.StringAttribute{
				Description: "The distance band of the product.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"provisioning_status": schema.StringAttribute{
				Description: "The provisioning status of the VXC. This field represents the current state (e.g., CONFIGURED, LIVE, DECOMMISSIONED) and may transition through multiple states during the VXC lifecycle. A VXC order that requires approval (for example, a connection to another organization's Port) is created in a pending-approval state. The provider waits for wait_time. If the order is still pending, the apply completes with a warning, and the status advances once the order is approved. During import, this field will populate from the API and may show as changing from unknown to its actual value on first apply - this is expected behavior.",
				Computed:    true,
			},
			"secondary_name": schema.StringAttribute{
				Description: "The secondary name of the product.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"usage_algorithm": schema.StringAttribute{
				Description: "The usage algorithm of the product.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"promo_code": schema.StringAttribute{
				Description: "Promo code is an optional string that can be used to enter a promotional code for the service order. The code is not validated, so if the code doesn't exist or doesn't work for the service, the request will still be successful.",
				Optional:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"created_by": schema.StringAttribute{
				Description: "The user who created the product.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"live_date": schema.StringAttribute{
				Description: "The date the VXC went live. This value is set by the Megaport API when the VXC becomes active. During import, this field may show as changing from unknown to its actual value - this is expected behavior as the field is being populated from the API.",
				Computed:    true,
			},
			"create_date": schema.StringAttribute{
				Description: "The date the VXC was created. This timestamp is set by the Megaport API at creation time. During import, this field may show as changing from unknown to its actual value - this is expected behavior.",
				Computed:    true,
			},
			"contract_term_months": schema.Int64Attribute{
				Description: "The term of the contract in months: valid values are 1, 12, 24, 36, 48, and 60. To set the product to a month-to-month contract with no minimum term, set the value to 1.",
				Required:    true,
				Validators: []validator.Int64{
					int64validator.OneOf(1, 12, 24, 36, 48, 60),
				},
			},
			"shutdown": schema.BoolAttribute{
				Description: "Temporarily shut down and re-enable the VXC. Valid values are true (shut down) and false (enabled). If not provided, it defaults to false (enabled).",
				Computed:    true,
				Optional:    true,
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"cost_centre": schema.StringAttribute{
				Description: "A customer reference number to be included in billing information and invoices. Also known as the service level reference (SLR) number. Specify a unique identifying number for the product to be used for billing purposes, such as a cost center number or a unique customer ID. The service level reference number appears for each service under the Product section of the invoice. You can also edit this field for an existing service.",
				Computed:    true,
				Optional:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"csp_connections": schema.ListNestedAttribute{
				Description: "The Cloud Service Provider (CSP) connections associated with the VXC.",
				Computed:    true,
				PlanModifiers: []planmodifier.List{
					listplanmodifier.UseStateForUnknown(),
				},
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"connect_type": schema.StringAttribute{
							Description: "The connection type of the CSP connection.",
							Optional:    true,
							Computed:    true,
							PlanModifiers: []planmodifier.String{
								stringplanmodifier.UseStateForUnknown(),
							},
						},
						"resource_name": schema.StringAttribute{
							Description: "The resource name of the CSP connection.",
							Optional:    true,
							Computed:    true,
							PlanModifiers: []planmodifier.String{
								stringplanmodifier.UseStateForUnknown(),
							},
						},
						"resource_type": schema.StringAttribute{
							Description: "The resource type of the CSP connection.",
							Optional:    true,
							Computed:    true,
							PlanModifiers: []planmodifier.String{
								stringplanmodifier.UseStateForUnknown(),
							},
						},
						"customer_asn": schema.Int64Attribute{
							Description: "The customer ASN of the CSP connection.",
							Optional:    true,
							Computed:    true,
							PlanModifiers: []planmodifier.Int64{
								int64planmodifier.UseStateForUnknown(),
							},
						},
						"vlan": schema.Int64Attribute{
							Description: "The VLAN of the CSP connection.",
							Computed:    true,
							PlanModifiers: []planmodifier.Int64{
								int64planmodifier.UseStateForUnknown(),
							},
						},
						"name": schema.StringAttribute{
							Description: "The name of the CSP connection.",
							Optional:    true,
							Computed:    true,
							PlanModifiers: []planmodifier.String{
								stringplanmodifier.UseStateForUnknown(),
							},
						},
						"owner_account": schema.StringAttribute{
							Description: "The owner's AWS account of the CSP connection.",
							Optional:    true,
							Computed:    true,
							PlanModifiers: []planmodifier.String{
								stringplanmodifier.UseStateForUnknown(),
							},
						},
						"account_id": schema.StringAttribute{
							Description: "The account ID of the CSP connection.",
							Optional:    true,
							Computed:    true,
							PlanModifiers: []planmodifier.String{
								stringplanmodifier.UseStateForUnknown(),
							},
						},
						"bandwidth": schema.Int64Attribute{
							Description: "The bandwidth of the CSP connection.",
							Optional:    true,
							Computed:    true,
							PlanModifiers: []planmodifier.Int64{
								int64planmodifier.UseStateForUnknown(),
							},
						},
						"bandwidths": schema.ListAttribute{
							Description: "The bandwidths of the CSP connection.",
							Optional:    true,
							Computed:    true,
							ElementType: types.Int64Type,
							PlanModifiers: []planmodifier.List{
								listplanmodifier.UseStateForUnknown(),
							},
						},
						"customer_ip_address": schema.StringAttribute{
							Description: "The customer IP address of the CSP connection.",
							Optional:    true,
							Computed:    true,
							PlanModifiers: []planmodifier.String{
								stringplanmodifier.UseStateForUnknown(),
							},
						},
						"provider_ip_address": schema.StringAttribute{
							Description: "The provider IP address of the CSP connection.",
							Optional:    true,
							Computed:    true,
							PlanModifiers: []planmodifier.String{
								stringplanmodifier.UseStateForUnknown(),
							},
						},
						"customer_ip4_address": schema.StringAttribute{
							Description: "The customer IPv4 address of the CSP connection.",
							Optional:    true,
							Computed:    true,
							PlanModifiers: []planmodifier.String{
								stringplanmodifier.UseStateForUnknown(),
							},
						},
						"account": schema.StringAttribute{
							Description: "The account of the CSP connection.",
							Optional:    true,
							Computed:    true,
							PlanModifiers: []planmodifier.String{
								stringplanmodifier.UseStateForUnknown(),
							},
						},
						"amazon_address": schema.StringAttribute{
							Description: "The Amazon address of the CSP connection.",
							Optional:    true,
							Computed:    true,
							PlanModifiers: []planmodifier.String{
								stringplanmodifier.UseStateForUnknown(),
							},
						},
						"asn": schema.Int64Attribute{
							Description: "The ASN of the CSP connection.",
							Optional:    true,
							Computed:    true,
							PlanModifiers: []planmodifier.Int64{
								int64planmodifier.UseStateForUnknown(),
							},
						},
						"auth_key": schema.StringAttribute{
							Description: "The authentication key of the CSP connection.",
							Optional:    true,
							Computed:    true,
							Sensitive:   true,
							PlanModifiers: []planmodifier.String{
								stringplanmodifier.UseStateForUnknown(),
							},
						},
						"customer_address": schema.StringAttribute{
							Description: "The customer address of the CSP connection.",
							Optional:    true,
							Computed:    true,
							PlanModifiers: []planmodifier.String{
								stringplanmodifier.UseStateForUnknown(),
							},
						},
						"id": schema.Int64Attribute{
							Description: "The ID of the CSP connection.",
							Optional:    true,
							Computed:    true,
							PlanModifiers: []planmodifier.Int64{
								int64planmodifier.UseStateForUnknown(),
							},
						},
						"peer_asn": schema.Int64Attribute{
							Description: "The peer ASN of the CSP connection.",
							Optional:    true,
							Computed:    true,
							PlanModifiers: []planmodifier.Int64{
								int64planmodifier.UseStateForUnknown(),
							},
						},
						"type": schema.StringAttribute{
							Description: "The type of the AWS Virtual Interface.",
							Optional:    true,
							Computed:    true,
							PlanModifiers: []planmodifier.String{
								stringplanmodifier.UseStateForUnknown(),
							},
						},
						"vif_id": schema.StringAttribute{
							Description: "The ID of the AWS Virtual Interface.",
							Optional:    true,
							Computed:    true,
							PlanModifiers: []planmodifier.String{
								stringplanmodifier.UseStateForUnknown(),
							},
						},
						"connection_id": schema.StringAttribute{
							Description: "The hosted connection ID of the CSP connection.",
							Optional:    true,
							Computed:    true,
							PlanModifiers: []planmodifier.String{
								stringplanmodifier.UseStateForUnknown(),
							},
						},
						"managed": schema.BoolAttribute{
							Description: "Whether the CSP connection is managed.",
							Optional:    true,
							Computed:    true,
							PlanModifiers: []planmodifier.Bool{
								boolplanmodifier.UseStateForUnknown(),
							},
						},
						"service_key": schema.StringAttribute{
							Description: "The Azure service key of the CSP connection.",
							Optional:    true,
							Computed:    true,
							Sensitive:   true,
							PlanModifiers: []planmodifier.String{
								stringplanmodifier.UseStateForUnknown(),
							},
						},
						"csp_name": schema.StringAttribute{
							Description: "The name of the CSP connection.",
							Optional:    true,
							Computed:    true,
							PlanModifiers: []planmodifier.String{
								stringplanmodifier.UseStateForUnknown(),
							},
						},
						"pairing_key": schema.StringAttribute{
							Description: "The pairing key of the Google Cloud connection.",
							Optional:    true,
							Computed:    true,
							Sensitive:   true,
							PlanModifiers: []planmodifier.String{
								stringplanmodifier.UseStateForUnknown(),
							},
						},
						"ip_addresses": schema.ListAttribute{
							Description: "The IP addresses of the Virtual Router.",
							Optional:    true,
							Computed:    true,
							ElementType: types.StringType,
							PlanModifiers: []planmodifier.List{
								listplanmodifier.UseStateForUnknown(),
							},
						},
						"virtual_router_name": schema.StringAttribute{
							Description: "The name of the Virtual Router.",
							Optional:    true,
							Computed:    true,
							PlanModifiers: []planmodifier.String{
								stringplanmodifier.UseStateForUnknown(),
							},
						},
						"customer_ip6_network": schema.StringAttribute{
							Description: "The customer IPv6 network of the Transit VXC connection.",
							Optional:    true,
							Computed:    true,
							PlanModifiers: []planmodifier.String{
								stringplanmodifier.UseStateForUnknown(),
							},
						},
						"ipv4_gateway_address": schema.StringAttribute{
							Description: "The IPv4 gateway address of the Transit VXC connection.",
							Optional:    true,
							Computed:    true,
							PlanModifiers: []planmodifier.String{
								stringplanmodifier.UseStateForUnknown(),
							},
						},
						"ipv6_gateway_address": schema.StringAttribute{
							Description: "The IPv6 gateway address of the Transit VXC connection.",
							Optional:    true,
							Computed:    true,
							PlanModifiers: []planmodifier.String{
								stringplanmodifier.UseStateForUnknown(),
							},
						},
						"interfaces": schema.ListNestedAttribute{
							Description: "The interfaces of the MCR or NAT Gateway end of the VXC.",
							Computed:    true,
							NestedObject: schema.NestedAttributeObject{
								Attributes: map[string]schema.Attribute{
									"ip_addresses": schema.ListAttribute{
										Description: "The IP addresses of the interface, in CIDR notation.",
										Computed:    true,
										ElementType: types.StringType,
									},
									"ip_routes": schema.ListNestedAttribute{
										Description: "The static routes of the interface.",
										Computed:    true,
										NestedObject: schema.NestedAttributeObject{
											Attributes: map[string]schema.Attribute{
												"prefix": schema.StringAttribute{
													Description: "The prefix of the route.",
													Computed:    true,
												},
												"description": schema.StringAttribute{
													Description: "The description of the route.",
													Computed:    true,
												},
												"next_hop": schema.StringAttribute{
													Description: "The next hop of the route.",
													Computed:    true,
												},
											},
										},
									},
									"nat_ip_addresses": schema.ListAttribute{
										Description: "The NAT IP addresses of an MCR interface. The provider does not read NAT Gateway address pools.",
										Computed:    true,
										ElementType: types.StringType,
									},
									"bgp_connections": schema.ListNestedAttribute{
										Description: "The BGP connections of the interface. The provider leaves out the BGP password.",
										Computed:    true,
										NestedObject: schema.NestedAttributeObject{
											Attributes: map[string]schema.Attribute{
												"peer_type": schema.StringAttribute{
													Description: "The default BGP routing policy of the BGP connection: `NON_CLOUD`, `PRIV_CLOUD`, or `PUB_CLOUD`.",
													Computed:    true,
												},
												"peer_asn": schema.Int64Attribute{
													Description: "The ASN of the BGP peer.",
													Computed:    true,
												},
												"local_asn": schema.Int64Attribute{
													Description: "The local ASN of the BGP connection.",
													Computed:    true,
												},
												"local_ip_address": schema.StringAttribute{
													Description: "The local IP address of the BGP connection.",
													Computed:    true,
												},
												"peer_ip_address": schema.StringAttribute{
													Description: "The IP address of the BGP peer.",
													Computed:    true,
												},
												"shutdown": schema.BoolAttribute{
													Description: "Whether the BGP connection is shut down.",
													Computed:    true,
												},
												"description": schema.StringAttribute{
													Description: "The description of the BGP connection.",
													Computed:    true,
												},
												"med_in": schema.Int64Attribute{
													Description: "The MED applied to routes received from the peer.",
													Computed:    true,
												},
												"med_out": schema.Int64Attribute{
													Description: "The MED applied to routes advertised to the peer.",
													Computed:    true,
												},
												"bfd_enabled": schema.BoolAttribute{
													Description: "Whether BFD is enabled on the BGP connection.",
													Computed:    true,
												},
												"as_override": schema.BoolAttribute{
													Description: "Whether AS override is enabled on the BGP connection.",
													Computed:    true,
												},
												"export_policy": schema.StringAttribute{
													Description: "The export policy of the BGP connection.",
													Computed:    true,
												},
												"import_whitelist_id": schema.Int64Attribute{
													Description: "The ID of the prefix filter list that permits imported routes.",
													Computed:    true,
												},
												"import_blacklist_id": schema.Int64Attribute{
													Description: "The ID of the prefix filter list that denies imported routes.",
													Computed:    true,
												},
												"export_whitelist_id": schema.Int64Attribute{
													Description: "The ID of the prefix filter list that permits exported routes.",
													Computed:    true,
												},
												"export_blacklist_id": schema.Int64Attribute{
													Description: "The ID of the prefix filter list that denies exported routes.",
													Computed:    true,
												},
												"as_path_prepend_count": schema.Int64Attribute{
													Description: "The number of times the router prepends the local ASN to the routes it advertises on this BGP connection.",
													Computed:    true,
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
			"resource_tags": schema.MapAttribute{
				Description: resourceTagsDescription,
				Optional:    true,
				ElementType: types.StringType,
				PlanModifiers: []planmodifier.Map{
					mapplanmodifier.UseStateForUnknown(),
				},
			},
			"contract_start_date": schema.StringAttribute{
				Description: "The date the contract starts. This value is managed by the Megaport API and may be updated when the VXC is provisioned or when contract terms change. During import, this field may show as changing from unknown to its actual value - this is expected behavior.",
				Computed:    true,
			},
			"contract_end_date": schema.StringAttribute{
				Description: "The date the contract ends. This value is calculated by the Megaport API based on the contract start date and term. During import, this field may show as changing from unknown to its actual value - this is expected behavior.",
				Computed:    true,
			},
			"company_uid": schema.StringAttribute{
				Description: "The UID of the company the product is associated with.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"company_name": schema.StringAttribute{
				Description: "The name of the company the product is associated with.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"locked": schema.BoolAttribute{
				Description: "Whether the product is locked.",
				Computed:    true,
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"admin_locked": schema.BoolAttribute{
				Description: "Whether the product is admin locked.",
				Computed:    true,
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"attribute_tags": schema.MapAttribute{
				Description: "The attribute tags associated with the product.",
				Computed:    true,
				ElementType: types.StringType,
				PlanModifiers: []planmodifier.Map{
					mapplanmodifier.UseStateForUnknown(),
				},
			},
			"cancelable": schema.BoolAttribute{
				Description: "Whether the product is cancelable.",
				Computed:    true,
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"a_end": schema.SingleNestedAttribute{
				Description: "The current A-End configuration of the VXC.",
				Required:    true,
				Attributes: map[string]schema.Attribute{
					"owner_uid": schema.StringAttribute{
						Description: "The owner UID of the A-End configuration.",
						Computed:    true,
						PlanModifiers: []planmodifier.String{
							stringplanmodifier.UseStateForUnknown(),
						},
					},
					"requested_product_uid": schema.StringAttribute{
						Description: "The Product UID requested by the user for the A-End configuration. Note: For cloud provider connections, the actual Product UID may differ from the requested UID due to Megaport's automatic port assignment for partner ports. This is expected behavior and ensures proper connectivity.",
						Required:    true,
						// PlanModifiers: []planmodifier.String{
						// 	stringplanmodifier.RequiresReplaceIf(
						// 		func(ctx context.Context, sr planmodifier.StringRequest, rrifr *stringplanmodifier.RequiresReplaceIfFuncResponse) {
						// 			if sr.PlanValue.IsUnknown() {
						// 				rrifr.RequiresReplace = true
						// 			}
						// 		},
						// 		"This modifier will replace the VXC if the new `requested_product_uid` is unknown. This allows the provider to better handle situations when the connected product (Port, MVE, MCR) is being replaced. To avoid replacement, make sure the new `requested_product_uid` is a known value (i.e. an existing product in the state).",
						// 		"This modifier will replace the VXC if the new `requested_product_uid` is unknown. This allows the provider to better handle situations when the connected product (Port, MVE, MCR) is being replaced. To avoid replacement, make sure the new `requested_product_uid` is a known value (i.e. an existing product in the state).",
						// 	),
						// 	stringplanmodifier.UseStateForUnknown(),
						// },
					},
					"current_product_uid": schema.StringAttribute{
						Description: "The current product UID of the A-End configuration. The Megaport API may change a Partner Port from the Requested Port to a different Port in the same location and diversity zone.",
						Optional:    true,
						Computed:    true,
					},
					"product_name": schema.StringAttribute{
						Description: "The product name of the A-End configuration.",
						Computed:    true,
					},
					"location_id": schema.Int64Attribute{
						Description: "The location ID of the A-End configuration.",
						Computed:    true,
					},
					"location": schema.StringAttribute{
						Description: "The location of the A-End configuration.",
						Computed:    true,
					},
					"ordered_vlan": schema.Int64Attribute{
						Description: "The customer-ordered unique VLAN ID of the A-End configuration. Values can range from 2 to 4093. If this value is set to 0, or not included, the Megaport system allocates a valid VLAN ID to the A-End configuration.  To set this VLAN to untagged, set the VLAN value to -1. Please note that if the A-End ordered_vlan is set to -1, the Megaport API will not allow for the A-End inner_vlan field to be set as the VLAN for this end configuration will be untagged. Before ordering, the provider fails early if this VLAN is already taken on the A-End port. That check covers Megaport ports only, not MCR or MVE ends, and is skipped for partner-configured connections. It is per-port, so an order can still be rejected when the VLAN is in use on a sibling port in a partner's capacity group.",
						Optional:    true,
						Computed:    true,
						Validators:  []validator.Int64{int64validator.Between(-1, 4093), int64validator.NoneOf(1)},
						PlanModifiers: []planmodifier.Int64{
							int64planmodifier.UseStateForUnknown(),
						},
					},
					"vlan": schema.Int64Attribute{
						Description: "The current VLAN of the A-End configuration. May be different from the A-End ordered VLAN if the system allocated a different VLAN. Values can range from 2 to 4093. If the A-End ordered_vlan was set to 0, the Megaport system allocated a valid VLAN. If the A-End ordered_vlan was set to -1, the Megaport system will automatically set this value to null.",
						Computed:    true,
					},
					"inner_vlan": schema.Int64Attribute{
						Description: "The inner VLAN of the A-End configuration. This field is also used to specify the customer-side VLAN for Azure ExpressRoute single peering configurations. If the A-End ordered_vlan is untagged and set as -1, this field cannot be set by the API, as the VLAN of the A-End is designated as untagged. Note: Setting inner_vlan to 0 for auto-assignment is not currently supported by the provider. This is a known limitation that will be resolved in a future release.",
						Optional:    true,
						Computed:    true,
						Validators:  []validator.Int64{int64validator.Between(-1, 4093), int64validator.NoneOf(1), int64validator.NoneOf(0)},
						PlanModifiers: []planmodifier.Int64{
							int64planmodifier.UseStateForUnknown(),
						},
					},
					"vnic_index": schema.Int64Attribute{
						Description: "The network interface index of the A-End configuration. An MVE A-End ordered with no index uses the first vNIC (index 0).",
						Optional:    true,
						Computed:    true,
						PlanModifiers: []planmodifier.Int64{
							int64planmodifier.UseStateForUnknown(),
						},
					},
					"secondary_name": schema.StringAttribute{
						Description: "The secondary name of the A-End configuration.",
						Computed:    true,
						PlanModifiers: []planmodifier.String{
							stringplanmodifier.UseStateForUnknown(),
						},
					},
				},
			},
			"b_end": schema.SingleNestedAttribute{
				Description: "The current B-End configuration of the VXC.",
				Required:    true,
				Attributes: map[string]schema.Attribute{
					"owner_uid": schema.StringAttribute{
						Description: "The owner UID of the B-End configuration.",
						Computed:    true,
						PlanModifiers: []planmodifier.String{
							stringplanmodifier.UseStateForUnknown(),
						},
					},
					"requested_product_uid": schema.StringAttribute{
						Description: "The Product UID of the B-End product. For partner connections (AWS, Google, etc.), use the `megaport_partner` data source to look up the correct UID. For Google connections this field is especially important: Google exposes multiple partner ports across different locations and diversity zones, so omitting it allows the API to select any available port — which may be in an unexpected region. Set this to a specific Google partner port UID to control the on-ramp location and diversity zone. The value stored in state may differ from the requested UID when Megaport rotates a partner port within the same location and diversity zone.",
						Optional:    true,
						Computed:    true,
						// PlanModifiers: []planmodifier.String{
						// 	stringplanmodifier.RequiresReplaceIf(
						// 		func(ctx context.Context, sr planmodifier.StringRequest, rrifr *stringplanmodifier.RequiresReplaceIfFuncResponse) {
						// 			if sr.PlanValue.IsUnknown() {
						// 				rrifr.RequiresReplace = true
						// 			}
						// 		},
						// 		"This modifier will replace the VXC if the new `requested_product_uid` is unknown. This allows the provider to better handle situations when the connected product (Port, MVE, MCR) is being replaced. To avoid replacement, make sure the new `requested_product_uid` is a known value (i.e. an existing product in the state).",
						// 		"This modifier will replace the VXC if the new `requested_product_uid` is unknown. This allows the provider to better handle situations when the connected product (Port, MVE, MCR) is being replaced. To avoid replacement, make sure the new `requested_product_uid` is a known value (i.e. an existing product in the state).",
						// 	),
						// 	stringplanmodifier.UseStateForUnknown(),
						// },
					},
					"current_product_uid": schema.StringAttribute{
						Description: "The current product UID of the B-End configuration. The Megaport API may change a Partner Port on the end configuration from the Requested Port UID to a different Port in the same location and diversity zone.",
						Optional:    true,
						Computed:    true,
					},
					"product_name": schema.StringAttribute{
						Description: "The product name of the B-End configuration.",
						Computed:    true,
					},
					"location_id": schema.Int64Attribute{
						Description: "The location ID of the B-End configuration.",
						Computed:    true,
					},
					"location": schema.StringAttribute{
						Description: "The location of the B-End configuration.",
						Computed:    true,
					},
					"ordered_vlan": schema.Int64Attribute{
						Description: "The customer-ordered unique VLAN ID of the B-End configuration. Values can range from 2 to 4093. If this value is set to 0, or not included, the Megaport system allocates a valid VLAN ID to the B-End configuration.  To set this VLAN to untagged, set the VLAN value to -1. Please note that if the B-End ordered_vlan is set to -1, the Megaport API will not allow for the B-End inner_vlan field to be set as the VLAN for this end configuration will be untagged. Before ordering, the provider fails early if this VLAN is already taken on the B-End port. That check covers Megaport ports only, not MCR or MVE ends, and is skipped for partner-configured connections and when a service key sets the B-End port. It is per-port, so an order can still be rejected when the VLAN is in use on a sibling port in a partner's capacity group. A cloud or transit B-End cannot change this VLAN after the order, and a plan that changes it fails.",
						Optional:    true,
						Computed:    true,
						Validators:  []validator.Int64{int64validator.Between(-1, 4093), int64validator.NoneOf(1)},
						PlanModifiers: []planmodifier.Int64{
							int64planmodifier.UseStateForUnknown(),
						},
					},
					"vlan": schema.Int64Attribute{
						Description: "The current VLAN of the B-End configuration. May be different from the B-End ordered VLAN if the system allocated a different VLAN. Values can range from 2 to 4093. If the B-End ordered_vlan was set to 0, the Megaport system allocated a valid VLAN. If the B-End ordered_vlan was set to -1, the Megaport system will automatically set this value to null.",
						Computed:    true,
					},
					"inner_vlan": schema.Int64Attribute{
						Description: "The inner VLAN of the B-End configuration. This field is also used to specify the customer-side VLAN for Azure ExpressRoute single peering configurations. If the B-End ordered_vlan is untagged and set as -1, this field cannot be set by the API, as the VLAN of the B-End is designated as untagged. Note: Setting inner_vlan to 0 for auto-assignment is not currently supported by the provider. This is a known limitation that will be resolved in a future release. A cloud or transit B-End other than Azure cannot change this VLAN after the order, and a plan that changes it fails.",
						Optional:    true,
						Computed:    true,
						Validators:  []validator.Int64{int64validator.Between(-1, 4093), int64validator.NoneOf(1), int64validator.NoneOf(0)},
						PlanModifiers: []planmodifier.Int64{
							int64planmodifier.UseStateForUnknown(),
						},
					},
					"vnic_index": schema.Int64Attribute{
						Description: "The network interface index of the B-End configuration. An MVE B-End ordered with no index uses the first vNIC (index 0).",
						Optional:    true,
						Computed:    true,
						PlanModifiers: []planmodifier.Int64{
							int64planmodifier.UseStateForUnknown(),
						},
					},
					"secondary_name": schema.StringAttribute{
						Description: "The secondary name of the B-End configuration.",
						Computed:    true,
						PlanModifiers: []planmodifier.String{
							stringplanmodifier.UseStateForUnknown(),
						},
					},
				},
			},
			"a_end_partner_config": schema.SingleNestedAttribute{
				Description: `The partner configuration of the A-End order configuration. Contains CSP and/or BGP Configuration settings. Set only the nested configuration block that "partner" names. The plan fails on any other block. The provider sends a change to a "vrouter", "transit", or "a-end" configuration. A "vrouter" configuration added or changed after an import is sent to the API and applied in place. The provider does not send a cloud partner configuration on update, so changing one fails the apply and leaves the VXC alone. Removing this block from a live VXC also fails the apply. On import, the provider rebuilds a "vrouter" configuration from the API. It leaves the BGP password out of that rebuild, records peer_type and local_asn as the API reports them, so a configuration that omits either shows a change on the next plan, and some interface and BGP settings cannot be read at all. The import warns about each one, so read those warnings before the next apply. Other partner types are not populated on import. Adding a cloud partner configuration after an import records it in Terraform state, and the provider warns that it does not send it. To change a recorded cloud partner configuration, replace the VXC.`,
				Optional:    true,
				Attributes: map[string]schema.Attribute{
					"partner": schema.StringAttribute{
						Description: "The partner of the partner configuration.",
						Required:    true,
						Validators: []validator.String{
							stringvalidator.OneOf("aws", "azure", "google", "oracle", "ibm", "vrouter", "transit", "a-end"),
						},
					},
					"aws_config":           awsPartnerConfigSchema,
					"azure_config":         azurePartnerConfigSchema,
					"google_config":        googlePartnerConfigSchema,
					"ibm_config":           ibmPartnerConfigSchema,
					"oracle_config":        oraclePartnerConfigSchema,
					"vrouter_config":       vrouterPartnerConfigSchema,
					"partner_a_end_config": aEndPartnerConfigSchema,
				},
			},
			"b_end_partner_config": schema.SingleNestedAttribute{
				Description: `The partner configuration of the B-End order configuration. Contains CSP and/or BGP Configuration settings. Set only the nested configuration block that "partner" names. The plan fails on any other block. The provider sends a change to a "vrouter" configuration only. A "vrouter" configuration added or changed after an import is sent to the API and applied in place. The provider does not send a cloud partner or "transit" configuration on update, so changing one fails the apply and leaves the VXC alone. Removing this block from a live VXC also fails the apply. On import, the provider rebuilds a "vrouter" configuration from the API. It leaves the BGP password out of that rebuild, records peer_type and local_asn as the API reports them, so a configuration that omits either shows a change on the next plan, and some interface and BGP settings cannot be read at all. The import warns about each one, so read those warnings before the next apply. The import also records a "transit" configuration when the B-End is a transit connection, and rebuilds an "aws", "azure", "google", or "oracle" configuration from the API. That rebuild records the settings a configuration has to carry, plus prefixes on an AWS configuration when the API reports one, and leaves the ones the cloud assigns null: asn, amazon_asn, auth_key, customer_ip_address, and amazon_ip_address on an AWS configuration, those same settings plus type and prefixes on an AWS hosted connection, and port_choice and peers on an Azure configuration. The import warns about each group, so read those warnings before the next apply. An "ibm" configuration is not populated on import. Adding a cloud partner configuration after an import, or setting a value the import left null, records it in Terraform state, and the provider warns that it does not send it. To change a recorded cloud partner configuration, replace the VXC.`,
				Optional:    true,
				Attributes: map[string]schema.Attribute{
					"partner": schema.StringAttribute{
						Description: "The partner of the partner configuration.",
						Required:    true,
						Validators: []validator.String{
							stringvalidator.OneOf("aws", "azure", "google", "oracle", "ibm", "transit", "vrouter"),
						},
					},
					"aws_config":           awsPartnerConfigSchema,
					"azure_config":         azurePartnerConfigSchema,
					"google_config":        googlePartnerConfigSchema,
					"ibm_config":           ibmPartnerConfigSchema,
					"oracle_config":        oraclePartnerConfigSchema,
					"vrouter_config":       vrouterPartnerConfigSchema,
					"partner_a_end_config": aEndPartnerConfigSchema,
				},
			},
		},
	}
}

// The nested block each partner value configures. "transit" configures none.
var vxcPartnerConfigBlocks = map[string]string{
	"aws":     "aws_config",
	"azure":   "azure_config",
	"google":  "google_config",
	"ibm":     "ibm_config",
	"oracle":  "oracle_config",
	"vrouter": "vrouter_config",
	"a-end":   "partner_a_end_config",
	"transit": "",
}

// The order never sends a block the partner value does not configure, and the
// state the provider records leaves it out, so the apply fails after the buy.
func validateVXCPartnerConfigBlocks(ctx context.Context, attribute string, partnerConfig types.Object, diags *diag.Diagnostics) {
	if partnerConfig.IsNull() || partnerConfig.IsUnknown() {
		return
	}

	var model vxcPartnerConfigurationModel
	modelDiags := partnerConfig.As(ctx, &model, basetypes.ObjectAsOptions{})
	diags.Append(modelDiags...)
	if modelDiags.HasError() {
		return
	}

	if model.Partner.IsNull() || model.Partner.IsUnknown() {
		return
	}
	partner := model.Partner.ValueString()
	expected, known := vxcPartnerConfigBlocks[partner]
	if !known {
		// An unrecognized partner is the OneOf validator's error to report.
		return
	}

	blocks := []struct {
		name  string
		value types.Object
	}{
		{"aws_config", model.AWSPartnerConfig},
		{"azure_config", model.AzurePartnerConfig},
		{"google_config", model.GooglePartnerConfig},
		{"ibm_config", model.IBMPartnerConfig},
		{"oracle_config", model.OraclePartnerConfig},
		{"vrouter_config", model.VrouterPartnerConfig},
		{"partner_a_end_config", model.PartnerAEndConfig},
	}

	uses := fmt.Sprintf("Partner %q uses %s.", partner, expected)
	if expected == "" {
		uses = fmt.Sprintf("Partner %q uses no configuration block.", partner)
	}

	for _, block := range blocks {
		if block.name == expected || block.value.IsNull() || block.value.IsUnknown() {
			continue
		}
		diags.AddError(
			"Invalid VXC partner configuration",
			fmt.Sprintf("%s sets %s. %s Remove %s, or change partner.", attribute, block.name, uses, block.name),
		)
	}
}

// Create a new resource.
func (r *vxcResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	// Retrieve values from plan
	var plan vxcResourceModel
	diags := req.Plan.Get(ctx, &plan)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	checkAWSBGPPassword(ctx, plan.AEndPartnerConfig, plan.BEndPartnerConfig, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	buyReq := &megaport.BuyVXCRequest{
		VXCName:    plan.Name.ValueString(),
		Term:       int(plan.ContractTermMonths.ValueInt64()),
		RateLimit:  int(plan.RateLimit.ValueInt64()),
		PromoCode:  plan.PromoCode.ValueString(),
		CostCentre: plan.CostCentre.ValueString(),
		ServiceKey: plan.ServiceKey.ValueString(),

		// Don't wait inside BuyVXC — on wait failure it discards the UID,
		// orphaning the ordered VXC. We persist the UID to state first,
		// then wait ourselves (see waitForVXCProvision below).
		WaitForProvision: false,
	}

	var serviceKeyBEndUID string
	if !plan.ServiceKey.IsNull() && !plan.ServiceKey.IsUnknown() {
		// If a service key is provided, we should look up the product UID pertaining to that service key and use that B-End Product UID
		serviceKeyRes, err := r.client.ServiceKeyService.GetServiceKey(ctx, plan.ServiceKey.ValueString())
		if err != nil {
			resp.Diagnostics.AddError(
				"Error creating VXC",
				"Could not create VXC with name "+plan.Name.ValueString()+": looking up Service Key failed: "+err.Error(),
			)
			return
		}
		if serviceKeyRes.ProductUID == "" {
			resp.Diagnostics.AddError(
				"Error creating VXC",
				"Could not create VXC with name "+plan.Name.ValueString()+": the provided Service Key is not associated with a Product",
			)
			return
		}
		serviceKeyBEndUID = serviceKeyRes.ProductUID
	}

	if !plan.Shutdown.IsNull() {
		buyReq.Shutdown = plan.Shutdown.ValueBool()
	}

	if !plan.ResourceTags.IsNull() {
		tagMap, tagDiags := toResourceTagMap(ctx, plan.ResourceTags)
		resp.Diagnostics.Append(tagDiags...)
		if resp.Diagnostics.HasError() {
			return
		}
		buyReq.ResourceTags = tagMap
	}

	aEndObj := plan.AEndConfiguration
	bEndObj := plan.BEndConfiguration

	var a vxcEndConfigurationModel
	aEndDiags := aEndObj.As(ctx, &a, basetypes.ObjectAsOptions{})
	if aEndDiags.HasError() {
		resp.Diagnostics.Append(aEndDiags...)
		return
	}
	aEndConfig := &megaport.VXCOrderEndpointConfiguration{
		ProductUID: a.RequestedProductUID.ValueString(),
		VLAN:       int(a.VLAN.ValueInt64()),
	}
	buyReq.PortUID = a.RequestedProductUID.ValueString()

	if !a.OrderedVLAN.IsNull() {
		aEndConfig.VLAN = int(a.OrderedVLAN.ValueInt64())
	} else {
		aEndConfig.VLAN = 0
	}

	productType, _ := r.client.ProductService.GetProductType(ctx, a.RequestedProductUID.ValueString())

	resp.Diagnostics.Append(vlanAvailabilityPreflight(ctx, vlanPreflightInput{
		svc:              r.client.PortService,
		end:              "A-End",
		productUID:       a.RequestedProductUID.ValueString(),
		productType:      productType,
		orderedVLAN:      a.OrderedVLAN,
		currentVLAN:      types.Int64Null(),
		hasPartnerConfig: !plan.AEndPartnerConfig.IsNull(),
	})...)
	if resp.Diagnostics.HasError() {
		return
	}

	// An omitted vnic_index plans as unknown, not null, and orders on vNIC 0.
	if !a.InnerVLAN.IsNull() || !a.NetworkInterfaceIndex.IsNull() {
		vxcOrderMVEConfig := &megaport.VXCOrderMVEConfig{}
		if !a.InnerVLAN.IsNull() {
			vxcOrderMVEConfig.InnerVLAN = int(a.InnerVLAN.ValueInt64())
		}
		if !a.NetworkInterfaceIndex.IsNull() {
			vxcOrderMVEConfig.NetworkInterfaceIndex = int(a.NetworkInterfaceIndex.ValueInt64())
		}
		aEndConfig.VXCOrderMVEConfig = vxcOrderMVEConfig
	}

	if !plan.AEndPartnerConfig.IsNull() {
		var aPartnerConfig vxcPartnerConfigurationModel
		aPartnerDiags := plan.AEndPartnerConfig.As(ctx, &aPartnerConfig, basetypes.ObjectAsOptions{
			UnhandledNullAsEmpty:    true,
			UnhandledUnknownAsEmpty: true,
		})
		resp.Diagnostics.Append(aPartnerDiags...)
		switch aPartnerConfig.Partner.ValueString() {
		case "aws":
			if aPartnerConfig.AWSPartnerConfig.IsNull() {
				resp.Diagnostics.AddError(
					"Error creating VXC",
					"Could not create VXC with name "+plan.Name.ValueString()+": AWS Partner configuration is required",
				)
				return
			}
			var awsConfig vxcPartnerConfigAWSModel
			awsDiags := aPartnerConfig.AWSPartnerConfig.As(ctx, &awsConfig, basetypes.ObjectAsOptions{})
			if awsDiags.HasError() {
				resp.Diagnostics.Append(awsDiags...)
				return
			}
			if awsConfig.ConnectType.ValueString() == "AWS" {
				// Only allow type of "public", "private", or "transit" for AWS VIFs
				if awsConfig.Type.ValueString() != "public" && awsConfig.Type.ValueString() != "private" && awsConfig.Type.ValueString() != "transit" {
					resp.Diagnostics.AddError(
						"Error creating VXC",
						"Could not create VXC with name "+plan.Name.ValueString()+": AWS Connect Type must be public, private, or transit",
					)
					return
				}
			}
			awsDiags, partnerConfig, partnerConfigObj := createAWSPartnerConfig(ctx, awsConfig)
			if awsDiags.HasError() {
				resp.Diagnostics.Append(awsDiags...)
				return
			}
			plan.AEndPartnerConfig = partnerConfigObj
			aEndConfig.PartnerConfig = partnerConfig
		case "azure":
			if aPartnerConfig.AzurePartnerConfig.IsNull() {
				resp.Diagnostics.AddError(
					"Error creating VXC",
					"Could not create VXC with name "+plan.Name.ValueString()+": Azure Partner configuration is required",
				)
				return
			}
			var azureConfig vxcPartnerConfigAzureModel
			azureDiags := aPartnerConfig.AzurePartnerConfig.As(ctx, &azureConfig, basetypes.ObjectAsOptions{})
			if azureDiags.HasError() {
				resp.Diagnostics.Append(azureDiags...)
				return
			}
			azureDiags, azurePartnerConfig, partnerConfigObj := createAzurePartnerConfig(ctx, azureConfig)
			if azureDiags.HasError() {
				resp.Diagnostics.Append(azureDiags...)
				return
			}
			if aEndConfig.ProductUID == "" {
				partnerPortReq := &megaport.ListPartnerPortsRequest{
					Key:     azureConfig.ServiceKey.ValueString(),
					Partner: "AZURE",
				}
				partnerPortRes, err := r.client.VXCService.ListPartnerPorts(ctx, partnerPortReq)
				if err != nil {
					resp.Diagnostics.AddError(
						"Error creating VXC",
						fmt.Sprintf("Could not create %s, there was an error looking up partner ports: %s", plan.Name.ValueString(), err.Error()),
					)
					return
				}
				// find primary or secondary port
				for _, port := range partnerPortRes.Data.Megaports {
					p := &port
					if p.Type == azureConfig.PortChoice.ValueString() {
						aEndConfig.ProductUID = p.ProductUID
					}
				}
				if aEndConfig.ProductUID == "" {
					resp.Diagnostics.AddError(
						"Error creating VXC",
						fmt.Sprintf("Could not find azure port with type: %s", azureConfig.PortChoice.ValueString()),
					)
					return
				}
			}

			plan.AEndPartnerConfig = partnerConfigObj
			aEndConfig.PartnerConfig = azurePartnerConfig
		case "google":
			if aPartnerConfig.GooglePartnerConfig.IsNull() {
				resp.Diagnostics.AddError(
					"Error creating VXC",
					"Could not create VXC with name "+plan.Name.ValueString()+": Google Partner configuration is required",
				)
				return
			}
			var googleConfig vxcPartnerConfigGoogleModel
			googleDiags := aPartnerConfig.GooglePartnerConfig.As(ctx, &googleConfig, basetypes.ObjectAsOptions{})
			if googleDiags.HasError() {
				resp.Diagnostics.Append(googleDiags...)
				return
			}
			googleDiags, googlePartnerConfig, partnerConfigObj := createGooglePartnerConfig(ctx, googleConfig)
			if googleDiags.HasError() {
				resp.Diagnostics.Append(googleDiags...)
				return
			}
			if aEndConfig.ProductUID == "" {
				partnerPortReq := &megaport.LookupPartnerPortsRequest{
					Key:       googleConfig.PairingKey.ValueString(),
					PortSpeed: int(plan.RateLimit.ValueInt64()),
					Partner:   "GOOGLE",
				}
				partnerPortReq.ProductID = a.RequestedProductUID.ValueString()
				partnerPortRes, err := r.client.VXCService.LookupPartnerPorts(ctx, partnerPortReq)
				if err != nil {
					resp.Diagnostics.AddError(
						"Error creating VXC",
						fmt.Sprintf("Could not create %s, there was an error looking up partner ports: %s", plan.Name.ValueString(), err.Error()),
					)
					return
				}
				aEndConfig.ProductUID = partnerPortRes.ProductUID
			}

			plan.AEndPartnerConfig = partnerConfigObj
			aEndConfig.PartnerConfig = googlePartnerConfig
		case "oracle":
			if aPartnerConfig.OraclePartnerConfig.IsNull() {
				resp.Diagnostics.AddError(
					"Error creating VXC",
					"Could not create VXC with name "+plan.Name.ValueString()+": Oracle Partner configuration is required",
				)
				return
			}
			var oracleConfig vxcPartnerConfigOracleModel
			oracleDiags := aPartnerConfig.OraclePartnerConfig.As(ctx, &oracleConfig, basetypes.ObjectAsOptions{})
			if oracleDiags.HasError() {
				resp.Diagnostics.Append(oracleDiags...)
				return
			}
			oracleDiags, oraclePartnerConfig, partnerConfigObj := createOraclePartnerConfig(ctx, oracleConfig)
			if oracleDiags.HasError() {
				resp.Diagnostics.Append(oracleDiags...)
				return
			}
			if aEndConfig.ProductUID == "" {
				partnerPortReq := &megaport.LookupPartnerPortsRequest{
					Key:       oracleConfig.VirtualCircuitId.ValueString(),
					PortSpeed: int(plan.RateLimit.ValueInt64()),
					Partner:   "ORACLE",
				}
				partnerPortReq.ProductID = a.RequestedProductUID.ValueString()

				partnerPortRes, err := r.client.VXCService.LookupPartnerPorts(ctx, partnerPortReq)
				if err != nil {
					resp.Diagnostics.AddError(
						"Error creating VXC",
						fmt.Sprintf("Could not create %s, there was an error looking up partner ports: %s", plan.Name.ValueString(), err.Error()),
					)
					return
				}
				aEndConfig.ProductUID = partnerPortRes.ProductUID
			}
			plan.AEndPartnerConfig = partnerConfigObj
			aEndConfig.PartnerConfig = oraclePartnerConfig
		case "ibm":
			if aPartnerConfig.IBMPartnerConfig.IsNull() {
				resp.Diagnostics.AddError(
					"Error creating VXC",
					"Could not create VXC with name "+plan.Name.ValueString()+": IBM Partner configuration is required",
				)
				return
			}
			var ibmConfig vxcPartnerConfigIbmModel
			ibmDiags := aPartnerConfig.IBMPartnerConfig.As(ctx, &ibmConfig, basetypes.ObjectAsOptions{})
			resp.Diagnostics.Append(ibmDiags...)
			if resp.Diagnostics.HasError() {
				return
			}
			ibmDiags, ibmPartnerConfig, partnerConfigObj := createIBMPartnerConfig(ctx, ibmConfig)
			if ibmDiags.HasError() {
				resp.Diagnostics.Append(ibmDiags...)
				return
			}
			plan.AEndPartnerConfig = partnerConfigObj
			aEndConfig.PartnerConfig = ibmPartnerConfig
		case "vrouter":
			if aPartnerConfig.VrouterPartnerConfig.IsNull() {
				resp.Diagnostics.AddError(
					"Error creating VXC",
					"Could not create VXC with name "+plan.Name.ValueString()+": Virtual router configuration is required",
				)
				return
			}
			var partnerConfigAEnd vxcPartnerConfigVrouterModel
			aEndDiags := aPartnerConfig.VrouterPartnerConfig.As(ctx, &partnerConfigAEnd, basetypes.ObjectAsOptions{})
			if aEndDiags.HasError() {
				resp.Diagnostics.Append(aEndDiags...)
				return
			}
			prefixFilterList, err := r.vrouterPrefixFilterListsForEndpoint(ctx, a.RequestedProductUID.ValueString())
			if err != nil {
				resp.Diagnostics.AddError(
					"Error creating VXC",
					"Could not create VXC with name "+plan.Name.ValueString()+": "+err.Error(),
				)
				return
			}

			psks, pskDiags := ipSecPreSharedKeysFromConfig(ctx, req.Config, "a_end_partner_config", len(partnerConfigAEnd.Interfaces.Elements()))
			resp.Diagnostics.Append(pskDiags...)
			if resp.Diagnostics.HasError() {
				return
			}
			vrouterDiags, vrouterMegaportConfig, partnerConfigObj := createVrouterPartnerConfig(ctx, partnerConfigAEnd, prefixFilterList, psks)
			if vrouterDiags.HasError() {
				resp.Diagnostics.Append(vrouterDiags...)
				return
			}
			plan.AEndPartnerConfig = partnerConfigObj
			aEndConfig.PartnerConfig = vrouterMegaportConfig
		case "a-end":
			if aPartnerConfig.PartnerAEndConfig.IsNull() {
				resp.Diagnostics.AddError(
					"Error creating VXC",
					"Could not create VXC with name "+plan.Name.ValueString()+": A-End Partner configuration is required",
				)
				return
			}
			var partnerConfigAEnd vxcPartnerConfigAEndModel
			aEndDiags := aPartnerConfig.PartnerAEndConfig.As(ctx, &partnerConfigAEnd, basetypes.ObjectAsOptions{})
			if aEndDiags.HasError() {
				resp.Diagnostics.Append(aEndDiags...)
				return
			}
			prefixFilterList, err := r.vrouterPrefixFilterListsForEndpoint(ctx, a.RequestedProductUID.ValueString())
			if err != nil {
				resp.Diagnostics.AddError(
					"Error creating VXC",
					"Could not create VXC with name "+plan.Name.ValueString()+": "+err.Error(),
				)
				return
			}
			aEndDiags, aEndMegaportConfig, partnerConfigObj := createAEndPartnerConfig(ctx, partnerConfigAEnd, prefixFilterList)
			if aEndDiags.HasError() {
				resp.Diagnostics.Append(aEndDiags...)
				return
			}

			plan.AEndPartnerConfig = partnerConfigObj
			aEndConfig.PartnerConfig = aEndMegaportConfig
		case "transit":
			transitDiags, transitPartnerConfig, partnerConfigObj := createTransitPartnerConfig(ctx)
			if transitDiags.HasError() {
				resp.Diagnostics.Append(transitDiags...)
				return
			}
			plan.AEndPartnerConfig = partnerConfigObj
			aEndConfig.PartnerConfig = transitPartnerConfig
		default:
			resp.Diagnostics.AddError(
				"Error creating VXC",
				"Could not create VXC with name "+plan.Name.ValueString()+": Partner configuration not supported",
			)
			return
		}
	}

	buyReq.AEndConfiguration = *aEndConfig

	var b vxcEndConfigurationModel
	bEndDiags := bEndObj.As(ctx, &b, basetypes.ObjectAsOptions{})
	if bEndDiags.HasError() {
		resp.Diagnostics.Append(bEndDiags...)
		return
	}
	bEndConfig := &megaport.VXCOrderEndpointConfiguration{
		ProductUID: b.RequestedProductUID.ValueString(),
		VLAN:       int(b.VLAN.ValueInt64()),
	}
	if serviceKeyBEndUID != "" {
		// If B End Requested Product UID was provided and it differs from the Service Key Product UID, warn that it is being overridden
		if b.RequestedProductUID.ValueString() != "" && b.RequestedProductUID.ValueString() != serviceKeyBEndUID {
			resp.Diagnostics.AddWarning(
				"Overriding B-End Product UID",
				"Overriding the requested B-End Product UID of "+b.RequestedProductUID.ValueString()+" with "+serviceKeyBEndUID+" based on the provided Service Key.",
			)
		}
		bEndConfig.ProductUID = serviceKeyBEndUID
	}
	if !b.OrderedVLAN.IsNull() {
		bEndConfig.VLAN = int(b.OrderedVLAN.ValueInt64())
	} else {
		bEndConfig.VLAN = 0
	}

	productType, _ = r.client.ProductService.GetProductType(ctx, b.RequestedProductUID.ValueString())

	// Skip when a service key redirected the order to a different B-End, since
	// the product type above was resolved for the port the user named, not the
	// one being ordered.
	if serviceKeyBEndUID == "" {
		resp.Diagnostics.Append(vlanAvailabilityPreflight(ctx, vlanPreflightInput{
			svc:              r.client.PortService,
			end:              "B-End",
			productUID:       b.RequestedProductUID.ValueString(),
			productType:      productType,
			orderedVLAN:      b.OrderedVLAN,
			currentVLAN:      types.Int64Null(),
			hasPartnerConfig: !plan.BEndPartnerConfig.IsNull(),
		})...)
		if resp.Diagnostics.HasError() {
			return
		}
	}

	// An omitted vnic_index plans as unknown, not null, and orders on vNIC 0.
	if !b.InnerVLAN.IsNull() || !b.NetworkInterfaceIndex.IsNull() {
		vxcOrderMVEConfig := &megaport.VXCOrderMVEConfig{}
		if !b.InnerVLAN.IsNull() {
			vxcOrderMVEConfig.InnerVLAN = int(b.InnerVLAN.ValueInt64())
		}
		if !b.NetworkInterfaceIndex.IsNull() {
			vxcOrderMVEConfig.NetworkInterfaceIndex = int(b.NetworkInterfaceIndex.ValueInt64())
		}
		bEndConfig.VXCOrderMVEConfig = vxcOrderMVEConfig
	}
	if !plan.BEndPartnerConfig.IsNull() {
		var bPartnerConfig vxcPartnerConfigurationModel
		bPartnerDiags := plan.BEndPartnerConfig.As(ctx, &bPartnerConfig, basetypes.ObjectAsOptions{})
		resp.Diagnostics.Append(bPartnerDiags...)
		switch bPartnerConfig.Partner.ValueString() {
		case "aws":
			if bPartnerConfig.AWSPartnerConfig.IsNull() {
				resp.Diagnostics.AddError(
					"Error creating VXC",
					"Could not create VXC with name "+plan.Name.ValueString()+": AWS Partner configuration is required",
				)
				return
			}
			var awsConfig vxcPartnerConfigAWSModel
			awsDiags := bPartnerConfig.AWSPartnerConfig.As(ctx, &awsConfig, basetypes.ObjectAsOptions{})
			if awsDiags.HasError() {
				resp.Diagnostics.Append(awsDiags...)
				return
			}
			if awsConfig.ConnectType.ValueString() == "AWS" {
				// Only allow type of "public", "private", or "transit" for AWS VIFs
				if awsConfig.Type.ValueString() != "public" && awsConfig.Type.ValueString() != "private" && awsConfig.Type.ValueString() != "transit" {
					resp.Diagnostics.AddError(
						"Error creating VXC",
						"Could not create VXC with name "+plan.Name.ValueString()+": AWS Connect Type must be public, private, or transit",
					)
					return
				}
			}
			awsDiags, partnerConfig, partnerConfigObj := createAWSPartnerConfig(ctx, awsConfig)
			if awsDiags.HasError() {
				resp.Diagnostics.Append(awsDiags...)
				return
			}
			plan.BEndPartnerConfig = partnerConfigObj
			bEndConfig.PartnerConfig = partnerConfig
		case "azure":
			if bPartnerConfig.AzurePartnerConfig.IsNull() {
				resp.Diagnostics.AddError(
					"Error creating VXC",
					"Could not create VXC with name "+plan.Name.ValueString()+": Azure Partner configuration is required",
				)
				return
			}
			var azureConfig vxcPartnerConfigAzureModel
			azureDiags := bPartnerConfig.AzurePartnerConfig.As(ctx, &azureConfig, basetypes.ObjectAsOptions{})
			if azureDiags.HasError() {
				resp.Diagnostics.Append(azureDiags...)
				return
			}

			azureDiags, azurePartnerConfig, partnerConfigObj := createAzurePartnerConfig(ctx, azureConfig)
			if azureDiags.HasError() {
				resp.Diagnostics.Append(azureDiags...)
				return
			}
			if bEndConfig.ProductUID == "" {
				partnerPortReq := &megaport.ListPartnerPortsRequest{
					Key:     azureConfig.ServiceKey.ValueString(),
					Partner: "AZURE",
				}
				partnerPortRes, err := r.client.VXCService.ListPartnerPorts(ctx, partnerPortReq)
				if err != nil {
					resp.Diagnostics.AddError(
						"Error creating VXC",
						fmt.Sprintf("Could not create %s, there was an error looking up partner ports: %s", plan.Name.ValueString(), err.Error()),
					)
					return
				}
				// find primary or secondary port
				for _, port := range partnerPortRes.Data.Megaports {
					p := &port
					if p.Type == azureConfig.PortChoice.ValueString() {
						bEndConfig.ProductUID = p.ProductUID
					}
				}
				if bEndConfig.ProductUID == "" {
					resp.Diagnostics.AddError(
						"Error creating VXC",
						fmt.Sprintf("Could not find azure port with type: %s", azureConfig.PortChoice.ValueString()),
					)
					return
				}
			}
			plan.BEndPartnerConfig = partnerConfigObj
			bEndConfig.PartnerConfig = azurePartnerConfig
		case "google":
			if bPartnerConfig.GooglePartnerConfig.IsNull() {
				resp.Diagnostics.AddError(
					"Error creating VXC",
					"Could not create VXC with name "+plan.Name.ValueString()+": Google Partner configuration is required",
				)
				return
			}
			var googleConfig vxcPartnerConfigGoogleModel
			googleDiags := bPartnerConfig.GooglePartnerConfig.As(ctx, &googleConfig, basetypes.ObjectAsOptions{})
			if googleDiags.HasError() {
				resp.Diagnostics.Append(googleDiags...)
				return
			}

			googleDiags, googlePartnerConfig, partnerConfigObj := createGooglePartnerConfig(ctx, googleConfig)
			if googleDiags.HasError() {
				resp.Diagnostics.Append(googleDiags...)
				return
			}
			if bEndConfig.ProductUID == "" {
				partnerPortReq := &megaport.LookupPartnerPortsRequest{
					Key:       googleConfig.PairingKey.ValueString(),
					PortSpeed: int(plan.RateLimit.ValueInt64()),
					Partner:   "GOOGLE",
				}
				if !b.RequestedProductUID.IsNull() {
					partnerPortReq.ProductID = b.RequestedProductUID.ValueString()
				}
				partnerPortRes, err := r.client.VXCService.LookupPartnerPorts(ctx, partnerPortReq)
				if err != nil {
					resp.Diagnostics.AddError(
						"Error creating VXC",
						fmt.Sprintf("Could not create %s, there was an error looking up partner ports: %s", plan.Name.ValueString(), err.Error()),
					)
					return
				}
				bEndConfig.ProductUID = partnerPortRes.ProductUID
			}

			plan.BEndPartnerConfig = partnerConfigObj
			bEndConfig.PartnerConfig = googlePartnerConfig
		case "oracle":
			if bPartnerConfig.OraclePartnerConfig.IsNull() {
				resp.Diagnostics.AddError(
					"Error creating VXC",
					"Could not create VXC with name "+plan.Name.ValueString()+": Oracle Partner configuration is required",
				)
				return
			}
			var oracleConfig vxcPartnerConfigOracleModel
			oracleDiags := bPartnerConfig.OraclePartnerConfig.As(ctx, &oracleConfig, basetypes.ObjectAsOptions{})
			if oracleDiags.HasError() {
				resp.Diagnostics.Append(oracleDiags...)
				return
			}
			oracleDiags, oraclePartnerConfig, partnerConfigObj := createOraclePartnerConfig(ctx, oracleConfig)
			if oracleDiags.HasError() {
				resp.Diagnostics.Append(oracleDiags...)
				return
			}
			if bEndConfig.ProductUID == "" {
				partnerPortReq := &megaport.LookupPartnerPortsRequest{
					Key:       oracleConfig.VirtualCircuitId.ValueString(),
					PortSpeed: int(plan.RateLimit.ValueInt64()),
					Partner:   "ORACLE",
				}
				if !b.RequestedProductUID.IsNull() {
					partnerPortReq.ProductID = b.RequestedProductUID.ValueString()
				}
				partnerPortRes, err := r.client.VXCService.LookupPartnerPorts(ctx, partnerPortReq)
				if err != nil {
					resp.Diagnostics.AddError(
						"Error creating VXC",
						fmt.Sprintf("Could not create %s, there was an error looking up partner ports: %s", plan.Name.ValueString(), err.Error()),
					)
					return
				}
				bEndConfig.ProductUID = partnerPortRes.ProductUID
			}

			plan.BEndPartnerConfig = partnerConfigObj
			bEndConfig.PartnerConfig = oraclePartnerConfig
		case "ibm":
			if bPartnerConfig.IBMPartnerConfig.IsNull() {
				resp.Diagnostics.AddError(
					"Error creating VXC",
					"Could not create VXC with name "+plan.Name.ValueString()+": IBM Partner configuration is required",
				)
				return
			}
			var ibmConfig vxcPartnerConfigIbmModel
			ibmDiags := bPartnerConfig.IBMPartnerConfig.As(ctx, &ibmConfig, basetypes.ObjectAsOptions{})
			resp.Diagnostics.Append(ibmDiags...)
			if resp.Diagnostics.HasError() {
				return
			}
			ibmDiags, ibmPartnerConfig, partnerConfigObj := createIBMPartnerConfig(ctx, ibmConfig)
			if ibmDiags.HasError() {
				resp.Diagnostics.Append(ibmDiags...)
				return
			}
			plan.BEndPartnerConfig = partnerConfigObj
			bEndConfig.PartnerConfig = ibmPartnerConfig
		case "transit":
			transitDiags, transitPartnerConfig, partnerConfigObj := createTransitPartnerConfig(ctx)
			if transitDiags.HasError() {
				resp.Diagnostics.Append(transitDiags...)
				return
			}
			plan.BEndPartnerConfig = partnerConfigObj
			bEndConfig.PartnerConfig = transitPartnerConfig
		case "vrouter":
			if bPartnerConfig.VrouterPartnerConfig.IsNull() {
				resp.Diagnostics.AddError(
					"Error creating VXC",
					"Could not create VXC with name "+plan.Name.ValueString()+": Virtual router configuration is required",
				)
				return
			}
			var partnerConfigBEnd vxcPartnerConfigVrouterModel
			bEndDiags := bPartnerConfig.VrouterPartnerConfig.As(ctx, &partnerConfigBEnd, basetypes.ObjectAsOptions{})
			if aEndDiags.HasError() {
				resp.Diagnostics.Append(bEndDiags...)
				return
			}
			prefixFilterList, err := r.vrouterPrefixFilterListsForEndpoint(ctx, b.RequestedProductUID.ValueString())
			if err != nil {
				resp.Diagnostics.AddError(
					"Error creating VXC",
					"Could not create VXC with name "+plan.Name.ValueString()+": "+err.Error(),
				)
				return
			}

			psks, pskDiags := ipSecPreSharedKeysFromConfig(ctx, req.Config, "b_end_partner_config", len(partnerConfigBEnd.Interfaces.Elements()))
			resp.Diagnostics.Append(pskDiags...)
			if resp.Diagnostics.HasError() {
				return
			}
			vrouterDiags, vrouterMegaportConfig, partnerConfigObj := createVrouterPartnerConfig(ctx, partnerConfigBEnd, prefixFilterList, psks)
			if vrouterDiags.HasError() {
				resp.Diagnostics.Append(vrouterDiags...)
				return
			}
			plan.BEndPartnerConfig = partnerConfigObj
			bEndConfig.PartnerConfig = vrouterMegaportConfig
		default:
			resp.Diagnostics.AddError(
				"Error creating VXC",
				"Could not create VXC with name "+plan.Name.ValueString()+": Partner configuration not supported",
			)
			return
		}
	}

	buyReq.BEndConfiguration = *bEndConfig

	err := r.client.VXCService.ValidateVXCOrder(ctx, buyReq)
	if err != nil {
		resp.Diagnostics.AddError(
			"Validation error while attempting to create VXC",
			withVLANFreeHint("Validation error while attempting to create VXC with name "+plan.Name.ValueString()+": "+err.Error(), err),
		)
		return
	}

	createdVXC, err := r.client.VXCService.BuyVXC(ctx, buyReq)
	if err != nil {
		resp.Diagnostics.AddError(
			"Error creating VXC",
			withVLANFreeHint("Could not order VXC with name "+plan.Name.ValueString()+": "+err.Error(), err),
		)
		return
	}

	createdID := createdVXC.TechnicalServiceUID
	waitErr := r.waitForVXCProvision(ctx, createdID, waitForTime, 30*time.Second)
	var pending *vxcPendingApprovalError
	if errors.As(waitErr, &pending) {
		resp.Diagnostics.AddWarning("VXC pending approval", vxcPendingApprovalWarning(plan.Name.ValueString(), createdID, pending.approval))
		waitErr = nil
	}
	if !saveCreatedUID(ctx, resp, "VXC", plan.Name.ValueString(), createdID, waitErr) {
		return
	}

	// get the created VXC
	vxc, err := r.client.VXCService.GetVXC(ctx, createdID)
	if err != nil {
		resp.Diagnostics.AddError(
			"Error reading newly created VXC",
			"VXC "+plan.Name.ValueString()+" ("+createdID+") was created but could not be read back: "+err.Error()+". Its UID has been saved to state.",
		)
		return
	}

	tags, err := r.client.VXCService.ListVXCResourceTags(ctx, createdID)
	if err != nil {
		resp.Diagnostics.AddError(
			"Error reading tags for newly created VXC",
			"VXC "+plan.Name.ValueString()+" ("+createdID+") was created but its tags could not be read: "+err.Error()+". Its UID has been saved to state.",
		)
		return
	}

	// update the plan with the VXC info
	// Pass &plan so that user-only fields (ordered_vlan, requested_product_uid,
	// vnic_index, partner configs) are preserved from the plan — the API may
	// not return them reliably immediately after create.
	apiDiags := plan.fromAPIVXC(ctx, vxc, tags, &plan)
	resp.Diagnostics.Append(apiDiags...)

	plan.LastUpdated = types.StringValue(time.Now().Format(time.RFC850))

	// Set state to fully populated data
	diags = resp.State.Set(ctx, plan)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
}

// waitForVXCProvision polls the VXC until it reaches a ready state, hits a
// terminal state, or the timeout elapses. Transient read errors are retried
// rather than aborting the wait, since the order has already been placed.
// An order still awaiting approval when the timeout elapses returns
// *vxcPendingApprovalError, so the caller can warn instead of failing.
func (r *vxcResource) waitForVXCProvision(ctx context.Context, uid string, timeoutAfter, pollInterval time.Duration) error {
	// The polls share this deadline so a stalled HTTP request can't hang
	// the wait past the overall timeout.
	pollCtx, cancel := context.WithTimeout(ctx, timeoutAfter)
	defer cancel()

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	// Set while a party still has to approve the order. The wait continues so an
	// approval granted inside the timeout still yields a deployed VXC.
	var pendingApproval *megaport.VXCApproval

	for {
		vxc, err := r.client.VXCService.GetVXC(pollCtx, uid)
		switch {
		case err != nil:
			tflog.Warn(ctx, "error polling VXC provisioning status, will retry", map[string]interface{}{
				"vxc_uid": uid,
				"error":   err.Error(),
			})
		case slices.Contains(megaport.SERVICE_STATE_READY, vxc.ProvisioningStatus):
			return nil
		// FAILED and the CANCELLED-family terminal states are checked before the
		// approval status so a rejected, expired, or cancelled order errors even if
		// a stale PENDING_* approval accompanies it.
		case vxc.ProvisioningStatus == vxcStatusFailed:
			return fmt.Errorf("VXC %s failed to provision (status %q); the order may have been rejected or expired unapproved", uid, vxc.ProvisioningStatus)
		case vxc.ProvisioningStatus == megaport.STATUS_DECOMMISSIONED || vxc.ProvisioningStatus == megaport.STATUS_CANCELLED || vxc.ProvisioningStatus == vxcStatusCancelledParent:
			return fmt.Errorf("VXC %s reached terminal state %q before provisioning", uid, vxc.ProvisioningStatus)
		case vxcOrderPendingApproval(vxc.VXCApproval):
			pendingApproval = vxc.VXCApproval
		default:
			// Approved, or never needed approval; it is provisioning normally.
			pendingApproval = nil
		}

		select {
		case <-pollCtx.Done():
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if pendingApproval != nil {
				return &vxcPendingApprovalError{approval: *pendingApproval}
			}
			return fmt.Errorf("time expired waiting for VXC %s to provision", uid)
		case <-ticker.C:
		}
	}
}

// waitForVXCDecommission polls the VXC until it reaches DECOMMISSIONED, so a
// destroy cannot report success while the service is still up and holding its
// VLAN. The API sets the terminal status inside the cancel call itself, so this
// normally settles on the first poll. A VXC left in CANCELLED means the network
// termination failed and the service is still live.
func (r *vxcResource) waitForVXCDecommission(ctx context.Context, uid string, timeoutAfter, pollInterval time.Duration) error {
	// The polls share this deadline so a stalled HTTP request can't hang
	// the wait past the overall timeout.
	pollCtx, cancel := context.WithTimeout(ctx, timeoutAfter)
	defer cancel()

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	lastStatus := "unknown"
	for {
		vxc, err := r.client.VXCService.GetVXC(pollCtx, uid)
		switch {
		case err != nil:
			// A VXC that no longer reads back at all is already gone.
			if megaport.IsServiceNotFoundError(err) {
				return nil
			}
			tflog.Warn(ctx, "error polling VXC decommission status, will retry", map[string]interface{}{
				"vxc_uid": uid,
				"error":   err.Error(),
			})
		case vxc.ProvisioningStatus == megaport.STATUS_DECOMMISSIONED:
			return nil
		default:
			lastStatus = vxc.ProvisioningStatus
		}

		select {
		case <-pollCtx.Done():
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("time expired waiting for VXC %s to decommission (last status %q)", uid, lastStatus)
		case <-ticker.C:
		}
	}
}

// Read resource information.
func (r *vxcResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	// Get current state
	var state vxcResourceModel
	diags := req.State.Get(ctx, &state)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Get refreshed vxc value from API
	vxc, err := r.client.VXCService.GetVXC(ctx, state.UID.ValueString())
	if err != nil {
		// VXC has been deleted or is not found
		if mpErr, ok := err.(*megaport.ErrorResponse); ok {
			if mpErr.Response.StatusCode == http.StatusNotFound ||
				(mpErr.Response.StatusCode == http.StatusBadRequest && strings.Contains(mpErr.Message, "Could not find a service with UID")) {
				resp.State.RemoveResource(ctx)
				return
			}
		}

		resp.Diagnostics.AddError(
			"Error Reading VXC",
			"Could not read VXC with ID "+state.UID.ValueString()+": "+err.Error(),
		)
		return
	}

	// If the vxc has been deleted
	if vxc.ProvisioningStatus == megaport.STATUS_DECOMMISSIONED {
		resp.State.RemoveResource(ctx)
		return
	}

	if vxc.ProvisioningStatus == vxcStatusFailed {
		resp.Diagnostics.AddWarning(
			"VXC failed to provision",
			"VXC "+state.UID.ValueString()+" reports status FAILED. The order may have been rejected, or expired unapproved. It stays in this state until you act, and it will never carry traffic. Remove it from your configuration or replace it.",
		)
	}

	// Get tags
	tags, err := r.client.VXCService.ListVXCResourceTags(ctx, state.UID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError(
			"Error reading tags for VXC",
			"Could not read tags for VXC with ID "+state.UID.ValueString()+": "+err.Error(),
		)
		return
	}

	// ImportState writes product_uid alone, so a null product_name marks the
	// read that follows an import. Only that read may fill a partner config:
	// the attribute is Optional and not Computed, so a value written on a
	// managed refresh would plan its own removal on every apply.
	imported := state.Name.IsNull()

	// In Read, state should preserve its own values, so pass nil
	apiDiags := state.fromAPIVXC(ctx, vxc, tags, nil)
	resp.Diagnostics.Append(apiDiags...)
	if resp.Diagnostics.HasError() {
		return
	}

	if imported {
		resp.Diagnostics.Append(r.fillVrouterPartnerConfigsOnImport(ctx, &state, vxc)...)
		if resp.Diagnostics.HasError() {
			return
		}
		resp.Diagnostics.Append(state.fillBEndPartnerConfigOnImport(ctx, vxc)...)
		if _, isCSP := classifyPartner(ctx, state.BEndPartnerConfig, &resp.Diagnostics); isCSP {
			resp.Diagnostics.Append(resp.Private.SetKey(ctx, cloudPartnerConfigFromImportKey, []byte("true"))...)
		}

		// service_key is order-time only, so the API never returns it: this
		// flag is the only way the plan modifier can tell a null key that
		// might still be live on the imported VXC from one that never
		// existed. Update clears it once the key is recorded. Terraform
		// always supplies Private; nil only happens when a test calls Read
		// directly without going through the protocol server.
		if resp.Private != nil {
			resp.Diagnostics.Append(resp.Private.SetKey(ctx, serviceKeyImportedPrivateKey, []byte("true"))...)
		}
	}

	// Set refreshed state
	diags = resp.State.Set(ctx, &state)
	resp.Diagnostics.Append(diags...)
}

// fillVrouterPartnerConfigsOnImport rebuilds the vrouter partner config for both
// ends of a freshly imported VXC. ImportState writes only product_uid, so Read
// has no plan to copy a config from and both ends would stay null forever.
//
// This runs on the read after an import and nowhere else. a_end_partner_config
// is Optional and not Computed, so a config written on a normal refresh, where
// the user's configuration has none, would plan its own removal on every apply.
func (r *vxcResource) fillVrouterPartnerConfigsOnImport(ctx context.Context, state *vxcResourceModel, v *megaport.VXC) diag.Diagnostics {
	diags := diag.Diagnostics{}

	// megalith names every CSP connection after the end it belongs to, and
	// pairs the two ends on that name. Only those two names pick an end: any
	// other value is a name Terraform cannot place, and guessing at it would
	// attach the wrong end's BGP config. The VLAN on the connection is a
	// NetAuto passthrough that does not have to match the end, so the name is
	// the only reliable link.
	byEnd := map[string][]megaport.CSPConnectionVirtualRouter{}
	unmatched := 0
	hasBGPConn := false
	if v.Resources != nil && v.Resources.CSPConnection != nil {
		for _, c := range v.Resources.CSPConnection.CSPConnection {
			vr, ok := c.(megaport.CSPConnectionVirtualRouter)
			if !ok {
				continue
			}
			warnImportedBGPPasswords(vr, &diags)
			for _, iface := range vr.Interfaces {
				if len(iface.BGPConnections) > 0 {
					hasBGPConn = true
				}
			}
			switch vr.ResourceName {
			case "a_csp_connection":
				byEnd["a"] = append(byEnd["a"], vr)
			case "b_csp_connection":
				byEnd["b"] = append(byEnd["b"], vr)
			default:
				unmatched++
			}
		}
	}
	// Without the label there is no safe way to pick an end, and staying silent
	// would look like a VXC that has no router configuration at all.
	if unmatched > 0 {
		diags.AddWarning(
			"Could not match a VXC end to its router configuration",
			fmt.Sprintf("The API returned %d virtual router connections named neither a_csp_connection nor b_csp_connection, so Terraform could not tell which end they belong to. Add the partner configuration by hand.", unmatched),
		)
	}

	wroteAny := false
	for _, end := range []struct {
		label  string
		uid    string
		name   string
		target *types.Object
	}{
		{label: "a", uid: v.AEndConfiguration.UID, name: "a_end_partner_config", target: &state.AEndPartnerConfig},
		{label: "b", uid: v.BEndConfiguration.UID, name: "b_end_partner_config", target: &state.BEndPartnerConfig},
	} {
		matched := byEnd[end.label]
		if len(matched) == 0 {
			continue
		}
		// Attaching the wrong end's BGP config would rewrite a live session on
		// the next apply, so an ambiguous match reports nothing.
		if len(matched) > 1 {
			diags.AddWarning(
				"Could not match a VXC end to its router configuration",
				fmt.Sprintf("The API reported %d virtual router connections for the %s end of this VXC, so Terraform could not tell which one belongs to %s. Add the configuration by hand.", len(matched), end.label, end.name),
			)
			continue
		}

		pflMap, ok := r.prefixFilterMapForVrouterConn(ctx, matched[0], end.uid, end.name, &diags)
		if !ok {
			continue
		}
		obj, buildDiags := buildVrouterPartnerConfigFromAPI(ctx, matched[0], pflMap)
		diags.Append(buildDiags...)
		if !obj.IsNull() {
			*end.target = obj
			wroteAny = true
		}
	}

	// megalith replaces a_csp_request wholesale on an update, so a setting the
	// configuration omits is dropped by the next apply. Gated on wroteAny, not
	// on how many connections the API reported: an ambiguous match or a failed
	// prefix filter lookup already carries its own warning or error and writes
	// nothing, so claiming the import wrote settings there would be false.
	if wroteAny {
		diags.AddWarning(
			"Import complete, check the plan before the next apply",
			"The import wrote the router settings the API returned into state. Run terraform plan and add the settings it reports to the configuration. An apply sends the whole interface and drops whatever the configuration leaves out.",
		)
	}
	if hasBGPConn {
		diags.AddWarning(
			"Import complete, two BGP settings have no attribute",
			"This provider has no attribute for eBGP multihop or for removing the private ASN. An apply drops whichever of these the live service uses, with no way to restore it. Raise an issue if you need either one.",
		)
	}

	return diags
}

// warnImportedBGPPasswords names every peer whose session uses an MD5 password.
// It runs before the end matching, so a connection Terraform cannot place warns
// too: the user reconstructing that end by hand cannot see the password either.
func warnImportedBGPPasswords(conn megaport.CSPConnectionVirtualRouter, diags *diag.Diagnostics) {
	for _, iface := range conn.Interfaces {
		for _, bgp := range iface.BGPConnections {
			if bgp.Password == "" {
				continue
			}
			diags.AddWarning(
				"A BGP connection has a password Terraform did not import",
				fmt.Sprintf("The BGP connection to peer %s authenticates with an MD5 password. Terraform leaves passwords out of state, so add it to the configuration by hand before the next apply.", bgp.PeerIpAddress),
			)
		}
	}
}

// prefixFilterMapForVrouterConn returns an ID to description map for the prefix
// filter lists on an endpoint. It skips the API call when no BGP connection
// references a list. The bool is false when the caller must not rebuild the
// config.
//
// A failed API call errors rather than warns. The rebuild runs on the import
// read alone, so a warning would commit a null config that no later refresh
// retries. An error keeps the import atomic and the user can run it again.
func (r *vxcResource) prefixFilterMapForVrouterConn(ctx context.Context, conn megaport.CSPConnectionVirtualRouter, uid, name string, diags *diag.Diagnostics) (map[int]string, bool) {
	referenced := map[int]bool{}
	for _, iface := range conn.Interfaces {
		for _, bgp := range iface.BGPConnections {
			for _, id := range []int{bgp.ImportWhitelist, bgp.ImportBlacklist, bgp.ExportWhitelist, bgp.ExportBlacklist} {
				if id != 0 {
					referenced[id] = true
				}
			}
		}
	}
	if len(referenced) == 0 {
		return nil, true
	}

	lists, err := r.vrouterPrefixFilterListsForEndpoint(ctx, uid)
	if err != nil {
		diags.AddError(
			"Could not read the prefix filter lists for a VXC end",
			fmt.Sprintf("Terraform could not list the prefix filter lists on %s, so it cannot name the lists %s uses: %s. Nothing was written to state. Run the import again.", uid, name, err.Error()),
		)
		return nil, false
	}
	pflMap := make(map[int]string, len(lists))
	perDescription := map[string]int{}
	for _, pfl := range lists {
		if pfl != nil {
			pflMap[pfl.Id] = pfl.Description
			perDescription[pfl.Description]++
		}
	}
	// State holds the description, and an update resolves it back to an ID. A
	// description two lists share resolves to neither, so writing it would
	// import a config that no later apply can send.
	for id := range referenced {
		if desc, ok := pflMap[id]; ok && perDescription[desc] > 1 {
			diags.AddWarning(
				"Could not name a prefix filter list for a VXC end",
				fmt.Sprintf("Prefix filter list %d on %s shares the description %q with another list, so Terraform left %s out of state. Give the lists unique descriptions, then run terraform state rm on this VXC and import it again.", id, uid, desc, name),
			)
			return nil, false
		}
	}
	return pflMap, true
}

func (r *vxcResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state vxcResourceModel

	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)

	if resp.Diagnostics.HasError() {
		return
	}

	var aEndPartnerChange, bEndPartnerChange bool

	// Detect changes BEFORE normalizing null state values, otherwise adding
	// partner config to a VXC that didn't have one is silently ignored.
	if !plan.AEndPartnerConfig.Equal(state.AEndPartnerConfig) {
		aEndPartnerChange = true
	}
	if !plan.BEndPartnerConfig.Equal(state.BEndPartnerConfig) {
		bEndPartnerChange = true
	}

	rebuilt, privateDiags := req.Private.GetKey(ctx, cloudPartnerConfigFromImportKey)
	resp.Diagnostics.Append(privateDiags...)

	// An import never rebuilds a cloud partner config on the A-End, so nothing
	// there can hold a null the provider left.
	checkPartnerConfigUpdatable(ctx, plan.AEndPartnerConfig, state.AEndPartnerConfig, "A-End", false, &resp.Diagnostics)
	checkPartnerConfigUpdatable(ctx, plan.BEndPartnerConfig, state.BEndPartnerConfig, "B-End", rebuilt != nil, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	checkAWSBGPPassword(ctx, plan.AEndPartnerConfig, plan.BEndPartnerConfig, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	// If imported, partner config will be null in state. Copy plan values
	// so downstream deserialization (.As()) does not fail on null objects.
	if state.AEndPartnerConfig.IsNull() {
		state.AEndPartnerConfig = plan.AEndPartnerConfig
	}
	if state.BEndPartnerConfig.IsNull() {
		state.BEndPartnerConfig = plan.BEndPartnerConfig
	}

	var aEndPlan, bEndPlan, aEndState, bEndState *vxcEndConfigurationModel
	var aEndPartnerPlan, bEndPartnerPlan, aEndPartnerState, bEndPartnerState *vxcPartnerConfigurationModel

	// Check if AEnd or BEnd is a CSP Partner Configuration
	var aEndCSP, bEndCSP bool

	aEndPlanDiags := plan.AEndConfiguration.As(ctx, &aEndPlan, basetypes.ObjectAsOptions{})
	resp.Diagnostics.Append(aEndPlanDiags...)
	if resp.Diagnostics.HasError() {
		return
	}
	bEndPlanDiags := plan.BEndConfiguration.As(ctx, &bEndPlan, basetypes.ObjectAsOptions{})
	resp.Diagnostics.Append(bEndPlanDiags...)
	if resp.Diagnostics.HasError() {
		return
	}

	aEndStateDiags := state.AEndConfiguration.As(ctx, &aEndState, basetypes.ObjectAsOptions{})
	resp.Diagnostics.Append(aEndStateDiags...)
	if resp.Diagnostics.HasError() {
		return
	}
	bEndStateDiags := state.BEndConfiguration.As(ctx, &bEndState, basetypes.ObjectAsOptions{})
	resp.Diagnostics.Append(bEndStateDiags...)
	if resp.Diagnostics.HasError() {
		return
	}

	aEndPartnerPlanDiags := plan.AEndPartnerConfig.As(ctx, &aEndPartnerPlan, basetypes.ObjectAsOptions{})
	resp.Diagnostics.Append(aEndPartnerPlanDiags...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !plan.AEndPartnerConfig.IsNull() {
		aEndCSP = cspPartner(aEndPartnerPlan.Partner)
	}
	bEndPartnerPlanDiags := plan.BEndPartnerConfig.As(ctx, &bEndPartnerPlan, basetypes.ObjectAsOptions{})
	resp.Diagnostics.Append(bEndPartnerPlanDiags...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !plan.BEndPartnerConfig.IsNull() {
		bEndCSP = cspPartner(bEndPartnerPlan.Partner)
	}

	aEndPartnerStateDiags := state.AEndPartnerConfig.As(ctx, &aEndPartnerState, basetypes.ObjectAsOptions{})
	resp.Diagnostics.Append(aEndPartnerStateDiags...)
	if resp.Diagnostics.HasError() {
		return
	}
	bEndPartnerStateDiags := state.BEndPartnerConfig.As(ctx, &bEndPartnerState, basetypes.ObjectAsOptions{})
	resp.Diagnostics.Append(bEndPartnerStateDiags...)
	if resp.Diagnostics.HasError() {
		return
	}

	aEndProductType, _ := r.client.ProductService.GetProductType(ctx, aEndPlan.RequestedProductUID.ValueString())
	bEndProductType, _ := r.client.ProductService.GetProductType(ctx, bEndPlan.RequestedProductUID.ValueString())

	updateReq := &megaport.UpdateVXCRequest{
		WaitForUpdate: true,
		WaitForTime:   waitForTime,
	}

	if !plan.Name.Equal(state.Name) {
		updateReq.Name = megaport.PtrTo(plan.Name.ValueString())
	}

	// On a cloud or transit B-End, only auto-assign or the live VLAN gets
	// here. Update leaves the B-End VLAN out, because megalith returns 403 for
	// IBM and AWSHC when the request carries any bEndVlan.
	bEndConnectType := bEndCSPConnectType(ctx, state.CSPConnections, plan.BEndPartnerConfig, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	aEndMovesPort := movesPort(aEndPlan, aEndState, aEndCSP)
	bEndMovesPort := movesPort(bEndPlan, bEndState, cloudBEnd(bEndCSP, bEndConnectType))

	// Only send a VLAN update when the user has actually changed ordered_vlan.
	// Comparing plan.OrderedVLAN (user intent) to state.VLAN (API-allocated value)
	// would permanently disagree when ordered_vlan=0 (auto-assign) and the API
	// allocated a non-zero VLAN — incorrectly queuing a VLAN mutation on every
	// unrelated update (e.g. resource_tags). Compare to state.OrderedVLAN instead.
	aEndVLANChanged := !aEndPlan.OrderedVLAN.IsUnknown() && !aEndPlan.OrderedVLAN.IsNull() &&
		!aEndPlan.OrderedVLAN.Equal(aEndState.OrderedVLAN)
	if aEndVLANChanged {
		updateReq.AEndVLAN = megaport.PtrTo(int(aEndPlan.OrderedVLAN.ValueInt64()))
	}

	// A move re-requests a VLAN on a different port, so it needs the check too.
	// The API validates the VLAN in the request, or the VLAN the VXC already
	// holds when the request carries none, against the destination port alone.
	if aEndVLANChanged || aEndMovesPort {
		aEndOrderedVLAN, aEndCurrentVLAN := aEndPlan.OrderedVLAN, aEndState.VLAN
		if aEndMovesPort {
			aEndCurrentVLAN = types.Int64Null()
			if !aEndVLANChanged {
				aEndOrderedVLAN = aEndState.VLAN
			}
		}
		resp.Diagnostics.Append(vlanAvailabilityPreflight(ctx, vlanPreflightInput{
			svc:              r.client.PortService,
			end:              "A-End",
			productUID:       aEndPlan.RequestedProductUID.ValueString(),
			productType:      aEndProductType,
			orderedVLAN:      aEndOrderedVLAN,
			currentVLAN:      aEndCurrentVLAN,
			hasPartnerConfig: !plan.AEndPartnerConfig.IsNull(),
		})...)
		if resp.Diagnostics.HasError() {
			return
		}
	}
	aEndState.OrderedVLAN = aEndPlan.OrderedVLAN

	// Check VNIC index for A End
	if strings.EqualFold(aEndProductType, megaport.PRODUCT_MVE) {
		updateReq.AVnicIndex = megaport.PtrTo(int(aEndPlan.NetworkInterfaceIndex.ValueInt64()))

		// A vNIC index change resends the current VLAN, unless the request
		// already carries a changed one.
		if !aEndPlan.NetworkInterfaceIndex.Equal(aEndState.NetworkInterfaceIndex) &&
			!aEndState.VLAN.IsNull() && updateReq.AEndVLAN == nil {
			updateReq.AEndVLAN = megaport.PtrTo(int(aEndState.VLAN.ValueInt64()))
		}
	} else {
		// For non-MVE products, explicitly set to null in state
		aEndState.NetworkInterfaceIndex = types.Int64Null()
	}

	// Same plan-vs-state.OrderedVLAN comparison as A-end above.
	bEndVLANChanged := !bEndPlan.OrderedVLAN.IsUnknown() && !bEndPlan.OrderedVLAN.IsNull() &&
		!bEndPlan.OrderedVLAN.Equal(bEndState.OrderedVLAN)
	if bEndVLANChanged && bEndConnectType == "" {
		updateReq.BEndVLAN = megaport.PtrTo(int(bEndPlan.OrderedVLAN.ValueInt64()))
	}

	// A service key redirects the order to its own B-End, so the port named in
	// config is not the one the VXC uses. Create skips the check for the same
	// reason.
	hasServiceKey := !plan.ServiceKey.IsNull() && !plan.ServiceKey.IsUnknown()
	if (bEndVLANChanged || bEndMovesPort) && !hasServiceKey {
		bEndOrderedVLAN, bEndCurrentVLAN := bEndPlan.OrderedVLAN, bEndState.VLAN
		if bEndMovesPort {
			bEndCurrentVLAN = types.Int64Null()
			if !bEndVLANChanged {
				bEndOrderedVLAN = bEndState.VLAN
			}
		}
		resp.Diagnostics.Append(vlanAvailabilityPreflight(ctx, vlanPreflightInput{
			svc:              r.client.PortService,
			end:              "B-End",
			productUID:       bEndPlan.RequestedProductUID.ValueString(),
			productType:      bEndProductType,
			orderedVLAN:      bEndOrderedVLAN,
			currentVLAN:      bEndCurrentVLAN,
			hasPartnerConfig: !plan.BEndPartnerConfig.IsNull(),
		})...)
		if resp.Diagnostics.HasError() {
			return
		}
	}
	bEndState.OrderedVLAN = bEndPlan.OrderedVLAN

	if !aEndPlan.InnerVLAN.IsUnknown() && !aEndPlan.InnerVLAN.IsNull() &&
		!aEndPlan.InnerVLAN.Equal(aEndState.InnerVLAN) {
		updateReq.AEndInnerVLAN = megaport.PtrTo(int(aEndPlan.InnerVLAN.ValueInt64()))
	}
	// Prevent setting inner_vlan to null during updates - keep it as -1, this will prevent state drift as the API returns null instead of -1 when untagging. Only prematurely set state if the planned value is -1.
	if !aEndPlan.InnerVLAN.IsNull() && !aEndPlan.InnerVLAN.IsUnknown() && aEndPlan.InnerVLAN.ValueInt64() == -1 {
		aEndState.InnerVLAN = types.Int64Value(-1)
	}

	// Azure is the one cloud end that takes an inner VLAN change.
	if !bEndPlan.InnerVLAN.IsUnknown() && !bEndPlan.InnerVLAN.IsNull() &&
		!bEndPlan.InnerVLAN.Equal(bEndState.InnerVLAN) &&
		(bEndConnectType == "" || bEndConnectType == "AZURE") {
		updateReq.BEndInnerVLAN = megaport.PtrTo(int(bEndPlan.InnerVLAN.ValueInt64()))
	}
	// Prevent setting inner_vlan to null during updates - keep it as -1, this will prevent state drift as the API returns null instead of -1 when untagging. Only prematurely set state if the planned value is -1.
	if !bEndPlan.InnerVLAN.IsNull() && !bEndPlan.InnerVLAN.IsUnknown() && bEndPlan.InnerVLAN.ValueInt64() == -1 {
		bEndState.InnerVLAN = types.Int64Value(-1)
	}

	// Check VNIC index for B End
	if strings.EqualFold(bEndProductType, megaport.PRODUCT_MVE) {
		updateReq.BVnicIndex = megaport.PtrTo(int(bEndPlan.NetworkInterfaceIndex.ValueInt64()))

		// A vNIC index change resends the current VLAN, unless the request
		// already carries a changed one.
		if !bEndPlan.NetworkInterfaceIndex.Equal(bEndState.NetworkInterfaceIndex) &&
			!bEndState.VLAN.IsNull() && updateReq.BEndVLAN == nil {
			updateReq.BEndVLAN = megaport.PtrTo(int(bEndState.VLAN.ValueInt64()))
		}
	} else {
		// For non-MVE products, explicitly set to null in state
		bEndState.NetworkInterfaceIndex = types.Int64Null()
	}

	if !plan.RateLimit.IsNull() && !plan.RateLimit.Equal(state.RateLimit) {
		updateReq.RateLimit = megaport.PtrTo(int(plan.RateLimit.ValueInt64()))
	}

	// Always use the planned cost centre value, even if it's empty/null
	costCentre := plan.CostCentre.ValueString()
	updateReq.CostCentre = &costCentre

	if !plan.Shutdown.IsNull() && !plan.Shutdown.Equal(state.Shutdown) {
		updateReq.Shutdown = megaport.PtrTo(plan.Shutdown.ValueBool())
	}

	if !plan.ContractTermMonths.IsNull() && !plan.ContractTermMonths.Equal(state.ContractTermMonths) {
		updateReq.Term = megaport.PtrTo(int(plan.ContractTermMonths.ValueInt64()))
	}

	if !aEndPlan.RequestedProductUID.IsNull() && !aEndPlan.RequestedProductUID.Equal(aEndState.RequestedProductUID) {
		if aEndMovesPort {
			updateReq.AEndProductUID = megaport.PtrTo(aEndPlan.RequestedProductUID.ValueString())
			aEndState.RequestedProductUID = aEndPlan.RequestedProductUID
		} else if aEndState.RequestedProductUID.IsNull() {
			// An import leaves requested_product_uid null. Record what the
			// configuration asked for, the way a create does. The current UID
			// would be the port the order landed on, which the configuration
			// never matches once a cloud partner moves the end.
			aEndState.RequestedProductUID = aEndPlan.RequestedProductUID
		} else {
			aEndState.RequestedProductUID = aEndState.CurrentProductUID
		}
	}
	if !bEndPlan.RequestedProductUID.IsNull() && !bEndPlan.RequestedProductUID.Equal(bEndState.RequestedProductUID) {
		if bEndMovesPort {
			updateReq.BEndProductUID = megaport.PtrTo(bEndPlan.RequestedProductUID.ValueString())
			bEndState.RequestedProductUID = bEndPlan.RequestedProductUID
		} else if bEndState.RequestedProductUID.IsNull() {
			bEndState.RequestedProductUID = bEndPlan.RequestedProductUID
		} else {
			bEndState.RequestedProductUID = bEndState.CurrentProductUID
		}
	}
	if !plan.AEndPartnerConfig.IsNull() && aEndPartnerChange && !aEndCSP {
		aPartnerConfig := aEndPartnerPlan
		switch aEndPartnerPlan.Partner.ValueString() {
		case "transit":
			transitDiags, transitPartnerConfig, partnerConfigObj := createTransitPartnerConfig(ctx)
			if transitDiags.HasError() {
				resp.Diagnostics.Append(transitDiags...)
				return
			}
			state.AEndPartnerConfig = partnerConfigObj
			updateReq.AEndPartnerConfig = transitPartnerConfig
		case "a-end":
			if aPartnerConfig.PartnerAEndConfig.IsNull() {
				resp.Diagnostics.AddError(
					"Error updating VXC",
					"Could not update VXC with name "+plan.Name.ValueString()+": A-End Partner configuration is required",
				)
				return
			}
			var partnerConfigAEnd vxcPartnerConfigAEndModel
			aEndDiags := aPartnerConfig.PartnerAEndConfig.As(ctx, &partnerConfigAEnd, basetypes.ObjectAsOptions{})
			resp.Diagnostics.Append(aEndDiags...)
			if resp.Diagnostics.HasError() {
				return
			}
			prefixFilterList, err := r.vrouterPrefixFilterListsForEndpoint(ctx, aEndPlan.RequestedProductUID.ValueString())
			if err != nil {
				resp.Diagnostics.AddError(
					"Error updating VXC",
					"Could not update VXC with name "+plan.Name.ValueString()+": "+err.Error(),
				)
				return
			}
			aEndDiags, aEndMegaportConfig, partnerConfigObj := createAEndPartnerConfig(ctx, partnerConfigAEnd, prefixFilterList)
			if aEndDiags.HasError() {
				resp.Diagnostics.Append(aEndDiags...)
				return
			}
			state.AEndPartnerConfig = partnerConfigObj
			updateReq.AEndPartnerConfig = aEndMegaportConfig
		case "vrouter":
			if aEndPartnerPlan.VrouterPartnerConfig.IsNull() {
				resp.Diagnostics.AddError(
					"Error updating VXC",
					"Could not update VXC with name "+plan.Name.ValueString()+": Virtual router configuration is required",
				)
				return
			}
			var partnerConfigAEnd vxcPartnerConfigVrouterModel
			aEndDiags := aEndPartnerPlan.VrouterPartnerConfig.As(ctx, &partnerConfigAEnd, basetypes.ObjectAsOptions{})
			resp.Diagnostics.Append(aEndDiags...)
			if resp.Diagnostics.HasError() {
				return
			}
			prefixFilterList, err := r.vrouterPrefixFilterListsForEndpoint(ctx, aEndState.RequestedProductUID.ValueString())
			if err != nil {
				resp.Diagnostics.AddError(
					"Error updating VXC",
					"Could not update VXC with name "+plan.Name.ValueString()+": "+err.Error(),
				)
				return
			}
			psks, pskDiags := ipSecPreSharedKeysFromConfig(ctx, req.Config, "a_end_partner_config", len(partnerConfigAEnd.Interfaces.Elements()))
			resp.Diagnostics.Append(pskDiags...)
			if resp.Diagnostics.HasError() {
				return
			}
			vrouterDiags, vrouterPartnerConfig, partnerConfigObj := createVrouterPartnerConfig(ctx, partnerConfigAEnd, prefixFilterList, psks)
			if vrouterDiags.HasError() {
				resp.Diagnostics.Append(vrouterDiags...)
				return
			}
			state.AEndPartnerConfig = partnerConfigObj
			updateReq.AEndPartnerConfig = vrouterPartnerConfig
		default:
			resp.Diagnostics.AddError(
				"Error Updating VXC",
				"Could not update VXC with ID "+state.UID.ValueString()+": Partner configuration not supported",
			)
			return
		}
	}

	if !plan.BEndPartnerConfig.IsNull() && bEndPartnerChange && !bEndCSP {
		switch bEndPartnerPlan.Partner.ValueString() {
		case "vrouter":
			if bEndPartnerPlan.VrouterPartnerConfig.IsNull() {
				resp.Diagnostics.AddError(
					"Error updating VXC",
					"Could not update VXC with name "+plan.Name.ValueString()+": Virtual router configuration is required",
				)
				return
			}
			var vrouterModel vxcPartnerConfigVrouterModel
			bEndDiags := bEndPartnerPlan.VrouterPartnerConfig.As(ctx, &vrouterModel, basetypes.ObjectAsOptions{})
			resp.Diagnostics.Append(bEndDiags...)
			if resp.Diagnostics.HasError() {
				return
			}
			prefixFilterList, err := r.vrouterPrefixFilterListsForEndpoint(ctx, bEndState.RequestedProductUID.ValueString())
			if err != nil {
				resp.Diagnostics.AddError(
					"Error updating VXC",
					"Could not update VXC with name "+plan.Name.ValueString()+": "+err.Error(),
				)
				return
			}

			psks, pskDiags := ipSecPreSharedKeysFromConfig(ctx, req.Config, "b_end_partner_config", len(vrouterModel.Interfaces.Elements()))
			resp.Diagnostics.Append(pskDiags...)
			if resp.Diagnostics.HasError() {
				return
			}
			vrouterDiags, vrouterPartnerConfig, partnerConfigObj := createVrouterPartnerConfig(ctx, vrouterModel, prefixFilterList, psks)
			if vrouterDiags.HasError() {
				resp.Diagnostics.Append(vrouterDiags...)
				return
			}

			state.BEndPartnerConfig = partnerConfigObj
			updateReq.BEndPartnerConfig = vrouterPartnerConfig
		default:
			resp.Diagnostics.AddError(
				"Error Updating VXC",
				"Could not update VXC with ID "+state.UID.ValueString()+": Partner configuration not supported",
			)
			return
		}
	}

	// Only send API call if there are changes to the VXC in the Update Request

	var isChanged bool
	var waitErr error
	if updateReq.Name != nil || updateReq.AEndInnerVLAN != nil || updateReq.BEndInnerVLAN != nil ||
		updateReq.AEndVLAN != nil || updateReq.BEndVLAN != nil ||
		updateReq.AVnicIndex != nil || updateReq.BVnicIndex != nil ||
		updateReq.RateLimit != nil || updateReq.CostCentre != nil ||
		updateReq.Shutdown != nil || updateReq.Term != nil ||
		updateReq.AEndProductUID != nil || updateReq.BEndProductUID != nil ||
		updateReq.AEndPartnerConfig != nil || updateReq.BEndPartnerConfig != nil {
		isChanged = true
	}
	if isChanged {
		_, err := r.client.VXCService.UpdateVXC(ctx, plan.UID.ValueString(), updateReq)
		if err != nil {
			detail := "Could not update VXC with ID " + state.UID.ValueString() + ": " + err.Error()
			// The API rejects network-attribute changes while the order awaits
			// approval; point at the approval workflow instead of the bare 400.
			if vxc, getErr := r.client.VXCService.GetVXC(ctx, state.UID.ValueString()); getErr == nil &&
				vxcOrderPendingApproval(vxc.VXCApproval) && vxc.VXCApproval.Type == vxcApprovalTypeNew {
				detail += ". The VXC order is still pending approval (" + vxc.VXCApproval.Status + "), and its network attributes cannot be changed until the order is approved."
			}
			resp.Diagnostics.AddError(
				"Error Updating VXC",
				detail,
			)
			return
		}

		// Add retry logic to wait for API propagation
		waitErr = r.waitForVXCUpdate(ctx, plan.UID.ValueString(), updateReq, updateTimeout)
		if waitErr != nil {
			resp.Diagnostics.AddWarning(
				"VXC Update Propagation Delay",
				fmt.Sprintf("VXC update completed but verification timed out: %s. The update may still be propagating.", waitErr.Error()),
			)
		}
	}

	// Update state with any changes from plan configuration following successful update
	aEndStateObj, aEndStateDiags := types.ObjectValueFrom(ctx, vxcEndConfigurationAttrs, aEndState)
	resp.Diagnostics.Append(aEndStateDiags...)
	state.AEndConfiguration = aEndStateObj
	bEndStateObj, bEndStateDiags := types.ObjectValueFrom(ctx, vxcEndConfigurationAttrs, bEndState)
	resp.Diagnostics.Append(bEndStateDiags...)
	state.BEndConfiguration = bEndStateObj

	// Build expected vnic_index values from the plan for the post-update read.
	var expectedAEndVnic, expectedBEndVnic *int
	if strings.EqualFold(aEndProductType, megaport.PRODUCT_MVE) && !aEndPlan.NetworkInterfaceIndex.IsNull() && !aEndPlan.NetworkInterfaceIndex.IsUnknown() {
		v := int(aEndPlan.NetworkInterfaceIndex.ValueInt64())
		expectedAEndVnic = &v
	}
	if strings.EqualFold(bEndProductType, megaport.PRODUCT_MVE) && !bEndPlan.NetworkInterfaceIndex.IsNull() && !bEndPlan.NetworkInterfaceIndex.IsUnknown() {
		v := int(bEndPlan.NetworkInterfaceIndex.ValueInt64())
		expectedBEndVnic = &v
	}

	// Get refreshed vxc value from API, waiting for vnic_index to propagate
	vxc, err := r.waitForVnicIndex(ctx, state.UID.ValueString(), expectedAEndVnic, expectedBEndVnic, updateTimeout)
	if err != nil {
		if vxc == nil {
			resp.Diagnostics.AddError(
				"Error Reading VXC",
				"Could not read VXC with ID "+state.UID.ValueString()+": "+err.Error(),
			)
			return
		}
		resp.Diagnostics.AddWarning(
			"VXC vnic_index Propagation Delay",
			fmt.Sprintf("VXC updated but vnic_index verification timed out: %s. The update may still be propagating.", err.Error()),
		)
	}

	// Only show VLAN mismatch warnings if waitForVXCUpdate failed (timed out or errored)
	if isChanged && waitErr != nil {
		if updateReq.AEndInnerVLAN != nil && !innerVLANMatches(*updateReq.AEndInnerVLAN, vxc.AEndConfiguration.InnerVLAN) {
			resp.Diagnostics.AddWarning(
				"A-End Inner VLAN Mismatch",
				fmt.Sprintf("Expected A-End inner_vlan=%d but API returned %d. This may indicate API propagation delay.",
					*updateReq.AEndInnerVLAN, vxc.AEndConfiguration.InnerVLAN),
			)
		}

		if updateReq.BEndInnerVLAN != nil && !innerVLANMatches(*updateReq.BEndInnerVLAN, vxc.BEndConfiguration.InnerVLAN) {
			resp.Diagnostics.AddWarning(
				"B-End Inner VLAN Mismatch",
				fmt.Sprintf("Expected B-End inner_vlan=%d but API returned %d. This may indicate API propagation delay.",
					*updateReq.BEndInnerVLAN, vxc.BEndConfiguration.InnerVLAN),
			)
		}
	}

	if !plan.ResourceTags.Equal(state.ResourceTags) {
		tagMap, tagDiags := toResourceTagMap(ctx, plan.ResourceTags)
		resp.Diagnostics.Append(tagDiags...)
		if resp.Diagnostics.HasError() {
			return
		}
		err := r.client.VXCService.UpdateVXCResourceTags(ctx, state.UID.ValueString(), tagMap)
		if err != nil {
			resp.Diagnostics.AddError(
				"Error updating tags for VXC",
				"Could not update tags for VXC with ID "+state.UID.ValueString()+": "+err.Error(),
			)
			return
		}
	}

	// Get resource tags
	tags, err := r.client.VXCService.ListVXCResourceTags(ctx, state.UID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError(
			"Error Reading VXC Tags",
			"Could not read VXC tags with ID "+state.UID.ValueString()+": "+err.Error(),
		)
		return
	}

	// In Update, pass plan to preserve user-only configuration values
	apiDiags := state.fromAPIVXC(ctx, vxc, tags, &plan)
	state.CSPConnections = keepPlannedCSPConnections(ctx, plan.CSPConnections, state.CSPConnections, &resp.Diagnostics)
	state.LastUpdated = types.StringValue(time.Now().Format(time.RFC850))
	state.PromoCode = plan.PromoCode
	state.ServiceKey = plan.ServiceKey
	if !plan.ServiceKey.IsNull() && resp.Private != nil {
		imported, privDiags := resp.Private.GetKey(ctx, serviceKeyImportedPrivateKey)
		resp.Diagnostics.Append(privDiags...)
		if len(imported) > 0 {
			resp.Diagnostics.AddAttributeWarning(
				path.Root("service_key"),
				"Service key is recorded in state only",
				"Terraform records the service key in state. The API accepts a service key only when the VXC is ordered, so this does not change the live VXC. Set it to the key the VXC was ordered with.",
			)
			// The key is now recorded in state, so the plan modifier no
			// longer needs the import flag to tell this VXC apart from one
			// that was never given a key.
			resp.Diagnostics.Append(resp.Private.SetKey(ctx, serviceKeyImportedPrivateKey, nil)...)
		}
	}
	resp.Diagnostics.Append(apiDiags...)

	// Set refreshed state
	diags := resp.State.Set(ctx, &state)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
}

// Delete deletes the resource and removes the Terraform state on success.
func (r *vxcResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	// Retrieve values from state
	var state vxcResourceModel
	diags := req.State.Get(ctx, &state)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Delete existing order
	err := retryTransientDelete(ctx, 3, func() error {
		return r.client.VXCService.DeleteVXC(ctx, state.UID.ValueString(), &megaport.DeleteVXCRequest{
			DeleteNow: true,
		})
	})
	if errors.Is(err, megaport.ErrCancelPendingApproval) {
		resp.Diagnostics.AddError(
			"VXC cancellation pending approval",
			"VXC "+state.UID.ValueString()+" is still live. Your partner must approve the cancellation request in the Megaport Portal. "+
				"Run the same Terraform command again after approval.",
		)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError(
			"Error Deleting VXC",
			"Could not delete VXC, unexpected error: "+err.Error(),
		)
		return
	}

	if err := r.waitForVXCDecommission(ctx, state.UID.ValueString(), waitForTime, 30*time.Second); err != nil {
		resp.Diagnostics.AddError(
			"VXC cancelled but not decommissioned",
			"VXC "+state.UID.ValueString()+" was cancelled but did not reach DECOMMISSIONED: "+err.Error()+
				". The service may still be live and holding its VLAN. Check it in the Megaport Portal before you retry.",
		)
		return
	}
}

// Configure adds the provider configured client to the resource.
func (r *vxcResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}

	data, ok := req.ProviderData.(*megaportProviderData)
	if !ok {
		resp.Diagnostics.AddError(
			"Unexpected Data Source Configure Type",
			fmt.Sprintf("Expected *megaportProviderData, got: %T. Please report this issue to the provider developers.", req.ProviderData),
		)

		return
	}

	client := data.client

	r.client = client
}

func (r *vxcResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var config vxcResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	validateVXCPartnerConfigBlocks(ctx, "a_end_partner_config", config.AEndPartnerConfig, &resp.Diagnostics)
	validateVXCPartnerConfigBlocks(ctx, "b_end_partner_config", config.BEndPartnerConfig, &resp.Diagnostics)
	checkAWSBGPPassword(ctx, config.AEndPartnerConfig, config.BEndPartnerConfig, &resp.Diagnostics)
}

// checkAWSBGPPassword rejects an MCR to AWS Direct Connect VXC whose explicit
// BGP connection cannot share the MD5 key AWS receives. Megaport generates that
// key when auth_key is blank and does not return it at order time, so the
// provider cannot copy it into the vRouter session.
//
// Create and Update run this again on the plan. A password that comes from
// another resource is unknown while the config is validated, and nothing
// validates the config a second time once that value resolves.
//
// The schema lets either end carry the AWS config and the other the vRouter
// config, so this checks both orderings.
func checkAWSBGPPassword(ctx context.Context, aEndPartnerConfig, bEndPartnerConfig types.Object, diags *diag.Diagnostics) {
	checkAWSBGPPasswordEnd(ctx, "a_end_partner_config", aEndPartnerConfig, bEndPartnerConfig, diags)
	checkAWSBGPPasswordEnd(ctx, "b_end_partner_config", bEndPartnerConfig, aEndPartnerConfig, diags)
}

// bgpPasswordEntry locates one BGP connection's password within its parent
// interfaces list, for building the diagnostic's attribute path.
type bgpPasswordEntry struct {
	interfaceIndex  int
	connectionIndex int
	password        types.String
}

// checkAWSBGPPasswordEnd checks vrouterEndConfig's vRouter or deprecated
// a-end BGP connections against awsEndConfig's AWS config. vrouterEndPath is
// the schema attribute name of vrouterEndConfig, used to build error paths.
func checkAWSBGPPasswordEnd(ctx context.Context, vrouterEndPath string, vrouterEndConfig, awsEndConfig types.Object, diags *diag.Diagnostics) {
	if vrouterEndConfig.IsNull() || vrouterEndConfig.IsUnknown() ||
		awsEndConfig.IsNull() || awsEndConfig.IsUnknown() {
		return
	}

	var awsEnd vxcPartnerConfigurationModel
	if d := awsEndConfig.As(ctx, &awsEnd, basetypes.ObjectAsOptions{}); d.HasError() {
		return
	}
	if awsEnd.Partner.ValueString() != "aws" || awsEnd.AWSPartnerConfig.IsNull() || awsEnd.AWSPartnerConfig.IsUnknown() {
		return
	}
	var awsConfig vxcPartnerConfigAWSModel
	if d := awsEnd.AWSPartnerConfig.As(ctx, &awsConfig, basetypes.ObjectAsOptions{}); d.HasError() {
		return
	}
	if awsConfig.ConnectType.ValueString() != "AWS" {
		return
	}
	authKey := awsConfig.AuthKey

	var vrouterEnd vxcPartnerConfigurationModel
	if d := vrouterEndConfig.As(ctx, &vrouterEnd, basetypes.ObjectAsOptions{}); d.HasError() {
		return
	}

	var vrouterAttr string
	var entries []bgpPasswordEntry
	switch vrouterEnd.Partner.ValueString() {
	case "vrouter":
		vrouterAttr = "vrouter_config"
		if vrouterEnd.VrouterPartnerConfig.IsNull() || vrouterEnd.VrouterPartnerConfig.IsUnknown() {
			return
		}
		var vrouterConfig vxcPartnerConfigVrouterModel
		if d := vrouterEnd.VrouterPartnerConfig.As(ctx, &vrouterConfig, basetypes.ObjectAsOptions{}); d.HasError() {
			return
		}
		entries = vrouterInterfaceBGPPasswords(ctx, vrouterConfig.Interfaces)
	case "a-end":
		vrouterAttr = "partner_a_end_config"
		if vrouterEnd.PartnerAEndConfig.IsNull() || vrouterEnd.PartnerAEndConfig.IsUnknown() {
			return
		}
		var aEndConfig vxcPartnerConfigAEndModel
		if d := vrouterEnd.PartnerAEndConfig.As(ctx, &aEndConfig, basetypes.ObjectAsOptions{}); d.HasError() {
			return
		}
		entries = aEndInterfaceBGPPasswords(ctx, aEndConfig.Interfaces)
	default:
		return
	}

	const remedy = "Set `password` and the AWS end's `aws_config.auth_key` to the same value, or omit the vRouter end's explicit config so Megaport configures both ends with one generated key."
	for _, entry := range entries {
		if entry.password.IsUnknown() {
			continue
		}
		passwordPath := path.Root(vrouterEndPath).AtName(vrouterAttr).AtName("interfaces").AtListIndex(entry.interfaceIndex).AtName("bgp_connections").AtListIndex(entry.connectionIndex).AtName("password")
		// A blank password reaches the API as no password at all, the same
		// as a null one, because the SDK tags it omitempty.
		if entry.password.IsNull() || entry.password.ValueString() == "" {
			diags.AddAttributeError(
				passwordPath,
				"Missing BGP password on an MCR to AWS Direct Connect VXC",
				"AWS receives the MD5 key from `auth_key`, and Megaport generates one when it is blank. The provider cannot copy that key into this BGP connection, so the MCR session comes up without MD5 and BGP stays down. "+remedy,
			)
			continue
		}
		// The key is not known until the resource it comes from applies,
		// so the pair cannot be compared yet.
		if authKey.IsUnknown() {
			continue
		}
		if authKey.IsNull() || entry.password.ValueString() != authKey.ValueString() {
			diags.AddAttributeError(
				passwordPath,
				"BGP password does not match auth_key on an MCR to AWS Direct Connect VXC",
				"The MCR BGP session uses `password` and the AWS virtual interface uses `auth_key`. BGP only comes up when both carry the same MD5 key. "+remedy,
			)
		}
	}
}

// vrouterInterfaceBGPPasswords extracts each BGP connection's password from a
// vrouter_config.interfaces list. The vrouter interface and BGP connection
// attrs match vxcPartnerConfigInterfaceModel and bgpConnectionConfigModel
// exactly, so this reuses the same typed decode the rest of the file uses.
func vrouterInterfaceBGPPasswords(ctx context.Context, interfaces types.List) []bgpPasswordEntry {
	if interfaces.IsNull() || interfaces.IsUnknown() {
		return nil
	}
	var ifaceModels []*vxcPartnerConfigInterfaceModel
	if interfaces.ElementsAs(ctx, &ifaceModels, true).HasError() {
		return nil
	}
	var entries []bgpPasswordEntry
	for i, iface := range ifaceModels {
		if iface == nil || iface.BgpConnections.IsNull() || iface.BgpConnections.IsUnknown() {
			continue
		}
		var bgpConnections []*bgpConnectionConfigModel
		if iface.BgpConnections.ElementsAs(ctx, &bgpConnections, true).HasError() {
			continue
		}
		for j, bgpConnection := range bgpConnections {
			if bgpConnection == nil {
				continue
			}
			entries = append(entries, bgpPasswordEntry{i, j, bgpConnection.Password})
		}
	}
	return entries
}

// aEndInterfaceBGPPasswords extracts each BGP connection's password from a
// deprecated partner_a_end_config.interfaces list. Its interface and BGP
// connection attrs (vxcPartnerConfigAEndInterfaceAttrs, bgpConnectionConfig)
// are narrower than the vrouter shape's, so the framework's exact
// struct-to-object field match rejects them against
// vxcPartnerConfigInterfaceModel/bgpConnectionConfigModel. This reads the one
// field it needs off each object's attrs map instead of adding structs that
// would exist only for this check.
func aEndInterfaceBGPPasswords(ctx context.Context, interfaces types.List) []bgpPasswordEntry {
	if interfaces.IsNull() || interfaces.IsUnknown() {
		return nil
	}
	var ifaceObjs []types.Object
	if interfaces.ElementsAs(ctx, &ifaceObjs, true).HasError() {
		return nil
	}
	var entries []bgpPasswordEntry
	for i, iface := range ifaceObjs {
		bgpConnections, ok := iface.Attributes()["bgp_connections"].(types.List)
		if !ok || bgpConnections.IsNull() || bgpConnections.IsUnknown() {
			continue
		}
		var connObjs []types.Object
		if bgpConnections.ElementsAs(ctx, &connObjs, true).HasError() {
			continue
		}
		for j, conn := range connObjs {
			password, ok := conn.Attributes()["password"].(types.String)
			if !ok {
				continue
			}
			entries = append(entries, bgpPasswordEntry{i, j, password})
		}
	}
	return entries
}

func (r *vxcResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	// Retrieve import ID and save to id attribute
	resource.ImportStatePassthroughID(ctx, path.Root("product_uid"), req, resp)

}

func fromAPICSPConnection(ctx context.Context, c megaport.CSPConnectionConfig) (types.Object, diag.Diagnostics) {
	apiDiags := diag.Diagnostics{}
	switch provider := c.(type) {
	case megaport.CSPConnectionAWS:
		awsModel := &cspConnectionModel{
			ConnectType:       types.StringValue(provider.ConnectType),
			ResourceName:      types.StringValue(provider.ResourceName),
			ResourceType:      types.StringValue(provider.ResourceType),
			VLAN:              types.Int64Value(int64(provider.VLAN)),
			Account:           types.StringValue(provider.Account),
			AmazonAddress:     types.StringValue(provider.AmazonAddress),
			ASN:               types.Int64Value(int64(provider.ASN)),
			AuthKey:           types.StringValue(provider.AuthKey),
			CustomerAddress:   types.StringValue(provider.CustomerAddress),
			CustomerIPAddress: types.StringValue(provider.CustomerIPAddress),
			ID:                types.Int64Value(int64(provider.ID)),
			Name:              types.StringValue(provider.Name),
			OwnerAccount:      types.StringValue(provider.OwnerAccount),
			PeerASN:           types.Int64Value(int64(provider.PeerASN)),
			Type:              types.StringValue(provider.Type),
			VIFID:             types.StringValue(provider.VIFID),
		}
		awsModel.Bandwidths = types.ListNull(types.Int64Type)
		awsModel.IPAddresses = types.ListNull(types.StringType)
		awsModel.Interfaces = types.ListNull(types.ObjectType{}.WithAttributeTypes(cspConnectionInterfaceAttrs))
		awsObject, awsDiags := types.ObjectValueFrom(ctx, cspConnectionFullAttrs, awsModel)
		apiDiags = append(apiDiags, awsDiags...)
		return awsObject, apiDiags
	case megaport.CSPConnectionAWSHC:
		awsHCModel := &cspConnectionModel{
			ConnectType:  types.StringValue(provider.ConnectType),
			ResourceName: types.StringValue(provider.ResourceName),
			ResourceType: types.StringValue(provider.ResourceType),
			Bandwidth:    types.Int64Value(int64(provider.Bandwidth)),
			Name:         types.StringValue(provider.Name),
			OwnerAccount: types.StringValue(provider.OwnerAccount),
			ConnectionID: types.StringValue(provider.ConnectionID),
		}
		bandwidths := []int64{}
		for _, b := range provider.Bandwidths {
			bandwidths = append(bandwidths, int64(b))
		}
		bandwidthList, bandwidthDiags := types.ListValueFrom(ctx, types.Int64Type, bandwidths)
		apiDiags = append(apiDiags, bandwidthDiags...)
		awsHCModel.Bandwidths = bandwidthList
		awsHCModel.IPAddresses = types.ListNull(types.StringType)
		awsHCModel.Interfaces = types.ListNull(types.ObjectType{}.WithAttributeTypes(cspConnectionInterfaceAttrs))
		awsHCObject, awsHCDiags := types.ObjectValueFrom(ctx, cspConnectionFullAttrs, awsHCModel)
		apiDiags = append(apiDiags, awsHCDiags...)
		return awsHCObject, apiDiags
	case megaport.CSPConnectionAzure:
		azureModel := &cspConnectionModel{
			ConnectType:  types.StringValue(provider.ConnectType),
			ResourceName: types.StringValue(provider.ResourceName),
			ResourceType: types.StringValue(provider.ResourceType),
			Bandwidth:    types.Int64Value(int64(provider.Bandwidth)),
			Managed:      types.BoolValue(provider.Managed),
			ServiceKey:   types.StringValue(provider.ServiceKey),
			VLAN:         types.Int64Value(int64(provider.VLAN)),
		}
		azureModel.Bandwidths = types.ListNull(types.Int64Type)
		azureModel.IPAddresses = types.ListNull(types.StringType)
		azureModel.Interfaces = types.ListNull(types.ObjectType{}.WithAttributeTypes(cspConnectionInterfaceAttrs))
		azureObject, azureObjDiags := types.ObjectValueFrom(ctx, cspConnectionFullAttrs, azureModel)
		apiDiags = append(apiDiags, azureObjDiags...)
		return azureObject, apiDiags
	case megaport.CSPConnectionGoogle:
		googleModel := &cspConnectionModel{
			ConnectType:  types.StringValue(provider.ConnectType),
			ResourceName: types.StringValue(provider.ResourceName),
			ResourceType: types.StringValue(provider.ResourceType),
			Bandwidth:    types.Int64Value(int64(provider.Bandwidth)),
			CSPName:      types.StringValue(provider.CSPName),
			PairingKey:   types.StringValue(provider.PairingKey),
		}
		bandwidths := []int64{}

		for _, b := range provider.Bandwidths {
			bandwidths = append(bandwidths, int64(b))
		}
		googleModel.IPAddresses = types.ListNull(types.StringType)
		googleModel.Interfaces = types.ListNull(types.ObjectType{}.WithAttributeTypes(cspConnectionInterfaceAttrs))
		bandwidthList, bwListDiags := types.ListValueFrom(ctx, types.Int64Type, bandwidths)
		apiDiags = append(apiDiags, bwListDiags...)
		googleModel.Bandwidths = bandwidthList
		googleObject, googleObjDiags := types.ObjectValueFrom(ctx, cspConnectionFullAttrs, googleModel)
		apiDiags = append(apiDiags, googleObjDiags...)
		return googleObject, apiDiags
	case megaport.CSPConnectionVirtualRouter:
		virtualRouterModel := &cspConnectionModel{
			ConnectType:       types.StringValue(provider.ConnectType),
			ResourceName:      types.StringValue(provider.ResourceName),
			ResourceType:      types.StringValue(provider.ResourceType),
			VLAN:              types.Int64Value(int64(provider.VLAN)),
			VirtualRouterName: types.StringValue(provider.VirtualRouterName),
		}
		virtualRouterModel.Bandwidths = types.ListNull(types.Int64Type)
		ipAddresses := append([]string{}, provider.IPAddresses...)
		ipList, ipListDiags := types.ListValueFrom(ctx, types.StringType, ipAddresses)
		apiDiags = append(apiDiags, ipListDiags...)
		virtualRouterModel.IPAddresses = ipList
		interfaceList, interfaceListDiags := fromAPICSPConnectionInterfaces(ctx, provider.Interfaces)
		apiDiags = append(apiDiags, interfaceListDiags...)
		virtualRouterModel.Interfaces = interfaceList
		virtualRouterObject, vrObjDiags := types.ObjectValueFrom(ctx, cspConnectionFullAttrs, virtualRouterModel)
		apiDiags = append(apiDiags, vrObjDiags...)
		return virtualRouterObject, apiDiags
	case megaport.CSPConnectionTransit:
		transitModel := &cspConnectionModel{
			ConnectType:        types.StringValue(provider.ConnectType),
			ResourceName:       types.StringValue(provider.ResourceName),
			ResourceType:       types.StringValue(provider.ResourceType),
			CustomerIP4Address: types.StringValue(provider.CustomerIP4Address),
			CustomerIP6Network: types.StringValue(provider.CustomerIP6Network),
			IPv4GatewayAddress: types.StringValue(provider.IPv4GatewayAddress),
			IPv6GatewayAddress: types.StringValue(provider.IPv6GatewayAddress),
		}
		transitModel.Bandwidths = types.ListNull(types.Int64Type)
		transitModel.IPAddresses = types.ListNull(types.StringType)
		transitModel.Interfaces = types.ListNull(types.ObjectType{}.WithAttributeTypes(cspConnectionInterfaceAttrs))
		transitObject, transitObjectDiags := types.ObjectValueFrom(ctx, cspConnectionFullAttrs, transitModel)
		apiDiags = append(apiDiags, transitObjectDiags...)
		return transitObject, apiDiags
	case megaport.CSPConnectionOracle:
		oracleModel := &cspConnectionModel{
			ConnectType:  types.StringValue(provider.ConnectType),
			ResourceName: types.StringValue(provider.ResourceName),
			ResourceType: types.StringValue(provider.ResourceType),
			CSPName:      types.StringValue(provider.CSPName),
			Bandwidth:    types.Int64Value(int64(provider.Bandwidth)),
		}

		// Set VirtualCircuitId if available
		if provider.VirtualCircuitId != "" {
			oracleModel.ConnectionID = types.StringValue(provider.VirtualCircuitId)
		} else {
			oracleModel.ConnectionID = types.StringNull()
		}

		// Set null values for fields that don't apply to Oracle connections
		oracleModel.Bandwidths = types.ListNull(types.Int64Type)
		oracleModel.IPAddresses = types.ListNull(types.StringType)
		oracleModel.Interfaces = types.ListNull(types.ObjectType{}.WithAttributeTypes(cspConnectionInterfaceAttrs))

		// Convert the model to a Terraform Object
		oracleObj, oracleObjDiags := types.ObjectValueFrom(ctx, cspConnectionFullAttrs, oracleModel)
		apiDiags = append(apiDiags, oracleObjDiags...)
		return oracleObj, apiDiags
	case megaport.CSPConnectionIBM:
		ibmModel := &cspConnectionModel{
			ConnectType:       types.StringValue(provider.ConnectType),
			ResourceName:      types.StringValue(provider.ResourceName),
			ResourceType:      types.StringValue(provider.ResourceType),
			AccountID:         types.StringValue(provider.AccountID),
			CustomerASN:       types.Int64Value(int64(provider.CustomerASN)),
			CustomerIPAddress: types.StringValue(provider.CustomerIPAddress),
			ProviderIPAddress: types.StringValue(provider.ProviderIPAddress),
			Bandwidth:         types.Int64Value(int64(provider.Bandwidth)),
			CSPName:           types.StringValue(provider.CSPName),
		}
		bandwidths := []int64{}
		for _, bandwidth := range provider.Bandwidths {
			bandwidths = append(bandwidths, int64(bandwidth))
		}
		bandwidthList, bandwidthListDiags := types.ListValueFrom(ctx, types.Int64Type, bandwidths)
		apiDiags = append(apiDiags, bandwidthListDiags...)
		ibmModel.Bandwidths = bandwidthList
		ibmModel.IPAddresses = types.ListNull(types.StringType)
		ibmModel.Interfaces = types.ListNull(types.ObjectType{}.WithAttributeTypes(cspConnectionInterfaceAttrs))
		ibmObject, ibmObjectDiags := types.ObjectValueFrom(ctx, cspConnectionFullAttrs, ibmModel)
		apiDiags = append(apiDiags, ibmObjectDiags...)
		return ibmObject, apiDiags
	}
	// CSPConnectionOther keeps the API's keys in a map. The SDK interface has no
	// accessor, so read a type with no case above from its JSON instead.
	fields := map[string]any{}
	if other, ok := c.(megaport.CSPConnectionOther); ok {
		fields = other.CSPConnection
	} else if b, err := json.Marshal(c); err == nil {
		_ = json.Unmarshal(b, &fields)
	}
	connectType, _ := fields["connectType"].(string)
	resourceName, _ := fields["resource_name"].(string)
	resourceType, _ := fields["resource_type"].(string)
	otherModel := &cspConnectionModel{
		ConnectType:  types.StringValue(connectType),
		ResourceName: types.StringValue(resourceName),
		ResourceType: types.StringValue(resourceType),
	}
	otherModel.Bandwidths = types.ListNull(types.Int64Type)
	otherModel.IPAddresses = types.ListNull(types.StringType)
	otherModel.Interfaces = types.ListNull(types.ObjectType{}.WithAttributeTypes(cspConnectionInterfaceAttrs))
	if connectType != "" {
		apiDiags.AddWarning(
			"Unsupported CSP connection type",
			fmt.Sprintf("The provider does not support CSP connection type %q yet. "+
				"The csp_connections entry for this connection records only connect_type, resource_name, and resource_type. "+
				"To request support, open an issue at https://github.com/megaport/terraform-provider-megaport/issues.", connectType),
		)
	}
	otherObject, otherObjectDiags := types.ObjectValueFrom(ctx, cspConnectionFullAttrs, otherModel)
	apiDiags = append(apiDiags, otherObjectDiags...)
	return otherObject, apiDiags
}

// vrouterInterfacesUnknown marks interfaces and ip_addresses unknown on each VROUTER entry.
// The other entries stay known: an unknown value there can force replacement of a resource that reads it.
func vrouterInterfacesUnknown(ctx context.Context, conns types.List, diags *diag.Diagnostics) types.List {
	if conns.IsUnknown() {
		return conns
	}
	var models []cspConnectionModel
	diags.Append(conns.ElementsAs(ctx, &models, false)...)
	for i := range models {
		if models[i].ConnectType.ValueString() == "VROUTER" {
			models[i].Interfaces = types.ListUnknown(types.ObjectType{}.WithAttributeTypes(cspConnectionInterfaceAttrs))
			models[i].IPAddresses = types.ListUnknown(types.StringType)
		}
	}
	list, listDiags := types.ListValueFrom(ctx, conns.ElementType(ctx), models)
	diags.Append(listDiags...)
	return list
}

// keepPlannedCSPConnections keeps the planned entries and fills unknown interfaces and ip_addresses from the read entry with the same resource_name.
// It returns the read when an entry with unknown interfaces or ip_addresses has no read entry of that name. Terraform rejects an apply that changes a known planned value.
func keepPlannedCSPConnections(ctx context.Context, planned, read types.List, diags *diag.Diagnostics) types.List {
	var plannedModels, readModels []cspConnectionModel
	diags.Append(planned.ElementsAs(ctx, &plannedModels, false)...)
	diags.Append(read.ElementsAs(ctx, &readModels, false)...)
	readByName := make(map[string]cspConnectionModel, len(readModels))
	for _, m := range readModels {
		readByName[m.ResourceName.ValueString()] = m
	}
	for i, m := range plannedModels {
		if !m.Interfaces.IsUnknown() && !m.IPAddresses.IsUnknown() {
			continue
		}
		got, ok := readByName[m.ResourceName.ValueString()]
		if !ok {
			return read
		}
		if m.Interfaces.IsUnknown() {
			plannedModels[i].Interfaces = got.Interfaces
		}
		if m.IPAddresses.IsUnknown() {
			plannedModels[i].IPAddresses = got.IPAddresses
		}
	}
	list, listDiags := types.ListValueFrom(ctx, planned.ElementType(ctx), plannedModels)
	diags.Append(listDiags...)
	return list
}

// fromAPICSPConnectionInterfaces leaves out the BGP password, which the read call returns in plain text.
func fromAPICSPConnectionInterfaces(ctx context.Context, interfaces []megaport.CSPConnectionVirtualRouterInterface) (types.List, diag.Diagnostics) {
	apiDiags := diag.Diagnostics{}
	interfaceModels := []cspConnectionInterfaceModel{}
	for _, iface := range interfaces {
		ipAddresses, ipDiags := types.ListValueFrom(ctx, types.StringType, append([]string{}, iface.IPAddresses...))
		apiDiags = append(apiDiags, ipDiags...)
		natIPAddresses, natDiags := types.ListValueFrom(ctx, types.StringType, append([]string{}, iface.NatIPAddresses...))
		apiDiags = append(apiDiags, natDiags...)

		routeModels := []ipRouteModel{}
		for _, route := range iface.IPRoutes {
			routeModels = append(routeModels, ipRouteModel{
				Prefix:      types.StringValue(route.Prefix),
				Description: stringOrNull(route.Description),
				NextHop:     types.StringValue(route.NextHop),
			})
		}
		ipRoutes, routeDiags := types.ListValueFrom(ctx, types.ObjectType{}.WithAttributeTypes(ipRouteAttrs), routeModels)
		apiDiags = append(apiDiags, routeDiags...)

		bgpModels := []cspConnectionBGPConnectionModel{}
		for _, bgp := range iface.BGPConnections {
			bgpModels = append(bgpModels, cspConnectionBGPConnectionModel{
				PeerType:           stringOrNull(bgp.PeerType),
				PeerASN:            types.Int64Value(int64(bgp.PeerAsn)),
				LocalASN:           int64PtrOrNull(bgp.LocalAsn),
				LocalIPAddress:     types.StringValue(bgp.LocalIpAddress),
				PeerIPAddress:      types.StringValue(bgp.PeerIpAddress),
				Shutdown:           types.BoolValue(bgp.Shutdown),
				Description:        stringOrNull(bgp.Description),
				MedIn:              int64OrNull(bgp.MedIn),
				MedOut:             int64OrNull(bgp.MedOut),
				BFDEnabled:         types.BoolValue(bgp.BfdEnabled),
				AsOverride:         types.BoolPointerValue(bgp.AsOverride),
				ExportPolicy:       stringOrNull(bgp.ExportPolicy),
				ImportWhitelistID:  int64OrNull(bgp.ImportWhitelist),
				ImportBlacklistID:  int64OrNull(bgp.ImportBlacklist),
				ExportWhitelistID:  int64OrNull(bgp.ExportWhitelist),
				ExportBlacklistID:  int64OrNull(bgp.ExportBlacklist),
				AsPathPrependCount: int64OrNull(bgp.AsPathPrependCount),
			})
		}
		bgpConnections, bgpDiags := types.ListValueFrom(ctx, types.ObjectType{}.WithAttributeTypes(cspConnectionBGPConnectionAttrs), bgpModels)
		apiDiags = append(apiDiags, bgpDiags...)

		interfaceModels = append(interfaceModels, cspConnectionInterfaceModel{
			IPAddresses:    ipAddresses,
			IPRoutes:       ipRoutes,
			NatIPAddresses: natIPAddresses,
			BGPConnections: bgpConnections,
		})
	}
	interfaceList, listDiags := types.ListValueFrom(ctx, types.ObjectType{}.WithAttributeTypes(cspConnectionInterfaceAttrs), interfaceModels)
	apiDiags = append(apiDiags, listDiags...)
	return interfaceList, apiDiags
}

// ModifyPlan reconciles the plan with the live VXC, then refuses, at plan time, any change to a VXC
// that is a member of a Solution (such as a DCI), which Megaport would otherwise refuse at apply time.
// The Solution check runs last so it compares the reconciled plan with the state.
func (r *vxcResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	r.reconcilePlan(ctx, req, resp)
	refuseSolutionMemberChange(ctx, "VXC", req, resp)
}

func (r *vxcResource) reconcilePlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	// Get current state
	var plan, state vxcResourceModel
	diags := diag.Diagnostics{}

	if !req.Plan.Raw.IsNull() {
		planDiags := req.Plan.Get(ctx, &plan)
		resp.Diagnostics.Append(planDiags...)
		if resp.Diagnostics.HasError() {
			return
		}
	}
	if !req.State.Raw.IsNull() {
		stateDiags := req.State.Get(ctx, &state)
		resp.Diagnostics.Append(stateDiags...)
		if resp.Diagnostics.HasError() {
			return
		}
	}

	// If VXC is not yet created, return
	if !state.UID.IsNull() {
		if !req.Plan.Raw.IsNull() {
			aEndStateObj := state.AEndConfiguration
			bEndStateObj := state.BEndConfiguration
			aEndPlanObj := plan.AEndConfiguration
			bEndPlanObj := plan.BEndConfiguration

			// A partner config change can change the interfaces the read call returns in csp_connections.
			if !plan.AEndPartnerConfig.Equal(state.AEndPartnerConfig) || !plan.BEndPartnerConfig.Equal(state.BEndPartnerConfig) {
				plan.CSPConnections = vrouterInterfacesUnknown(ctx, plan.CSPConnections, &resp.Diagnostics)
				resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("csp_connections"), plan.CSPConnections)...)
			}

			// Skip the UID reconciliation below if any end-config object is wholly
			// unknown or null. Unknown objects arise from conditional expressions
			// referencing resources not yet applied; both unknown and null objects
			// would fail to decode into a struct and produce a confusing "Value
			// Conversion Error" rather than a useful diagnostic. (a_end/b_end are
			// Required, so null is defensive.)
			if anyVXCEndObjectUnknownOrNull(aEndStateObj, bEndStateObj, aEndPlanObj, bEndPlanObj) {
				return
			}

			checkBEndVLANUpdatable(ctx, plan, state, &resp.Diagnostics)
			if resp.Diagnostics.HasError() {
				return
			}

			_, aEndPlanCSP := classifyPartner(ctx, plan.AEndPartnerConfig, &resp.Diagnostics)
			_, bEndPlanCSP := classifyPartner(ctx, plan.BEndPartnerConfig, &resp.Diagnostics)
			bEndConnectType := bEndCSPConnectType(ctx, state.CSPConnections, plan.BEndPartnerConfig, &resp.Diagnostics)

			plan.AEndConfiguration = reconcileVXCEnd(ctx, vxcEndReconcileInput{
				endLabel:    "A-End",
				planEndObj:  aEndPlanObj,
				stateEndObj: aEndStateObj,
				planCSP:     aEndPlanCSP,
				diags:       &diags,
			})
			plan.BEndConfiguration = reconcileVXCEnd(ctx, vxcEndReconcileInput{
				endLabel:    "B-End",
				planEndObj:  bEndPlanObj,
				stateEndObj: bEndStateObj,
				planCSP:     cloudBEnd(bEndPlanCSP, bEndConnectType),
				diags:       &diags,
			})
			resp.Diagnostics.Append(diags...)
			if resp.Diagnostics.HasError() {
				return
			}
			resp.Diagnostics.Append(resp.Plan.Set(ctx, &plan)...)
			if resp.Diagnostics.HasError() {
				return
			}

			// The cloud-end pin above hides a port UID change, but the framework
			// already marked the Computed attributes unknown for it.
			restored, err := restoreComputedOnNoOpPlan(resp.Plan.Raw, req.State.Raw, req.Config.Raw)
			if err != nil {
				resp.Diagnostics.AddError("Error Modifying VXC Plan", err.Error())
				return
			}
			resp.Plan.Raw = restored
		}
	}
}

// checkBEndVLANUpdatable rejects a VLAN change that a cloud or transit B-End
// refuses. It warns when state holds a VLAN that older versions never sent.
func checkBEndVLANUpdatable(ctx context.Context, plan, state vxcResourceModel, diags *diag.Diagnostics) {
	connectType := bEndCSPConnectType(ctx, state.CSPConnections, plan.BEndPartnerConfig, diags)
	if connectType == "" {
		return
	}
	var planEnd, stateEnd vxcEndConfigurationModel
	*diags = append(*diags, plan.BEndConfiguration.As(ctx, &planEnd, basetypes.ObjectAsOptions{})...)
	*diags = append(*diags, state.BEndConfiguration.As(ctx, &stateEnd, basetypes.ObjectAsOptions{})...)
	if diags.HasError() {
		return
	}

	const summary = "VLAN cannot be changed on this B-End"
	// A taint orders the VXC again from config. A cloud B-End needs its partner config for that order.
	// A transit order refuses a tagged inner VLAN.
	taint := func(value string) string {
		if plan.BEndPartnerConfig.IsNull() && connectType != "TRANSIT" ||
			connectType == "TRANSIT" && planEnd.InnerVLAN.ValueInt64() > 0 {
			return ""
		}
		return fmt.Sprintf(", or run \"terraform taint <resource address>\" and apply. Terraform then deletes this VXC and orders a new one with the %s", value)
	}
	detail := func(attr string) string {
		return fmt.Sprintf("The B-End of this VXC has connect type %s, and Megaport does not change its %s on a live VXC. Revert the change%s.", connectType, attr, taint("planned "+attr))
	}
	if v := planEnd.OrderedVLAN; !v.IsUnknown() && !v.IsNull() && v.ValueInt64() != 0 &&
		!v.Equal(stateEnd.OrderedVLAN) && !v.Equal(stateEnd.VLAN) {
		diags.AddAttributeError(path.Root("b_end").AtName("ordered_vlan"), summary, detail("ordered_vlan"))
	}
	// -1 (untagged) is a change only when the live inner VLAN is tagged.
	if v := planEnd.InnerVLAN; connectType != "AZURE" && !v.IsUnknown() && !v.IsNull() &&
		((v.ValueInt64() > 0 && !v.Equal(stateEnd.InnerVLAN)) || (v.ValueInt64() == -1 && stateEnd.InnerVLAN.ValueInt64() > 0)) {
		diags.AddAttributeError(path.Root("b_end").AtName("inner_vlan"), summary, detail("inner_vlan"))
	}
	if connectType != "AWS" && connectType != "AWSHC" && connectType != "TRANSIT" {
		return
	}
	if v, live := stateEnd.OrderedVLAN, stateEnd.VLAN; v.Equal(planEnd.OrderedVLAN) && !live.IsUnknown() && !live.IsNull() &&
		((v.ValueInt64() > 0 && !v.Equal(live)) || (v.ValueInt64() == -1 && live.ValueInt64() > 0)) {
		diags.AddAttributeWarning(path.Root("b_end").AtName("ordered_vlan"), "B-End VLAN was never applied",
			fmt.Sprintf("b_end.ordered_vlan is %d, but the live VLAN of this VXC is %d. An earlier provider version saved the change without sending it, and Megaport does not change the VLAN of a %s B-End on a live VXC. Set ordered_vlan to %d%s.",
				v.ValueInt64(), live.ValueInt64(), connectType, live.ValueInt64(), taint("configured ordered_vlan")))
	}
}

type vxcEndReconcileInput struct {
	endLabel    string
	planEndObj  types.Object
	stateEndObj types.Object
	planCSP     bool
	diags       *diag.Diagnostics
}

// anyVXCEndObjectUnknownOrNull reports whether any of the given end-config
// objects is wholly unknown or null.
func anyVXCEndObjectUnknownOrNull(ends ...types.Object) bool {
	for _, end := range ends {
		if end.IsUnknown() || end.IsNull() {
			return true
		}
	}
	return false
}

// reconcileVXCEnd performs the per-end plan reconciliation that ModifyPlan
// applies symmetrically to A-End and B-End: decoding the end configs, fixing
// up an unknown ordered_vlan, and reconciling requested_product_uid against
// the current product UID returned by the API. Returns the re-encoded plan
// end-config object. ModifyPlan cannot mutate state, so nothing here writes
// back to state.
func reconcileVXCEnd(ctx context.Context, in vxcEndReconcileInput) types.Object {
	stateConfig := &vxcEndConfigurationModel{}
	planConfig := &vxcEndConfigurationModel{}
	*in.diags = append(*in.diags, in.stateEndObj.As(ctx, stateConfig, basetypes.ObjectAsOptions{})...)
	*in.diags = append(*in.diags, in.planEndObj.As(ctx, planConfig, basetypes.ObjectAsOptions{})...)

	if stateConfig.OrderedVLAN.IsUnknown() {
		planConfig.OrderedVLAN = stateConfig.VLAN
	}

	switch {
	case planConfig.RequestedProductUID.IsUnknown():
		// Leave unknown as-is: a conditional expression referencing a not-yet-applied
		// resource resolves once that resource exists. Without this case the CSP branch
		// below would clobber the unknown with the current state value.
	case stateConfig.RequestedProductUID.IsNull() && planConfig.RequestedProductUID.IsNull():
		planConfig.RequestedProductUID = stateConfig.CurrentProductUID
	case stateConfig.RequestedProductUID.IsNull():
		// Plan carries an explicit UID and state has none yet; keep the plan value
		// (and skip the CSP branch, which would otherwise overwrite it with null).
	case in.planCSP:
		if !planConfig.RequestedProductUID.IsNull() && planConfig.RequestedProductUID.ValueString() != "" && !planConfig.RequestedProductUID.Equal(stateConfig.RequestedProductUID) {
			tflog.Info(ctx, fmt.Sprintf("Cloud provider port mapping detected for %s", in.endLabel),
				map[string]any{
					"requested_product_uid": planConfig.RequestedProductUID.ValueString(),
					"current_product_uid":   stateConfig.CurrentProductUID.ValueString(),
				},
			)
		}
		planConfig.RequestedProductUID = stateConfig.RequestedProductUID
	}

	newPlanObj, planObjDiags := types.ObjectValueFrom(ctx, vxcEndConfigurationAttrs, planConfig)
	*in.diags = append(*in.diags, planObjDiags...)
	return newPlanObj
}

// vxcPartnersSendableOnUpdate lists the partner configurations the provider
// sends for each end on update. UpdateVXC rejects any B-End configuration that
// is not "vrouter". Cloud partners appear on neither end.
var vxcPartnersSendableOnUpdate = map[string][]string{
	"A-End": {"a-end", "transit", "vrouter"},
	"B-End": {"vrouter"},
}

// partnerSendableOnUpdate reports whether the provider sends the named partner
// config for an end.
func partnerSendableOnUpdate(endLabel string, partner types.String) bool {
	return slices.Contains(vxcPartnersSendableOnUpdate[endLabel], partner.ValueString())
}

// checkPartnerConfigUpdatable rejects a partner-config change the provider
// cannot carry out, so the apply fails instead of reporting a success that
// never reached the live VXC. Three changes qualify: removing the block, any
// change to an end whose live config is a cloud partner, and a partner the
// provider does not send for that end. A cloud partner added to an end that
// has none in state is recorded instead, and warns. So is a value set on a
// cloud partner setting an import left null, which rebuiltOnImport selects.
func checkPartnerConfigUpdatable(ctx context.Context, planPartnerConfig, statePartnerConfig types.Object, endLabel string, rebuiltOnImport bool, diags *diag.Diagnostics) {
	if planPartnerConfig.Equal(statePartnerConfig) {
		return
	}
	planPartner, planCSP := classifyPartner(ctx, planPartnerConfig, diags)
	statePartner, stateCSP := classifyPartner(ctx, statePartnerConfig, diags)

	// A null state with a cloud partner in the plan is the post-import case:
	// the config is recorded, not sent. Warn here rather than in ModifyPlan,
	// which Terraform runs on both the plan walk and the apply walk. A plan
	// that only fills settings the import left null is the same case. A config
	// the user wrote, rather than an import rebuilt, left those settings out on
	// purpose, so filling one there is a change the provider cannot send.
	if planCSP && (statePartnerConfig.IsNull() || (stateCSP && rebuiltOnImport && onlyFillsNulls(planPartnerConfig, statePartnerConfig))) {
		diags.AddWarning(
			"Partner configuration is recorded in state only",
			fmt.Sprintf("Terraform records the %s partner configuration (partner %q) in state. The provider does not send a cloud partner configuration on update, so this does not change the live VXC. Check the value against the live service, because state now reports it.", endLabel, planPartner.ValueString()),
		)
		return
	}

	const summary = "Partner configuration cannot be changed on a live VXC"
	const replaceHint = "Replacing destroys and rebuilds the service."

	switch {
	case planPartnerConfig.IsNull():
		diags.AddError(
			summary,
			fmt.Sprintf("The provider cannot remove a partner configuration from a live VXC, so the %s keeps its %q configuration. Restore the removed block. \"terraform state pull\" prints the recorded block, sensitive values included. Or replace the VXC with \"terraform apply -replace=<resource address>\". %s", endLabel, statePartner.ValueString(), replaceHint),
		)
	case stateCSP:
		diags.AddError(
			summary,
			fmt.Sprintf("The %s of this VXC uses cloud partner %q. The provider does not send a cloud partner configuration on update, so it can neither change nor remove one. Restore the recorded configuration. \"terraform state pull\" prints it, sensitive values included. Or replace the VXC with \"terraform apply -replace=<resource address>\". %s", endLabel, statePartner.ValueString(), replaceHint),
		)
	case !partnerSendableOnUpdate(endLabel, planPartner):
		diags.AddError(
			summary,
			fmt.Sprintf("The provider does not send partner %q on the %s when it updates a VXC, so this change never reaches the live service. Revert the change, or replace the VXC with \"terraform apply -replace=<resource address>\" to build it with the new configuration. %s", planPartner.ValueString(), endLabel, replaceHint),
		)
	}
}

// onlyFillsNulls reports whether plan differs from state only where state is
// null. Every value set in state must be unchanged in plan. It walks nested
// objects. A list that differs at all counts as a change, so a plan that fills
// a null inside a list is not treated as a fill. A whole nested block the state
// does not have is a change too: the import records every block it read, so one
// missing from state was never on the live VXC.
func onlyFillsNulls(plan, state attr.Value) bool {
	if plan.Equal(state) {
		return true
	}
	if plan.IsNull() || plan.IsUnknown() {
		return false
	}
	planObj, planIsObj := plan.(types.Object)
	stateObj, stateIsObj := state.(types.Object)
	if !planIsObj || !stateIsObj {
		return state.IsNull()
	}
	if stateObj.IsNull() {
		return false
	}
	planAttrs := planObj.Attributes()
	for name, stateVal := range stateObj.Attributes() {
		planVal, ok := planAttrs[name]
		if !ok || !onlyFillsNulls(planVal, stateVal) {
			return false
		}
	}
	return true
}

// classifyPartner returns the partner held in a partner-config object, and
// whether that partner is a cloud partner. The internal "transit", "vrouter",
// and "a-end" sentinel partners are not. An unknown partner counts as a cloud
// partner, since it may still resolve to one.
func classifyPartner(ctx context.Context, partnerConfig types.Object, diags *diag.Diagnostics) (types.String, bool) {
	if partnerConfig.IsNull() || partnerConfig.IsUnknown() {
		return types.StringNull(), false
	}
	var partnerConfigModel vxcPartnerConfigurationModel
	*diags = append(*diags, partnerConfig.As(ctx, &partnerConfigModel, basetypes.ObjectAsOptions{})...)
	if partnerConfigModel.Partner.IsNull() {
		return partnerConfigModel.Partner, false
	}
	return partnerConfigModel.Partner, cspPartner(partnerConfigModel.Partner)
}

// cspPartner reports whether a partner is a cloud partner. The internal
// "transit", "vrouter", and "a-end" sentinels are not. An unknown partner
// counts as a cloud partner, since it may still resolve to one.
func cspPartner(partner types.String) bool {
	if partner.IsNull() {
		return false
	}
	switch partner.ValueString() {
	case "transit", "vrouter", "a-end":
		return false
	default:
		return true
	}
}
