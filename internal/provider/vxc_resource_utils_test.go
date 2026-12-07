package provider

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	megaport "github.com/megaport/megaportgo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCreateVrouterPartnerConfig_IPsecTunnelOptions verifies the model -> SDK
// mapping for ip_sec_tunnel_options. There is one tunnel per ipSecTunnel
// interface, so the multi-tunnel case is two interfaces. It also covers the
// "nil keeps the API default" behavior for the optional pointer fields and that
// a nil tunnel is omitted entirely (never an empty object).
func TestCreateVrouterPartnerConfig_IPsecTunnelOptions(t *testing.T) {
	ctx := context.Background()

	// pre_shared_key is write-only, so it is null in the plan-derived model and
	// supplied separately via the preSharedKeys map (keyed by interface index).
	fullTunnel := ipSecTunnelOptionsModel{
		SourceIPAddress:      types.StringValue("169.254.1.1"),
		DestinationIPAddress: types.StringValue("203.0.113.1"),
		PreSharedKey:         types.StringNull(),
		Passive:              types.BoolValue(false),
		LocalID:              types.StringValue("local-1"),
		RemoteID:             types.StringValue("remote-1"),
		Phase1Lifetime:       types.Int64Value(7200),
		Phase2Lifetime:       types.Int64Value(3600),
	}
	// Minimal tunnel: only the required fields; optionals left null so the API
	// applies its defaults.
	minimalTunnel := ipSecTunnelOptionsModel{
		SourceIPAddress:      types.StringValue("169.254.2.1"),
		DestinationIPAddress: types.StringValue("203.0.113.2"),
		PreSharedKey:         types.StringNull(),
		Passive:              types.BoolNull(),
		LocalID:              types.StringNull(),
		RemoteID:             types.StringNull(),
		Phase1Lifetime:       types.Int64Null(),
		Phase2Lifetime:       types.Int64Null(),
	}

	fullObj, diags := types.ObjectValueFrom(ctx, ipSecTunnelOptionsAttrs, fullTunnel)
	require.False(t, diags.HasError(), "building full tunnel object: %v", diags)
	minimalObj, diags := types.ObjectValueFrom(ctx, ipSecTunnelOptionsAttrs, minimalTunnel)
	require.False(t, diags.HasError(), "building minimal tunnel object: %v", diags)

	newIface := func(tunnel types.Object) vxcPartnerConfigInterfaceModel {
		return vxcPartnerConfigInterfaceModel{
			InterfaceType:      types.StringValue("ipSecTunnel"),
			IPAddresses:        types.ListNull(types.StringType),
			IPRoutes:           types.ListNull(types.ObjectType{}.WithAttributeTypes(ipRouteAttrs)),
			NatIPAddresses:     types.ListNull(types.StringType),
			Bfd:                types.ObjectNull(bfdConfigAttrs),
			BgpConnections:     types.ListNull(types.ObjectType{}.WithAttributeTypes(bgpVrouterConnectionConfig)),
			IpSecTunnelOptions: tunnel,
			DhcpPools:          types.ListNull(types.ObjectType{}.WithAttributeTypes(dhcpPoolAttrs)),
		}
	}

	// A third interface with no tunnel confirms nil is omitted, not serialized.
	noTunnelIface := newIface(types.ObjectNull(ipSecTunnelOptionsAttrs))

	ifaceList, diags := types.ListValueFrom(ctx, types.ObjectType{}.WithAttributeTypes(vxcVrouterInterfaceAttrs), []vxcPartnerConfigInterfaceModel{
		newIface(fullObj),
		newIface(minimalObj),
		noTunnelIface,
	})
	require.False(t, diags.HasError(), "building interface list: %v", diags)

	model := vxcPartnerConfigVrouterModel{Interfaces: ifaceList}

	preSharedKeys := map[int]string{0: "secret-one", 1: "secret-two"}
	diags, vrouterConfig, _ := createVrouterPartnerConfig(ctx, model, nil, preSharedKeys)
	require.False(t, diags.HasError(), "createVrouterPartnerConfig: %v", diags)
	require.Len(t, vrouterConfig.Interfaces, 3)

	// Fully populated tunnel.
	full := vrouterConfig.Interfaces[0].IpSecTunnelOptions
	require.NotNil(t, full)
	assert.Equal(t, "169.254.1.1", full.SourceIpAddress)
	assert.Equal(t, "203.0.113.1", full.DestinationIpAddress)
	assert.Equal(t, "secret-one", full.PreSharedKey)
	assert.Equal(t, "local-1", full.LocalId)
	assert.Equal(t, "remote-1", full.RemoteId)
	require.NotNil(t, full.Passive)
	assert.False(t, *full.Passive)
	require.NotNil(t, full.Phase1Lifetime)
	assert.Equal(t, 7200, *full.Phase1Lifetime)
	require.NotNil(t, full.Phase2Lifetime)
	assert.Equal(t, 3600, *full.Phase2Lifetime)

	// Minimal tunnel: optional pointers stay nil so the API default applies.
	minimal := vrouterConfig.Interfaces[1].IpSecTunnelOptions
	require.NotNil(t, minimal)
	assert.Equal(t, "169.254.2.1", minimal.SourceIpAddress)
	assert.Equal(t, "203.0.113.2", minimal.DestinationIpAddress)
	assert.Equal(t, "secret-two", minimal.PreSharedKey)
	assert.Empty(t, minimal.LocalId)
	assert.Empty(t, minimal.RemoteId)
	assert.Nil(t, minimal.Passive)
	assert.Nil(t, minimal.Phase1Lifetime)
	assert.Nil(t, minimal.Phase2Lifetime)

	// No tunnel: pointer stays nil so the field is omitted from the payload.
	assert.Nil(t, vrouterConfig.Interfaces[2].IpSecTunnelOptions)
}

// TestCreateVrouterPartnerConfig_DhcpPools verifies the model -> SDK mapping for
// dhcp_pools: every field the configuration sets reaches the order, the optional
// fields stay empty when unset, and an interface with no pool sends no slice.
func TestCreateVrouterPartnerConfig_DhcpPools(t *testing.T) {
	ctx := context.Background()

	poolType := types.ObjectType{}.WithAttributeTypes(dhcpPoolAttrs)

	dnsServers, diags := types.ListValueFrom(ctx, types.StringType, []string{"1.1.1.1", "8.8.8.8"})
	require.False(t, diags.HasError(), "building dns_servers list: %v", diags)

	fullPool := dhcpPoolModel{
		Network:        types.StringValue("192.168.1.0/24"),
		StartIPAddress: types.StringValue("192.168.1.10"),
		EndIPAddress:   types.StringValue("192.168.1.100"),
		DefaultGateway: types.StringValue("192.168.1.1"),
		Description:    types.StringValue("Office LAN DHCP pool"),
		DNSServers:     dnsServers,
	}
	// Only the three required fields; the optionals stay out of the order.
	minimalPool := dhcpPoolModel{
		Network:        types.StringValue("192.168.2.0/24"),
		StartIPAddress: types.StringValue("192.168.2.10"),
		EndIPAddress:   types.StringValue("192.168.2.100"),
		DefaultGateway: types.StringNull(),
		Description:    types.StringNull(),
		DNSServers:     types.ListNull(types.StringType),
	}

	fullList, diags := types.ListValueFrom(ctx, poolType, []dhcpPoolModel{fullPool})
	require.False(t, diags.HasError(), "building full pool list: %v", diags)
	minimalList, diags := types.ListValueFrom(ctx, poolType, []dhcpPoolModel{minimalPool})
	require.False(t, diags.HasError(), "building minimal pool list: %v", diags)

	newIface := func(pools types.List) vxcPartnerConfigInterfaceModel {
		return vxcPartnerConfigInterfaceModel{
			IPAddresses:        types.ListNull(types.StringType),
			IPRoutes:           types.ListNull(types.ObjectType{}.WithAttributeTypes(ipRouteAttrs)),
			NatIPAddresses:     types.ListNull(types.StringType),
			Bfd:                types.ObjectNull(bfdConfigAttrs),
			BgpConnections:     types.ListNull(types.ObjectType{}.WithAttributeTypes(bgpVrouterConnectionConfig)),
			IpSecTunnelOptions: types.ObjectNull(ipSecTunnelOptionsAttrs),
			DhcpPools:          pools,
		}
	}

	ifaceList, diags := types.ListValueFrom(ctx, types.ObjectType{}.WithAttributeTypes(vxcVrouterInterfaceAttrs), []vxcPartnerConfigInterfaceModel{
		newIface(fullList),
		newIface(minimalList),
		newIface(types.ListNull(poolType)),
	})
	require.False(t, diags.HasError(), "building interface list: %v", diags)

	model := vxcPartnerConfigVrouterModel{Interfaces: ifaceList}

	diags, vrouterConfig, _ := createVrouterPartnerConfig(ctx, model, nil, nil)
	require.False(t, diags.HasError(), "createVrouterPartnerConfig: %v", diags)
	require.Len(t, vrouterConfig.Interfaces, 3)

	require.Len(t, vrouterConfig.Interfaces[0].DhcpPools, 1)
	full := vrouterConfig.Interfaces[0].DhcpPools[0]
	assert.Equal(t, "192.168.1.0/24", full.Network)
	assert.Equal(t, "192.168.1.10", full.StartIpAddress)
	assert.Equal(t, "192.168.1.100", full.EndIpAddress)
	assert.Equal(t, "192.168.1.1", full.DefaultGateway)
	assert.Equal(t, "Office LAN DHCP pool", full.Description)
	assert.Equal(t, []string{"1.1.1.1", "8.8.8.8"}, full.DnsServers)

	require.Len(t, vrouterConfig.Interfaces[1].DhcpPools, 1)
	minimal := vrouterConfig.Interfaces[1].DhcpPools[0]
	assert.Equal(t, "192.168.2.0/24", minimal.Network)
	assert.Equal(t, "192.168.2.10", minimal.StartIpAddress)
	assert.Equal(t, "192.168.2.100", minimal.EndIpAddress)
	assert.Empty(t, minimal.DefaultGateway)
	assert.Empty(t, minimal.Description)
	assert.Nil(t, minimal.DnsServers)

	assert.Nil(t, vrouterConfig.Interfaces[2].DhcpPools)
}

// TestCreateVrouterPartnerConfig_BgpAsOverride verifies the model -> SDK mapping
// for the optional as_override BGP field: set true/false round-trips the value,
// and unset (null) leaves the pointer nil so the API default applies.
func TestCreateVrouterPartnerConfig_BgpAsOverride(t *testing.T) {
	ctx := context.Background()

	newBgp := func(asOverride types.Bool) bgpConnectionConfigModel {
		return bgpConnectionConfigModel{
			PeerAsn:        types.Int64Value(65000),
			LocalIPAddress: types.StringValue("169.254.1.1"),
			PeerIPAddress:  types.StringValue("169.254.1.2"),
			AsOverride:     asOverride,
			PermitExportTo: types.ListNull(types.StringType),
			DenyExportTo:   types.ListNull(types.StringType),
		}
	}

	bgpList, diags := types.ListValueFrom(ctx, types.ObjectType{}.WithAttributeTypes(bgpVrouterConnectionConfig), []bgpConnectionConfigModel{
		newBgp(types.BoolValue(true)),
		newBgp(types.BoolValue(false)),
		newBgp(types.BoolNull()),
	})
	require.False(t, diags.HasError(), "building bgp list: %v", diags)

	iface := vxcPartnerConfigInterfaceModel{
		IPAddresses:        types.ListNull(types.StringType),
		IPRoutes:           types.ListNull(types.ObjectType{}.WithAttributeTypes(ipRouteAttrs)),
		NatIPAddresses:     types.ListNull(types.StringType),
		Bfd:                types.ObjectNull(bfdConfigAttrs),
		BgpConnections:     bgpList,
		IpSecTunnelOptions: types.ObjectNull(ipSecTunnelOptionsAttrs),
		DhcpPools:          types.ListNull(types.ObjectType{}.WithAttributeTypes(dhcpPoolAttrs)),
	}
	ifaceList, diags := types.ListValueFrom(ctx, types.ObjectType{}.WithAttributeTypes(vxcVrouterInterfaceAttrs), []vxcPartnerConfigInterfaceModel{iface})
	require.False(t, diags.HasError(), "building interface list: %v", diags)

	model := vxcPartnerConfigVrouterModel{Interfaces: ifaceList}

	diags, vrouterConfig, _ := createVrouterPartnerConfig(ctx, model, nil, nil)
	require.False(t, diags.HasError(), "createVrouterPartnerConfig: %v", diags)
	require.Len(t, vrouterConfig.Interfaces, 1)
	conns := vrouterConfig.Interfaces[0].BgpConnections
	require.Len(t, conns, 3)

	require.NotNil(t, conns[0].AsOverride)
	assert.True(t, *conns[0].AsOverride)

	require.NotNil(t, conns[1].AsOverride)
	assert.False(t, *conns[1].AsOverride)

	assert.Nil(t, conns[2].AsOverride, "unset as_override must stay nil so the API default applies")
}

// TestCreateAEndPartnerConfig_Interfaces covers the deprecated A-End block. The
// values are built from the attr maps rather than from a Go model, so the test
// decodes the same shape Terraform hands the resource.
func TestCreateAEndPartnerConfig_Interfaces(t *testing.T) {
	ctx := context.Background()

	bgpObj, diags := types.ObjectValue(bgpConnectionConfig, map[string]attr.Value{
		"peer_asn":              types.Int64Value(65000),
		"local_asn":             types.Int64Value(64512),
		"local_ip_address":      types.StringValue("169.254.1.1"),
		"peer_ip_address":       types.StringValue("169.254.1.2"),
		"password":              types.StringValue("test-bgp-password"),
		"shutdown":              types.BoolValue(false),
		"description":           types.StringValue("peering"),
		"med_in":                types.Int64Value(100),
		"med_out":               types.Int64Value(200),
		"bfd_enabled":           types.BoolValue(true),
		"as_override":           types.BoolValue(true),
		"export_policy":         types.StringValue("permit"),
		"permit_export_to":      types.ListNull(types.StringType),
		"deny_export_to":        types.ListNull(types.StringType),
		"import_whitelist":      types.StringNull(),
		"import_blacklist":      types.StringNull(),
		"export_whitelist":      types.StringNull(),
		"export_blacklist":      types.StringNull(),
		"as_path_prepend_count": types.Int64Value(2),
	})
	require.False(t, diags.HasError(), "building bgp object: %v", diags)
	bgpList, diags := types.ListValue(types.ObjectType{}.WithAttributeTypes(bgpConnectionConfig), []attr.Value{bgpObj})
	require.False(t, diags.HasError(), "building bgp list: %v", diags)

	ipRouteObj, diags := types.ObjectValue(ipRouteAttrs, map[string]attr.Value{
		"prefix":      types.StringValue("10.0.0.0/24"),
		"description": types.StringValue("route"),
		"next_hop":    types.StringValue("10.0.0.1"),
	})
	require.False(t, diags.HasError(), "building ip route object: %v", diags)
	ipRoutes, diags := types.ListValue(types.ObjectType{}.WithAttributeTypes(ipRouteAttrs), []attr.Value{ipRouteObj})
	require.False(t, diags.HasError(), "building ip route list: %v", diags)

	bfdObj, diags := types.ObjectValue(bfdConfigAttrs, map[string]attr.Value{
		"tx_interval": types.Int64Value(300),
		"rx_interval": types.Int64Value(300),
		"multiplier":  types.Int64Value(3),
	})
	require.False(t, diags.HasError(), "building bfd object: %v", diags)

	ipAddresses, diags := types.ListValue(types.StringType, []attr.Value{types.StringValue("10.0.0.2/30")})
	require.False(t, diags.HasError(), "building ip address list: %v", diags)
	natIPAddresses, diags := types.ListValue(types.StringType, []attr.Value{types.StringValue("10.0.0.3")})
	require.False(t, diags.HasError(), "building nat ip address list: %v", diags)

	fullIface, diags := types.ObjectValue(vxcPartnerConfigAEndInterfaceAttrs, map[string]attr.Value{
		"ip_addresses":     ipAddresses,
		"ip_routes":        ipRoutes,
		"nat_ip_addresses": natIPAddresses,
		"bfd":              bfdObj,
		"bgp_connections":  bgpList,
	})
	require.False(t, diags.HasError(), "building full interface object: %v", diags)

	// A second interface with everything unset proves the order carries each
	// interface, not just the populated one.
	minimalIface, diags := types.ObjectValue(vxcPartnerConfigAEndInterfaceAttrs, map[string]attr.Value{
		"ip_addresses":     types.ListNull(types.StringType),
		"ip_routes":        types.ListNull(types.ObjectType{}.WithAttributeTypes(ipRouteAttrs)),
		"nat_ip_addresses": types.ListNull(types.StringType),
		"bfd":              types.ObjectNull(bfdConfigAttrs),
		"bgp_connections":  types.ListNull(types.ObjectType{}.WithAttributeTypes(bgpConnectionConfig)),
	})
	require.False(t, diags.HasError(), "building minimal interface object: %v", diags)

	ifaceList, diags := types.ListValue(types.ObjectType{}.WithAttributeTypes(vxcPartnerConfigAEndInterfaceAttrs), []attr.Value{fullIface, minimalIface})
	require.False(t, diags.HasError(), "building interface list: %v", diags)

	diags, aEndConfig, _ := createAEndPartnerConfig(ctx, vxcPartnerConfigAEndModel{Interfaces: ifaceList}, nil)
	require.False(t, diags.HasError(), "createAEndPartnerConfig: %v", diags)
	require.Len(t, aEndConfig.Interfaces, 2)

	iface := aEndConfig.Interfaces[0]
	assert.Equal(t, []string{"10.0.0.2/30"}, iface.IpAddresses)
	assert.Equal(t, []string{"10.0.0.3"}, iface.NatIpAddresses)
	require.Len(t, iface.IpRoutes, 1)
	assert.Equal(t, "10.0.0.0/24", iface.IpRoutes[0].Prefix)
	assert.Equal(t, "10.0.0.1", iface.IpRoutes[0].NextHop)
	assert.Equal(t, 300, iface.Bfd.TxInterval)
	assert.Equal(t, 3, iface.Bfd.Multiplier)

	require.Len(t, iface.BgpConnections, 1)
	bgp := iface.BgpConnections[0]
	assert.Equal(t, 65000, bgp.PeerAsn)
	assert.Equal(t, "169.254.1.2", bgp.PeerIpAddress)
	assert.Equal(t, "test-bgp-password", bgp.Password)
	assert.Equal(t, 2, bgp.AsPathPrependCount)
	require.NotNil(t, bgp.LocalAsn)
	assert.Equal(t, 64512, *bgp.LocalAsn)
	require.NotNil(t, bgp.AsOverride)
	assert.True(t, *bgp.AsOverride)

	assert.Empty(t, aEndConfig.Interfaces[1].IpAddresses)
	assert.Empty(t, aEndConfig.Interfaces[1].BgpConnections)
}

// TestIPSecPhaseLifetimeValidator covers the cross-field rule that phase2 must
// be strictly less than phase1, and that the check is skipped when either side
// is unset.
func TestIPSecPhaseLifetimeValidator(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name      string
		phase1    types.Int64
		phase2    types.Int64
		wantError bool
	}{
		{"phase2 less than phase1", types.Int64Value(7200), types.Int64Value(3600), false},
		{"phase2 equal to phase1", types.Int64Value(3600), types.Int64Value(3600), true},
		{"phase2 greater than phase1", types.Int64Value(3600), types.Int64Value(7200), true},
		{"both null", types.Int64Null(), types.Int64Null(), false},
		{"only phase1 set", types.Int64Value(7200), types.Int64Null(), false},
		{"only phase2 set", types.Int64Null(), types.Int64Value(3600), false},
		// Null lifetimes take the API defaults (phase1 28800, phase2 3600).
		{"only phase2 set above default phase1", types.Int64Null(), types.Int64Value(50000), true},
		{"only phase1 set to minimum (default phase2 not less)", types.Int64Value(3600), types.Int64Null(), true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tunnel := ipSecTunnelOptionsModel{
				SourceIPAddress:      types.StringValue("169.254.1.1"),
				DestinationIPAddress: types.StringValue("203.0.113.1"),
				PreSharedKey:         types.StringValue("secret"),
				Passive:              types.BoolNull(),
				LocalID:              types.StringNull(),
				RemoteID:             types.StringNull(),
				Phase1Lifetime:       tc.phase1,
				Phase2Lifetime:       tc.phase2,
			}
			obj, diags := types.ObjectValueFrom(ctx, ipSecTunnelOptionsAttrs, tunnel)
			require.False(t, diags.HasError(), "building object: %v", diags)

			req := validator.ObjectRequest{
				Path:        path.Root("ip_sec_tunnel_options"),
				ConfigValue: obj,
			}
			resp := &validator.ObjectResponse{}
			ipSecPhaseLifetimeValidator{}.ValidateObject(ctx, req, resp)

			assert.Equal(t, tc.wantError, resp.Diagnostics.HasError(), "diagnostics: %v", resp.Diagnostics)
		})
	}
}

// TestVerifyUpdateApplied covers the -1 (requested untagged) / 0 (API
// returned untagged) inner VLAN normalization, a genuine mismatch that must
// still fail, and unrelated fields being unaffected by the normalization.
func TestVerifyUpdateApplied(t *testing.T) {
	cases := []struct {
		name      string
		vxc       *megaport.VXC
		updateReq *megaport.UpdateVXCRequest
		want      bool
	}{
		{
			name: "untagged inner VLAN match: requested -1, API returns 0",
			vxc: &megaport.VXC{
				AEndConfiguration: megaport.VXCEndConfiguration{InnerVLAN: 0},
				BEndConfiguration: megaport.VXCEndConfiguration{InnerVLAN: 0},
			},
			updateReq: &megaport.UpdateVXCRequest{
				AEndInnerVLAN: megaport.PtrTo(-1),
				BEndInnerVLAN: megaport.PtrTo(-1),
			},
			want: true,
		},
		{
			name: "genuine inner VLAN mismatch is not masked",
			vxc: &megaport.VXC{
				AEndConfiguration: megaport.VXCEndConfiguration{InnerVLAN: 200},
			},
			updateReq: &megaport.UpdateVXCRequest{
				AEndInnerVLAN: megaport.PtrTo(100),
			},
			want: false,
		},
		{
			name: "requested -1 but API returns a tagged value is a mismatch",
			vxc: &megaport.VXC{
				AEndConfiguration: megaport.VXCEndConfiguration{InnerVLAN: 100},
			},
			updateReq: &megaport.UpdateVXCRequest{
				AEndInnerVLAN: megaport.PtrTo(-1),
			},
			want: false,
		},
		{
			name: "matching non-zero inner VLAN values still verify",
			vxc: &megaport.VXC{
				AEndConfiguration: megaport.VXCEndConfiguration{InnerVLAN: 100},
				BEndConfiguration: megaport.VXCEndConfiguration{InnerVLAN: 200},
			},
			updateReq: &megaport.UpdateVXCRequest{
				AEndInnerVLAN: megaport.PtrTo(100),
				BEndInnerVLAN: megaport.PtrTo(200),
			},
			want: true,
		},
		{
			name: "unrelated fields (name, rate limit) unaffected by normalization",
			vxc: &megaport.VXC{
				Name:      "updated-name",
				RateLimit: 500,
				AEndConfiguration: megaport.VXCEndConfiguration{
					InnerVLAN: 0,
				},
			},
			updateReq: &megaport.UpdateVXCRequest{
				AEndInnerVLAN: megaport.PtrTo(-1),
				Name:          megaport.PtrTo("updated-name"),
				RateLimit:     megaport.PtrTo(500),
			},
			want: true,
		},
		{
			name: "unrelated field mismatch still fails despite VLAN match",
			vxc: &megaport.VXC{
				Name: "current-name",
				AEndConfiguration: megaport.VXCEndConfiguration{
					InnerVLAN: 0,
				},
			},
			updateReq: &megaport.UpdateVXCRequest{
				AEndInnerVLAN: megaport.PtrTo(-1),
				Name:          megaport.PtrTo("different-name"),
			},
			want: false,
		},
	}

	r := &vxcResource{}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, r.verifyUpdateApplied(tc.vxc, tc.updateReq))
		})
	}
}

func TestFromAPICSPConnection(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name    string
		conn    megaport.CSPConnectionVirtualRouter
		wantIPs []string
	}{
		{
			name: "populated ip_addresses",
			conn: megaport.CSPConnectionVirtualRouter{
				ConnectType:       "VROUTER",
				ResourceName:      "vrouter-a",
				ResourceType:      "vrouter",
				VLAN:              200,
				VirtualRouterName: "mcr-vrouter",
				IPAddresses:       []string{"10.0.0.1/30", "10.0.0.2/30"},
			},
			wantIPs: []string{"10.0.0.1/30", "10.0.0.2/30"},
		},
		{
			name: "empty ip_addresses",
			conn: megaport.CSPConnectionVirtualRouter{
				ConnectType:       "VROUTER",
				ResourceName:      "vrouter-b",
				ResourceType:      "vrouter",
				VLAN:              201,
				VirtualRouterName: "mcr-vrouter-2",
				IPAddresses:       nil,
			},
			wantIPs: []string{},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			obj, diags := fromAPICSPConnection(ctx, tc.conn)
			require.False(t, diags.HasError(), "fromAPICSPConnection: %v", diags)

			var model cspConnectionModel
			diags = obj.As(ctx, &model, basetypes.ObjectAsOptions{})
			require.False(t, diags.HasError(), "decoding object: %v", diags)

			assert.Equal(t, tc.conn.ConnectType, model.ConnectType.ValueString())
			assert.Equal(t, int64(tc.conn.VLAN), model.VLAN.ValueInt64())
			assert.Equal(t, tc.conn.VirtualRouterName, model.VirtualRouterName.ValueString())

			assert.False(t, model.IPAddresses.IsNull(), "ip_addresses should be an empty list, not null")
			var gotIPs []string
			diags = model.IPAddresses.ElementsAs(ctx, &gotIPs, false)
			require.False(t, diags.HasError(), "reading ip_addresses: %v", diags)
			assert.Equal(t, tc.wantIPs, gotIPs)

			assert.False(t, model.Interfaces.IsNull(), "interfaces should be an empty list, not null")
			assert.Empty(t, model.Interfaces.Elements())
		})
	}
}

func TestFromAPICSPConnection_Interfaces(t *testing.T) {
	ctx := context.Background()
	localASN := 64600
	asOverride, noAsOverride := true, false
	conn := megaport.CSPConnectionVirtualRouter{
		ConnectType:       "VROUTER",
		ResourceName:      "a_csp_connection",
		ResourceType:      "a_csp_connection",
		VLAN:              300,
		VirtualRouterName: "mcr-vrouter",
		IPAddresses:       []string{"10.0.0.1/30"},
		Interfaces: []megaport.CSPConnectionVirtualRouterInterface{{
			IPAddresses: []string{"10.0.0.1/30", "2001:db8::1/126"},
			IPRoutes: []megaport.IpRoute{
				{Prefix: "192.0.2.0/24", Description: "static", NextHop: "10.0.0.2"},
				{Prefix: "203.0.113.0/24", NextHop: "10.0.0.2"},
			},
			NatIPAddresses: []string{"198.51.100.10"},
			BGPConnections: []megaport.BgpConnectionConfig{
				{
					PeerAsn:            64512,
					LocalAsn:           &localASN,
					LocalIpAddress:     "10.0.0.1",
					PeerIpAddress:      "10.0.0.2",
					Password:           "test-bgp-password",
					Description:        "primary",
					MedIn:              100,
					MedOut:             200,
					BfdEnabled:         true,
					ExportPolicy:       "permit",
					ImportWhitelist:    11,
					ImportBlacklist:    12,
					ExportWhitelist:    21,
					ExportBlacklist:    22,
					AsPathPrependCount: 2,
					PeerType:           "NON_CLOUD",
					AsOverride:         &asOverride,
				},
				{
					PeerAsn:        64513,
					LocalIpAddress: "10.0.0.1",
					PeerIpAddress:  "10.0.0.3",
					Shutdown:       true,
				},
				{
					PeerAsn:        64514,
					LocalIpAddress: "10.0.0.1",
					PeerIpAddress:  "10.0.0.4",
					AsOverride:     &noAsOverride,
				},
			},
		}, {}},
	}

	obj, diags := fromAPICSPConnection(ctx, conn)
	require.False(t, diags.HasError(), "fromAPICSPConnection: %v", diags)
	assert.NotContains(t, obj.String(), "test-bgp-password")

	var model cspConnectionModel
	require.False(t, obj.As(ctx, &model, basetypes.ObjectAsOptions{}).HasError())
	var ifaces []cspConnectionInterfaceModel
	require.False(t, model.Interfaces.ElementsAs(ctx, &ifaces, false).HasError())
	require.Len(t, ifaces, 2)

	var ips, natIPs []string
	require.False(t, ifaces[0].IPAddresses.ElementsAs(ctx, &ips, false).HasError())
	require.False(t, ifaces[0].NatIPAddresses.ElementsAs(ctx, &natIPs, false).HasError())
	assert.Equal(t, []string{"10.0.0.1/30", "2001:db8::1/126"}, ips)
	assert.Equal(t, []string{"198.51.100.10"}, natIPs)

	var routes []ipRouteModel
	require.False(t, ifaces[0].IPRoutes.ElementsAs(ctx, &routes, false).HasError())
	require.Len(t, routes, 2)
	assert.Equal(t, "192.0.2.0/24", routes[0].Prefix.ValueString())
	assert.Equal(t, "static", routes[0].Description.ValueString())
	assert.Equal(t, "10.0.0.2", routes[0].NextHop.ValueString())
	assert.True(t, routes[1].Description.IsNull())

	var bgps []cspConnectionBGPConnectionModel
	require.False(t, ifaces[0].BGPConnections.ElementsAs(ctx, &bgps, false).HasError())
	require.Len(t, bgps, 3)
	assert.Equal(t, cspConnectionBGPConnectionModel{
		PeerType:           types.StringValue("NON_CLOUD"),
		PeerASN:            types.Int64Value(64512),
		LocalASN:           types.Int64Value(64600),
		LocalIPAddress:     types.StringValue("10.0.0.1"),
		PeerIPAddress:      types.StringValue("10.0.0.2"),
		Shutdown:           types.BoolValue(false),
		Description:        types.StringValue("primary"),
		MedIn:              types.Int64Value(100),
		MedOut:             types.Int64Value(200),
		BFDEnabled:         types.BoolValue(true),
		AsOverride:         types.BoolValue(true),
		ExportPolicy:       types.StringValue("permit"),
		ImportWhitelistID:  types.Int64Value(11),
		ImportBlacklistID:  types.Int64Value(12),
		ExportWhitelistID:  types.Int64Value(21),
		ExportBlacklistID:  types.Int64Value(22),
		AsPathPrependCount: types.Int64Value(2),
	}, bgps[0])
	assert.Equal(t, cspConnectionBGPConnectionModel{
		PeerType:           types.StringNull(),
		PeerASN:            types.Int64Value(64513),
		LocalASN:           types.Int64Null(),
		LocalIPAddress:     types.StringValue("10.0.0.1"),
		PeerIPAddress:      types.StringValue("10.0.0.3"),
		Shutdown:           types.BoolValue(true),
		Description:        types.StringNull(),
		MedIn:              types.Int64Null(),
		MedOut:             types.Int64Null(),
		BFDEnabled:         types.BoolValue(false),
		AsOverride:         types.BoolNull(),
		ExportPolicy:       types.StringNull(),
		ImportWhitelistID:  types.Int64Null(),
		ImportBlacklistID:  types.Int64Null(),
		ExportWhitelistID:  types.Int64Null(),
		ExportBlacklistID:  types.Int64Null(),
		AsPathPrependCount: types.Int64Null(),
	}, bgps[1])
	assert.Equal(t, types.BoolValue(false), bgps[2].AsOverride)

	for name, list := range map[string]types.List{
		"ip_addresses":     ifaces[1].IPAddresses,
		"nat_ip_addresses": ifaces[1].NatIPAddresses,
		"ip_routes":        ifaces[1].IPRoutes,
		"bgp_connections":  ifaces[1].BGPConnections,
	} {
		assert.False(t, list.IsNull(), name)
		assert.Empty(t, list.Elements(), name)
	}
}

func TestFromAPICSPConnection_NonVrouterInterfacesNull(t *testing.T) {
	for _, conn := range []megaport.CSPConnectionConfig{
		megaport.CSPConnectionAWS{ConnectType: "AWS"},
		megaport.CSPConnectionAWSHC{ConnectType: "AWSHC"},
		megaport.CSPConnectionAzure{ConnectType: "AZURE"},
		megaport.CSPConnectionGoogle{ConnectType: "GOOGLE"},
		megaport.CSPConnectionTransit{ConnectType: "TRANSIT"},
		megaport.CSPConnectionOracle{ConnectType: "ORACLE"},
		megaport.CSPConnectionIBM{ConnectType: "IBM"},
	} {
		obj, diags := fromAPICSPConnection(context.Background(), conn)
		require.False(t, diags.HasError(), "fromAPICSPConnection(%T): %v", conn, diags)
		assert.True(t, obj.Attributes()["interfaces"].IsNull(), "%T", conn)
	}
}

// unhandledCSPConnection stands in for a CSP type that a newer SDK models
// before fromAPICSPConnection handles it.
type unhandledCSPConnection struct {
	megaport.CSPConnectionConfig
	ConnectType  string `json:"connectType"`
	ResourceName string `json:"resource_name"`
	ResourceType string `json:"resource_type"`
}

func TestFromAPICSPConnection_UnsupportedType(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name         string
		body         string
		conn         megaport.CSPConnectionConfig
		wantType     string
		wantName     string
		wantWarnings int
	}{
		{
			name: "alibaba",
			body: `{"connectType":"ALIBABA","resource_name":"b_csp_connection","resource_type":"csp_connection",` +
				`"account_id":"1234567890","bandwidth":100,"bandwidths":[100],"csp_name":"Alibaba"}`,
			wantType:     "ALIBABA",
			wantName:     "b_csp_connection",
			wantWarnings: 1,
		},
		{
			name:     "untyped",
			body:     `{"resource_name":"a_csp_connection","resource_type":"csp_connection"}`,
			wantName: "a_csp_connection",
		},
		{
			name:         "modeled by the SDK, no provider case",
			conn:         unhandledCSPConnection{ConnectType: "NEWCLOUD", ResourceName: "b_csp_connection", ResourceType: "csp_connection"},
			wantType:     "NEWCLOUD",
			wantName:     "b_csp_connection",
			wantWarnings: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			conn := tc.conn
			if conn == nil {
				// The API sends a VXC's only CSP connection as an object, not an array.
				var conns megaport.CSPConnection
				require.NoError(t, json.Unmarshal([]byte(tc.body), &conns))
				require.Len(t, conns.CSPConnection, 1)
				require.IsType(t, megaport.CSPConnectionOther{}, conns.CSPConnection[0])
				conn = conns.CSPConnection[0]
			}

			obj, diags := fromAPICSPConnection(ctx, conn)
			require.False(t, diags.HasError(), "fromAPICSPConnection: %v", diags)
			require.Equal(t, tc.wantWarnings, diags.WarningsCount(), "warnings: %v", diags)
			for _, w := range diags.Warnings() {
				assert.Contains(t, w.Detail(), `"`+tc.wantType+`"`)
				assert.Contains(t, w.Detail(), "https://github.com/megaport/terraform-provider-megaport/issues")
			}

			var model cspConnectionModel
			diags = obj.As(ctx, &model, basetypes.ObjectAsOptions{})
			require.False(t, diags.HasError(), "decoding object: %v", diags)

			assert.Equal(t, cspConnectionModel{
				ConnectType:  types.StringValue(tc.wantType),
				ResourceName: types.StringValue(tc.wantName),
				ResourceType: types.StringValue("csp_connection"),
				Bandwidths:   types.ListNull(types.Int64Type),
				IPAddresses:  types.ListNull(types.StringType),
				Interfaces:   types.ListNull(types.ObjectType{}.WithAttributeTypes(cspConnectionInterfaceAttrs)),
			}, model)
		})
	}
}

// vrouterInterfacesFromObject decodes a partner config object down to its
// interface models so the assertions below can read individual fields.
func vrouterInterfacesFromObject(t *testing.T, ctx context.Context, obj basetypes.ObjectValue) []vxcPartnerConfigInterfaceModel {
	t.Helper()
	partner := &vxcPartnerConfigurationModel{}
	require.False(t, obj.As(ctx, partner, basetypes.ObjectAsOptions{}).HasError())
	vrouter := &vxcPartnerConfigVrouterModel{}
	require.False(t, partner.VrouterPartnerConfig.As(ctx, vrouter, basetypes.ObjectAsOptions{}).HasError())
	var ifaces []vxcPartnerConfigInterfaceModel
	require.False(t, vrouter.Interfaces.ElementsAs(ctx, &ifaces, false).HasError())
	return ifaces
}

// vrouterBGPFromObject decodes a partner config object down to the first
// interface's BGP connection models. wantIfaces pins the interface count so a
// build that drops or duplicates an interface fails here, not silently.
func vrouterBGPFromObject(t *testing.T, ctx context.Context, obj basetypes.ObjectValue, wantIfaces int) []bgpConnectionConfigModel {
	t.Helper()
	ifaces := vrouterInterfacesFromObject(t, ctx, obj)
	require.Len(t, ifaces, wantIfaces)
	var bgps []bgpConnectionConfigModel
	require.False(t, ifaces[0].BgpConnections.ElementsAs(ctx, &bgps, false).HasError())
	return bgps
}

// mcrVrouterConn mirrors the shape a real MCR-to-cloud VXC read returns: one
// interface carrying every setting the mapper reads, one BGP session, one
// prefix filter list attached, and a second interface with nothing but its
// address. resourceName is the end label megalith puts on every CSP
// connection. The packet filters only reach a NAT Gateway endpoint in
// practice; they sit here anyway so one fixture covers every field the
// mapper reads.
func mcrVrouterConn(resourceName string) megaport.CSPConnectionVirtualRouter {
	localAsn := 133937
	asOverride := true
	ipMtu := 1500
	innerVLAN := 300
	packetFilterIn := int64(41)
	packetFilterOut := int64(42)
	return megaport.CSPConnectionVirtualRouter{
		ConnectType:  "VROUTER",
		ResourceName: resourceName,
		VLAN:         2125,
		Interfaces: []megaport.CSPConnectionVirtualRouterInterface{{
			IPAddresses:     []string{"169.254.145.218/29"},
			InterfaceType:   "subInterface",
			Description:     "to-gcp",
			IpMtu:           &ipMtu,
			VLAN:            &innerVLAN,
			PacketFilterIn:  &packetFilterIn,
			PacketFilterOut: &packetFilterOut,
			DhcpPools: []megaport.DhcpPoolConfig{{
				Network:        "192.168.1.0/24",
				StartIpAddress: "192.168.1.10",
				EndIpAddress:   "192.168.1.50",
				DefaultGateway: "192.168.1.1",
				Description:    "branch-pool",
				DnsServers:     []string{"1.1.1.1", "8.8.8.8"},
			}},
			IPRoutes: []megaport.IpRoute{{
				Prefix: "10.0.0.0/8", Description: "to-datacenter", NextHop: "169.254.145.217",
			}},
			BGPConnections: []megaport.BgpConnectionConfig{{
				PeerAsn:            16550,
				LocalAsn:           &localAsn,
				LocalIpAddress:     "169.254.145.218",
				PeerIpAddress:      "169.254.145.217",
				PeerType:           "PUB_CLOUD",
				Shutdown:           false,
				Description:        "gcp-ncc-blue",
				MedIn:              100,
				MedOut:             200,
				BfdEnabled:         true,
				ExportPolicy:       "permit",
				AsPathPrependCount: 2,
				AsOverride:         &asOverride,
				ImportWhitelist:    12345,
			}},
		}, {
			IPAddresses:   []string{"169.254.145.226/29"},
			InterfaceType: "subInterface",
		}},
	}
}

// TestBuildVrouterPartnerConfigFromAPI_PopulatesBGP is the regression test for
// the import gap: a VXC read carries the full BGP config, so an imported VXC
// must end up with it in state instead of a null partner config.
func TestBuildVrouterPartnerConfigFromAPI_PopulatesBGP(t *testing.T) {
	ctx := context.Background()

	obj, diags := buildVrouterPartnerConfigFromAPI(ctx, mcrVrouterConn("a_csp_connection"), map[int]string{12345: "allow-in"})
	require.False(t, diags.HasError(), "unexpected diagnostics: %v", diags)
	require.False(t, obj.IsNull(), "partner config must not be null when the API returned BGP data")

	partner := &vxcPartnerConfigurationModel{}
	require.False(t, obj.As(ctx, partner, basetypes.ObjectAsOptions{}).HasError())
	assert.Equal(t, "vrouter", partner.Partner.ValueString())
	assert.True(t, partner.AWSPartnerConfig.IsNull())
	assert.True(t, partner.AzurePartnerConfig.IsNull())
	assert.True(t, partner.PartnerAEndConfig.IsNull())

	bgps := vrouterBGPFromObject(t, ctx, obj, 2)
	require.Len(t, bgps, 1)
	bgp := bgps[0]
	assert.Equal(t, int64(16550), bgp.PeerAsn.ValueInt64())
	assert.Equal(t, int64(133937), bgp.LocalAsn.ValueInt64())
	assert.Equal(t, "169.254.145.218", bgp.LocalIPAddress.ValueString())
	assert.Equal(t, "169.254.145.217", bgp.PeerIPAddress.ValueString())
	assert.Equal(t, "PUB_CLOUD", bgp.PeerType.ValueString())
	assert.Equal(t, int64(100), bgp.MedIn.ValueInt64())
	assert.Equal(t, int64(200), bgp.MedOut.ValueInt64())
	assert.Equal(t, int64(2), bgp.AsPathPrependCount.ValueInt64())
	assert.Equal(t, "permit", bgp.ExportPolicy.ValueString())
	assert.True(t, bgp.BfdEnabled.ValueBool())
	assert.True(t, bgp.AsOverride.ValueBool(), "as_override is echoed by the read and must survive import")
	assert.Equal(t, "allow-in", bgp.ImportWhitelist.ValueString(), "prefix filter list ID must resolve to its description")
	assert.True(t, bgp.ImportBlacklist.IsNull())
	assert.True(t, bgp.ExportWhitelist.IsNull())
	assert.True(t, bgp.ExportBlacklist.IsNull())

	// The read does echo the password, but writing it would persist a live MD5
	// key in plain text in state.
	assert.True(t, bgp.Password.IsNull(), "the password must be left out of state")
	assert.True(t, bgp.PermitExportTo.IsNull(), "this fixture leaves the export lists unset")
	assert.True(t, bgp.DenyExportTo.IsNull(), "this fixture leaves the export lists unset")
}

// TestBuildVrouterPartnerConfigFromAPI_OmittedScalarsStayNull covers the common
// real session: the API omits every optional attribute it has no value for.
// Writing the decoded zero values would make the plan differ from a
// configuration that omits them too, on every apply.
func TestBuildVrouterPartnerConfigFromAPI_OmittedScalarsStayNull(t *testing.T) {
	ctx := context.Background()

	conn := megaport.CSPConnectionVirtualRouter{
		ConnectType:  "VROUTER",
		ResourceName: "a_csp_connection",
		Interfaces: []megaport.CSPConnectionVirtualRouterInterface{{
			IPAddresses: []string{"169.254.1.2/30"},
			IPRoutes:    []megaport.IpRoute{{Prefix: "10.0.0.0/8", NextHop: "169.254.1.1"}},
			BGPConnections: []megaport.BgpConnectionConfig{{
				PeerAsn:        64512,
				LocalIpAddress: "169.254.1.2",
				PeerIpAddress:  "169.254.1.1",
			}},
		}},
	}

	obj, diags := buildVrouterPartnerConfigFromAPI(ctx, conn, nil)
	require.False(t, diags.HasError())
	require.False(t, obj.IsNull())

	bgps := vrouterBGPFromObject(t, ctx, obj, 1)
	require.Len(t, bgps, 1)
	bgp := bgps[0]
	assert.Equal(t, int64(64512), bgp.PeerAsn.ValueInt64())
	assert.True(t, bgp.PeerType.IsNull(), `an empty peer_type would fail its own OneOf validator`)
	assert.True(t, bgp.Description.IsNull())
	assert.True(t, bgp.MedIn.IsNull())
	assert.True(t, bgp.MedOut.IsNull())
	assert.True(t, bgp.ExportPolicy.IsNull())
	assert.True(t, bgp.AsPathPrependCount.IsNull())
	assert.True(t, bgp.Shutdown.IsNull())
	assert.True(t, bgp.BfdEnabled.IsNull())

	partner := &vxcPartnerConfigurationModel{}
	require.False(t, obj.As(ctx, partner, basetypes.ObjectAsOptions{}).HasError())
	vrouter := &vxcPartnerConfigVrouterModel{}
	require.False(t, partner.VrouterPartnerConfig.As(ctx, vrouter, basetypes.ObjectAsOptions{}).HasError())
	var ifaces []vxcPartnerConfigInterfaceModel
	require.False(t, vrouter.Interfaces.ElementsAs(ctx, &ifaces, false).HasError())
	var routes []ipRouteModel
	require.False(t, ifaces[0].IPRoutes.ElementsAs(ctx, &routes, false).HasError())
	require.Len(t, routes, 1)
	assert.True(t, routes[0].Description.IsNull(), "an IP route description the API omitted must stay absent")
}

// TestBuildVrouterPartnerConfigFromAPI_PasswordNotInState checks the read
// password never reaches state. The caller warns about it, so the rebuild that
// drops it stays silent.
func TestBuildVrouterPartnerConfigFromAPI_PasswordNotInState(t *testing.T) {
	ctx := context.Background()

	conn := mcrVrouterConn("a_csp_connection")
	conn.Interfaces[0].BGPConnections[0].Password = "liveMD5Key"

	obj, diags := buildVrouterPartnerConfigFromAPI(ctx, conn, map[int]string{12345: "allow-in"})
	require.False(t, diags.HasError())
	require.False(t, obj.IsNull())
	assert.Equal(t, 0, diags.WarningsCount(), "the password warning belongs to the caller, which sees the skipped ends too")

	bgps := vrouterBGPFromObject(t, ctx, obj, 2)
	require.Len(t, bgps, 1)
	assert.True(t, bgps[0].Password.IsNull())
}

// TestBuildVrouterPartnerConfigFromAPI_InterfaceFields covers the interface
// level: what the read supplies, and what does not come back.
func TestBuildVrouterPartnerConfigFromAPI_InterfaceFields(t *testing.T) {
	ctx := context.Background()

	obj, diags := buildVrouterPartnerConfigFromAPI(ctx, mcrVrouterConn("a_csp_connection"), map[int]string{12345: "allow-in"})
	require.False(t, diags.HasError())

	require.Equal(t, 0, diags.WarningsCount(), "the unreadable-field warning belongs to the caller, which sees the skipped ends too")

	ifaces := vrouterInterfacesFromObject(t, ctx, obj)
	require.Len(t, ifaces, 2)

	var ips []string
	require.False(t, ifaces[0].IPAddresses.ElementsAs(ctx, &ips, false).HasError())
	assert.Equal(t, []string{"169.254.145.218/29"}, ips)

	var routes []ipRouteModel
	require.False(t, ifaces[0].IPRoutes.ElementsAs(ctx, &routes, false).HasError())
	require.Len(t, routes, 1)
	assert.Equal(t, "10.0.0.0/8", routes[0].Prefix.ValueString())
	assert.Equal(t, "to-datacenter", routes[0].Description.ValueString())
	assert.Equal(t, "169.254.145.217", routes[0].NextHop.ValueString())

	assert.Equal(t, "subInterface", ifaces[0].InterfaceType.ValueString())
	assert.Equal(t, "to-gcp", ifaces[0].Description.ValueString())
	assert.Equal(t, int64(1500), ifaces[0].IpMtu.ValueInt64())
	assert.Equal(t, int64(300), ifaces[0].VLAN.ValueInt64())
	assert.Equal(t, int64(41), ifaces[0].PacketFilterIn.ValueInt64())
	assert.Equal(t, int64(42), ifaces[0].PacketFilterOut.ValueInt64())

	var pools []dhcpPoolModel
	require.False(t, ifaces[0].DhcpPools.ElementsAs(ctx, &pools, false).HasError())
	require.Len(t, pools, 1)
	assert.Equal(t, "192.168.1.0/24", pools[0].Network.ValueString())
	assert.Equal(t, "192.168.1.10", pools[0].StartIPAddress.ValueString())
	assert.Equal(t, "192.168.1.50", pools[0].EndIPAddress.ValueString())
	assert.Equal(t, "192.168.1.1", pools[0].DefaultGateway.ValueString())
	assert.Equal(t, "branch-pool", pools[0].Description.ValueString())
	var dns []string
	require.False(t, pools[0].DNSServers.ElementsAs(ctx, &dns, false).HasError())
	assert.Equal(t, []string{"1.1.1.1", "8.8.8.8"}, dns)

	// megalith does not re-serialize the interface bfd block, so no import can
	// recover it.
	assert.True(t, ifaces[0].Bfd.IsNull(), "bfd is not returned by the read")
	assert.True(t, ifaces[0].IpSecTunnelOptions.IsNull(), "a subinterface carries no tunnel")
	assert.True(t, ifaces[0].NatIPAddresses.IsNull())

	// A setting the API left out has to stay absent from state: writing a zero
	// would make the user restate it in the configuration.
	assert.Equal(t, "subInterface", ifaces[1].InterfaceType.ValueString())
	assert.True(t, ifaces[1].Description.IsNull())
	assert.True(t, ifaces[1].IpMtu.IsNull())
	assert.True(t, ifaces[1].VLAN.IsNull())
	assert.True(t, ifaces[1].PacketFilterIn.IsNull())
	assert.True(t, ifaces[1].PacketFilterOut.IsNull())
	assert.True(t, ifaces[1].DhcpPools.IsNull())
	assert.True(t, ifaces[1].IpSecTunnelOptions.IsNull())
	assert.True(t, ifaces[1].IPRoutes.IsNull())
	assert.True(t, ifaces[1].BgpConnections.IsNull())
}

// TestBuildVrouterPartnerConfigFromAPI_IPsecTunnel covers the tunnel interface.
// The read carries the whole tunnel, and a missed one loses a live IPsec
// session on the first apply after the import.
func TestBuildVrouterPartnerConfigFromAPI_IPsecTunnel(t *testing.T) {
	ctx := context.Background()

	passive := true
	phase1Lifetime := 28800
	phase2Lifetime := 3600
	conn := megaport.CSPConnectionVirtualRouter{
		ConnectType:  "VROUTER",
		ResourceName: "a_csp_connection",
		Interfaces: []megaport.CSPConnectionVirtualRouterInterface{{
			InterfaceType: "ipSecTunnel",
			IpSecTunnelOptions: &megaport.IPsecTunnelState{
				SourceIpAddress:      "169.254.100.1",
				DestinationIpAddress: "203.0.113.10",
				Passive:              &passive,
				LocalId:              "mcr-local",
				RemoteId:             "peer-remote",
				Phase1Lifetime:       &phase1Lifetime,
				Phase2Lifetime:       &phase2Lifetime,
			},
		}},
	}

	obj, diags := buildVrouterPartnerConfigFromAPI(ctx, conn, nil)
	require.False(t, diags.HasError())
	require.False(t, obj.IsNull())

	ifaces := vrouterInterfacesFromObject(t, ctx, obj)
	require.Len(t, ifaces, 1)
	assert.Equal(t, "ipSecTunnel", ifaces[0].InterfaceType.ValueString())

	tunnel := &ipSecTunnelOptionsModel{}
	require.False(t, ifaces[0].IpSecTunnelOptions.As(ctx, tunnel, basetypes.ObjectAsOptions{}).HasError())
	assert.Equal(t, "169.254.100.1", tunnel.SourceIPAddress.ValueString())
	assert.Equal(t, "203.0.113.10", tunnel.DestinationIPAddress.ValueString())
	assert.True(t, tunnel.Passive.ValueBool())
	assert.Equal(t, "mcr-local", tunnel.LocalID.ValueString())
	assert.Equal(t, "peer-remote", tunnel.RemoteID.ValueString())
	assert.Equal(t, int64(28800), tunnel.Phase1Lifetime.ValueInt64())
	assert.Equal(t, int64(3600), tunnel.Phase2Lifetime.ValueInt64())

	// The read returns the key in clear, and pre_shared_key is write-only, so a
	// value in state fails the next apply.
	assert.True(t, tunnel.PreSharedKey.IsNull())
}

// TestBuildVrouterPartnerConfigFromAPI_TunnelOmissionsStayNull covers a tunnel
// the API sent with nothing but its two addresses.
func TestBuildVrouterPartnerConfigFromAPI_TunnelOmissionsStayNull(t *testing.T) {
	ctx := context.Background()

	conn := megaport.CSPConnectionVirtualRouter{
		ConnectType:  "VROUTER",
		ResourceName: "a_csp_connection",
		Interfaces: []megaport.CSPConnectionVirtualRouterInterface{{
			InterfaceType: "ipSecTunnel",
			IpSecTunnelOptions: &megaport.IPsecTunnelState{
				SourceIpAddress:      "169.254.100.1",
				DestinationIpAddress: "203.0.113.10",
			},
		}},
	}

	obj, diags := buildVrouterPartnerConfigFromAPI(ctx, conn, nil)
	require.False(t, diags.HasError())

	ifaces := vrouterInterfacesFromObject(t, ctx, obj)
	require.Len(t, ifaces, 1)
	tunnel := &ipSecTunnelOptionsModel{}
	require.False(t, ifaces[0].IpSecTunnelOptions.As(ctx, tunnel, basetypes.ObjectAsOptions{}).HasError())
	assert.True(t, tunnel.Passive.IsNull())
	assert.True(t, tunnel.LocalID.IsNull())
	assert.True(t, tunnel.RemoteID.IsNull())
	assert.True(t, tunnel.Phase1Lifetime.IsNull())
	assert.True(t, tunnel.Phase2Lifetime.IsNull())
}

// TestBuildVrouterPartnerConfigFromAPI_UnresolvedPrefixFilter checks the unsafe
// case is refused: writing a null filter over a live one would make the next
// plan propose removing a route filter.
func TestBuildVrouterPartnerConfigFromAPI_UnresolvedPrefixFilter(t *testing.T) {
	ctx := context.Background()

	obj, diags := buildVrouterPartnerConfigFromAPI(ctx, mcrVrouterConn("a_csp_connection"), map[int]string{999: "some-other-list"})
	assert.False(t, diags.HasError())
	assert.True(t, obj.IsNull(), "an unresolvable prefix filter list must abandon the whole config")
	require.Equal(t, 1, diags.WarningsCount())
	assert.Contains(t, diags.Warnings()[0].Detail(), "12345")
}

// TestBuildVrouterPartnerConfigFromAPI_NoInterfaces covers a vrouter connection
// the API returned without interface data.
func TestBuildVrouterPartnerConfigFromAPI_NoInterfaces(t *testing.T) {
	ctx := context.Background()

	obj, diags := buildVrouterPartnerConfigFromAPI(ctx, megaport.CSPConnectionVirtualRouter{ConnectType: "VROUTER"}, nil)
	assert.False(t, diags.HasError())
	assert.True(t, obj.IsNull())
}

// TestPrefixFilterIDToName covers the three ID cases.
func TestPrefixFilterIDToName(t *testing.T) {
	name, ok := prefixFilterIDToName(0, nil)
	assert.True(t, ok, "an unset ID is not a failure")
	assert.True(t, name.IsNull())

	name, ok = prefixFilterIDToName(7, map[int]string{7: "deny-rfc1918"})
	assert.True(t, ok)
	assert.Equal(t, "deny-rfc1918", name.ValueString())

	_, ok = prefixFilterIDToName(7, map[int]string{8: "other"})
	assert.False(t, ok, "a set ID with no matching list must be reported as unresolvable")
}

// importVXC builds the VXC read an MCR-to-MCR import sees, with one CSP
// connection per end.
func importVXC(conns ...megaport.CSPConnectionVirtualRouter) *megaport.VXC {
	configs := make([]megaport.CSPConnectionConfig, 0, len(conns))
	for _, c := range conns {
		configs = append(configs, c)
	}
	return &megaport.VXC{
		AEndConfiguration: megaport.VXCEndConfiguration{UID: "a-end-uid"},
		BEndConfiguration: megaport.VXCEndConfiguration{UID: "b-end-uid"},
		Resources: &megaport.VXCResources{
			CSPConnection: &megaport.CSPConnection{CSPConnection: configs},
		},
	}
}

// TestFillVrouterPartnerConfigsOnImport_MatchesEndsByResourceName is the test
// that matters most: attaching one end's BGP session to the other end would
// rewrite a live peering on the next apply.
func TestFillVrouterPartnerConfigsOnImport_MatchesEndsByResourceName(t *testing.T) {
	ctx := context.Background()
	products := &MockProductService{
		GetProductTypeFunc: func(_ context.Context, uid string) (string, error) {
			return megaport.PRODUCT_MCR, nil
		},
	}
	mcrs := &MockMCRService{
		ListMCRPrefixFilterListsResult: []*megaport.PrefixFilterList{{Id: 12345, Description: "allow-in"}},
	}
	r := &vxcResource{client: &megaport.Client{ProductService: products, MCRService: mcrs}}

	// The b end is listed first and carries a different peer, so a fix that
	// matched on order or on the VLAN would attach it to the a end.
	bConn := mcrVrouterConn("b_csp_connection")
	bConn.Interfaces[0].BGPConnections[0].PeerIpAddress = "169.254.200.1"
	bConn.Interfaces[0].BGPConnections[0].ImportWhitelist = 0
	aConn := mcrVrouterConn("a_csp_connection")

	state := &vxcResourceModel{
		AEndPartnerConfig: types.ObjectNull(vxcPartnerConfigAttrs),
		BEndPartnerConfig: types.ObjectNull(vxcPartnerConfigAttrs),
	}
	diags := r.fillVrouterPartnerConfigsOnImport(ctx, state, importVXC(bConn, aConn))
	require.False(t, diags.HasError())
	require.Equal(t, 2, diags.WarningsCount(), "the import warnings are emitted once for the VXC, not once per end")
	assert.Equal(t, "Import complete, check the plan before the next apply", diags.Warnings()[0].Summary())
	assert.Equal(t, "Import complete, two BGP settings have no attribute", diags.Warnings()[1].Summary())

	require.False(t, state.AEndPartnerConfig.IsNull())
	require.False(t, state.BEndPartnerConfig.IsNull())
	aBgps := vrouterBGPFromObject(t, ctx, state.AEndPartnerConfig, 2)
	bBgps := vrouterBGPFromObject(t, ctx, state.BEndPartnerConfig, 2)
	require.Len(t, aBgps, 1)
	require.Len(t, bBgps, 1)
	assert.Equal(t, "169.254.145.217", aBgps[0].PeerIPAddress.ValueString())
	assert.Equal(t, "169.254.200.1", bBgps[0].PeerIPAddress.ValueString())
	assert.Equal(t, "allow-in", aBgps[0].ImportWhitelist.ValueString())
	assert.Equal(t, "a-end-uid", products.CapturedGetProductTypeUIDs[0], "the prefix filter lookup must use the end that owns the list")
}

// TestFillVrouterPartnerConfigsOnImport_AmbiguousEnd covers two connections
// labelled for the same end: guessing could attach the wrong BGP session.
func TestFillVrouterPartnerConfigsOnImport_AmbiguousEnd(t *testing.T) {
	ctx := context.Background()
	r := &vxcResource{}

	state := &vxcResourceModel{
		AEndPartnerConfig: types.ObjectNull(vxcPartnerConfigAttrs),
		BEndPartnerConfig: types.ObjectNull(vxcPartnerConfigAttrs),
	}
	vxc := importVXC(mcrVrouterConn("a_csp_connection"), mcrVrouterConn("a_csp_connection"))

	diags := r.fillVrouterPartnerConfigsOnImport(ctx, state, vxc)
	assert.False(t, diags.HasError())
	require.Equal(t, 2, diags.WarningsCount())
	assert.Contains(t, diags.Warnings()[0].Detail(), "a_end_partner_config")
	assert.Equal(t, "Import complete, two BGP settings have no attribute", diags.Warnings()[1].Summary())
	// Naming a setting the import now reads would send the user to the portal
	// for a value already in state.
	for _, attr := range []string{"ip_mtu", "interface_type", "description", "packet_filter", "dhcp_pools", "IPsec", "vlan", "permit_export_to", "deny_export_to"} {
		assert.NotContains(t, diags.Warnings()[1].Detail(), attr)
	}
	assert.True(t, state.AEndPartnerConfig.IsNull(), "an ambiguous end must be left for the user to fill in")
	assert.True(t, state.BEndPartnerConfig.IsNull())
}

// TestFillVrouterPartnerConfigsOnImport_NoBGPConnections covers the shape an
// IPsec-only VXC returns. Naming two BGP settings on a service with no BGP
// session sends the user looking for a peering that is not there.
func TestFillVrouterPartnerConfigsOnImport_NoBGPConnections(t *testing.T) {
	ctx := context.Background()
	r := &vxcResource{}

	conn := mcrVrouterConn("a_csp_connection")
	for i := range conn.Interfaces {
		conn.Interfaces[i].BGPConnections = nil
	}

	state := &vxcResourceModel{
		AEndPartnerConfig: types.ObjectNull(vxcPartnerConfigAttrs),
		BEndPartnerConfig: types.ObjectNull(vxcPartnerConfigAttrs),
	}
	diags := r.fillVrouterPartnerConfigsOnImport(ctx, state, importVXC(conn))
	require.False(t, diags.HasError())
	require.Equal(t, 1, diags.WarningsCount())
	assert.Equal(t, "Import complete, check the plan before the next apply", diags.Warnings()[0].Summary())
	assert.False(t, state.AEndPartnerConfig.IsNull())
}

// TestFillVrouterPartnerConfigsOnImport_PasswordWarningReachesSkippedEnd covers
// an end Terraform cannot rebuild. The user has to write that end by hand, and
// a live MD5 password is the one setting the portal will not show them.
func TestFillVrouterPartnerConfigsOnImport_PasswordWarningReachesSkippedEnd(t *testing.T) {
	ctx := context.Background()
	r := &vxcResource{}

	first := mcrVrouterConn("a_csp_connection")
	first.Interfaces[0].BGPConnections[0].Password = "liveMD5Key"
	second := mcrVrouterConn("a_csp_connection")
	second.Interfaces[0].BGPConnections[0].PeerIpAddress = "169.254.200.1"
	second.Interfaces[0].BGPConnections[0].Password = "otherMD5Key"

	state := &vxcResourceModel{
		AEndPartnerConfig: types.ObjectNull(vxcPartnerConfigAttrs),
		BEndPartnerConfig: types.ObjectNull(vxcPartnerConfigAttrs),
	}
	diags := r.fillVrouterPartnerConfigsOnImport(ctx, state, importVXC(first, second))
	require.False(t, diags.HasError())
	require.True(t, state.AEndPartnerConfig.IsNull(), "an ambiguous end is never rebuilt, so no builder warning can reach the user")

	details := []string{}
	for _, w := range diags.Warnings() {
		if w.Summary() != "A BGP connection has a password Terraform did not import" {
			continue
		}
		assert.NotContains(t, w.Detail(), "MD5Key", "the warning must not echo the password")
		details = append(details, w.Detail())
	}
	require.Len(t, details, 2, "every connection is scanned, matched or not")
	assert.Contains(t, details[0], "169.254.145.217")
	assert.Contains(t, details[1], "169.254.200.1")
}

// TestFillVrouterPartnerConfigsOnImport_NoVrouterConnections covers a VXC with
// no vrouter end, such as port to port, where there is nothing to rebuild. A nil
// client would panic on any API call, so reaching the end proves none is made.
func TestFillVrouterPartnerConfigsOnImport_NoVrouterConnections(t *testing.T) {
	ctx := context.Background()
	r := &vxcResource{}

	state := &vxcResourceModel{
		AEndPartnerConfig: types.ObjectNull(vxcPartnerConfigAttrs),
		BEndPartnerConfig: types.ObjectNull(vxcPartnerConfigAttrs),
	}

	diags := r.fillVrouterPartnerConfigsOnImport(ctx, state, &megaport.VXC{})
	assert.False(t, diags.HasError())
	assert.Equal(t, 0, diags.WarningsCount(), "a VXC with no router end has no unreadable interface to warn about")
	assert.True(t, state.AEndPartnerConfig.IsNull())
	assert.True(t, state.BEndPartnerConfig.IsNull())
}

// MockProductService stubs the Products API. Only GetProductType and
// ListProducts are exercised; the rest satisfy the interface.
type MockProductService struct {
	GetProductTypeFunc         func(ctx context.Context, productUID string) (string, error)
	CapturedGetProductTypeUIDs []string
	ListProductsResult         []megaport.Product
	ListProductsErr            error
	ListProductsCalls          int
}

func (m *MockProductService) GetProductType(ctx context.Context, productUID string) (string, error) {
	m.CapturedGetProductTypeUIDs = append(m.CapturedGetProductTypeUIDs, productUID)
	if m.GetProductTypeFunc != nil {
		return m.GetProductTypeFunc(ctx, productUID)
	}
	return "", nil
}

func (m *MockProductService) ExecuteOrder(ctx context.Context, requestBody interface{}) (*[]byte, error) {
	return nil, nil
}

func (m *MockProductService) ListProducts(ctx context.Context) ([]megaport.Product, error) {
	m.ListProductsCalls++
	return m.ListProductsResult, m.ListProductsErr
}

func (m *MockProductService) ModifyProduct(ctx context.Context, req *megaport.ModifyProductRequest) (*megaport.ModifyProductResponse, error) {
	return nil, nil
}

func (m *MockProductService) DeleteProduct(ctx context.Context, req *megaport.DeleteProductRequest) (*megaport.DeleteProductResponse, error) {
	return nil, nil
}

func (m *MockProductService) RestoreProduct(ctx context.Context, productId string) (*megaport.RestoreProductResponse, error) {
	return nil, nil
}

func (m *MockProductService) ManageProductLock(ctx context.Context, req *megaport.ManageProductLockRequest) (*megaport.ManageProductLockResponse, error) {
	return nil, nil
}

func (m *MockProductService) ValidateProductOrder(ctx context.Context, requestBody interface{}) error {
	return nil
}

func (m *MockProductService) ListProductResourceTags(ctx context.Context, productID string) ([]megaport.ResourceTag, error) {
	return nil, nil
}

func (m *MockProductService) UpdateProductResourceTags(ctx context.Context, productUID string, tagsReq *megaport.UpdateProductResourceTagsRequest) error {
	return nil
}

func (m *MockProductService) GetProductPricing(ctx context.Context, req megaport.PriceBookRequest) (*megaport.PriceBookDTO, error) {
	return nil, nil
}

func (m *MockProductService) GetProductPricingForCompany(ctx context.Context, req *megaport.GetProductPricingRequest) (*megaport.PriceBookDTO, error) {
	return nil, nil
}

// TestFillVrouterPartnerConfigsOnImport_UnlabeledConnection covers a read that
// carries router data with no end name. Silence would look identical to a VXC
// with no router configuration at all.
func TestFillVrouterPartnerConfigsOnImport_UnlabeledConnection(t *testing.T) {
	ctx := context.Background()
	r := &vxcResource{}

	state := &vxcResourceModel{
		AEndPartnerConfig: types.ObjectNull(vxcPartnerConfigAttrs),
		BEndPartnerConfig: types.ObjectNull(vxcPartnerConfigAttrs),
	}

	diags := r.fillVrouterPartnerConfigsOnImport(ctx, state, importVXC(mcrVrouterConn("")))
	assert.False(t, diags.HasError())
	require.Equal(t, 2, diags.WarningsCount(), "the unmatched end, plus the BGP-settings warning")
	assert.Contains(t, diags.Warnings()[0].Detail(), "neither a_csp_connection nor b_csp_connection")
	assert.True(t, state.AEndPartnerConfig.IsNull())
	assert.True(t, state.BEndPartnerConfig.IsNull())
}

// TestFillVrouterPartnerConfigsOnImport_UnexpectedResourceName covers names
// that are not the two megalith uses. Reading "a_unrelated" as the a end would
// attach a stranger's BGP session to a live circuit.
func TestFillVrouterPartnerConfigsOnImport_UnexpectedResourceName(t *testing.T) {
	ctx := context.Background()
	r := &vxcResource{}

	state := &vxcResourceModel{
		AEndPartnerConfig: types.ObjectNull(vxcPartnerConfigAttrs),
		BEndPartnerConfig: types.ObjectNull(vxcPartnerConfigAttrs),
	}

	vxc := importVXC(mcrVrouterConn("a_unrelated"), mcrVrouterConn("c_csp_connection"))
	diags := r.fillVrouterPartnerConfigsOnImport(ctx, state, vxc)
	assert.False(t, diags.HasError())
	require.Equal(t, 2, diags.WarningsCount(), "the unmatched ends, plus the BGP-settings warning")
	// Both are reported, so a name megalith stops sending cannot go silent.
	assert.Contains(t, diags.Warnings()[0].Detail(), "2 virtual router connections")
	assert.True(t, state.AEndPartnerConfig.IsNull())
	assert.True(t, state.BEndPartnerConfig.IsNull())
}

// TestFillVrouterPartnerConfigsOnImport_PrefixListLookupFails covers a failed
// API call. The rebuild runs on the import read alone, so a warning here would
// commit a null config that no later refresh retries.
func TestFillVrouterPartnerConfigsOnImport_PrefixListLookupFails(t *testing.T) {
	ctx := context.Background()
	products := &MockProductService{
		GetProductTypeFunc: func(_ context.Context, uid string) (string, error) {
			return "", errors.New("503 service unavailable")
		},
	}
	r := &vxcResource{client: &megaport.Client{ProductService: products}}

	state := &vxcResourceModel{
		AEndPartnerConfig: types.ObjectNull(vxcPartnerConfigAttrs),
		BEndPartnerConfig: types.ObjectNull(vxcPartnerConfigAttrs),
	}

	diags := r.fillVrouterPartnerConfigsOnImport(ctx, state, importVXC(mcrVrouterConn("a_csp_connection")))
	require.True(t, diags.HasError(), "a transient failure must fail the import, not commit a partial one")
	assert.Contains(t, diags.Errors()[0].Detail(), "503 service unavailable")
	assert.True(t, state.AEndPartnerConfig.IsNull())
}

// TestFillVrouterPartnerConfigsOnImport_DuplicatePrefixListDescription covers a
// referenced list whose description another list shares. Writing the shared
// description would import a config that the next update rejects as ambiguous.
func TestFillVrouterPartnerConfigsOnImport_DuplicatePrefixListDescription(t *testing.T) {
	ctx := context.Background()
	products := &MockProductService{
		GetProductTypeFunc: func(_ context.Context, uid string) (string, error) {
			return megaport.PRODUCT_MCR, nil
		},
	}
	mcrs := &MockMCRService{
		ListMCRPrefixFilterListsResult: []*megaport.PrefixFilterList{
			{Id: 12345, Description: "allow-in"},
			{Id: 67890, Description: "allow-in"},
		},
	}
	r := &vxcResource{client: &megaport.Client{ProductService: products, MCRService: mcrs}}

	state := &vxcResourceModel{
		AEndPartnerConfig: types.ObjectNull(vxcPartnerConfigAttrs),
		BEndPartnerConfig: types.ObjectNull(vxcPartnerConfigAttrs),
	}

	// mcrVrouterConn references list 12345 on its BGP connection.
	diags := r.fillVrouterPartnerConfigsOnImport(ctx, state, importVXC(mcrVrouterConn("a_csp_connection")))
	assert.False(t, diags.HasError())
	require.Equal(t, 2, diags.WarningsCount(), "the shared description, plus the BGP-settings warning")
	assert.Contains(t, diags.Warnings()[0].Detail(), "shares the description")
	assert.True(t, state.AEndPartnerConfig.IsNull())
}
