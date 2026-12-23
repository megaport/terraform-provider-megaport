package provider

import (
	"context"
	"fmt"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	megaport "github.com/megaport/megaportgo"
)

const dciResourceName = "megaport_dci.dci"

// dciAccValues holds the values of a DCI configuration. A nil costCentre leaves the attribute out,
// and so does an autoRenew of false, which is the default.
type dciAccValues struct {
	name       string
	costCentre *string
	aEnd, bEnd int
	aEndZone   string
	bEndZone   string
	speed      int
	term       int
	autoRenew  bool
}

// config returns the configuration of a DCI with these values.
func (v dciAccValues) config() string {
	optional := ""
	if v.costCentre != nil {
		optional += fmt.Sprintf("cost_centre = %q\n", *v.costCentre)
	}
	if v.autoRenew {
		optional += "auto_renew = true\n"
	}
	if v.aEndZone != "" {
		optional += fmt.Sprintf("a_end_diversity_zone = %q\n", v.aEndZone)
	}
	if v.bEndZone != "" {
		optional += fmt.Sprintf("b_end_diversity_zone = %q\n", v.bEndZone)
	}
	return providerConfig + fmt.Sprintf(`
	data "megaport_location" "a_end" {
		id = %d
	}
	data "megaport_location" "b_end" {
		id = %d
	}
	resource "megaport_dci" "dci" {
		name                 = %q
		a_end_location_id    = data.megaport_location.a_end.id
		b_end_location_id    = data.megaport_location.b_end.id
		speed                = %d
		contract_term_months = %d
		%s
	}`, v.aEnd, v.bEnd, v.name, v.speed, v.term, optional)
}

// TestAccMegaportDCI_Basic orders a DCI with both Ports in the red diversity zone, imports it,
// changes its name and cost centre while removing the zones from the configuration, which keeps them,
// checks that other changes are refused at plan time, and checks that the destroy cancels it.
func TestAccMegaportDCI_Basic(t *testing.T) {
	t.Parallel()
	defer acquireAccTestSlot(t)()
	// The Ports are ordered in red, so both locations must offer it. The change to blue is refused at plan time,
	// before the API is called, so blue need not be on offer.
	locations := findPortTestLocationsWhere(t, 2, "1000 Mbps port capacity in the red diversity zone", func(loc *megaport.LocationV3) bool {
		return loc.DiversityZones != nil && portZoneHasCapacity(loc.DiversityZones.Red, 1000)
	})
	name := RandomTestName()
	costCentre := RandomTestName()
	nameNew := RandomTestName()
	costCentreNew := RandomTestName()

	created := dciAccValues{name: name, costCentre: &costCentre, aEnd: locations[0], bEnd: locations[1], speed: 1000, term: 12, aEndZone: "red", bEndZone: "red"}
	updated := created
	updated.name, updated.costCentre = nameNew, &costCentreNew
	updated.aEndZone, updated.bEndZone = "", ""

	// ModifyPlan refuses each of these changes rather than planning a replace.
	speedChanged := updated
	speedChanged.speed = 10000
	locationsChanged := updated
	locationsChanged.aEnd, locationsChanged.bEnd = updated.bEnd, updated.aEnd
	termChanged := updated
	termChanged.term = 24
	autoRenewChanged := updated
	autoRenewChanged.autoRenew = true
	zoneChanged := updated
	zoneChanged.bEndZone = "blue"
	refused := regexp.MustCompile("Changing a DCI is not supported")

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDCICanceled,
		Steps: []resource.TestStep{
			{
				Config: created.config(),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(dciResourceName, "name", name),
					resource.TestCheckResourceAttr(dciResourceName, "cost_centre", costCentre),
					resource.TestCheckResourceAttr(dciResourceName, "a_end_location_id", fmt.Sprint(created.aEnd)),
					resource.TestCheckResourceAttr(dciResourceName, "b_end_location_id", fmt.Sprint(created.bEnd)),
					resource.TestCheckResourceAttr(dciResourceName, "speed", "1000"),
					resource.TestCheckResourceAttr(dciResourceName, "contract_term_months", "12"),
					resource.TestCheckResourceAttr(dciResourceName, "auto_renew", "false"),
					resource.TestCheckResourceAttrSet(dciResourceName, "provisioning_status"),
					resource.TestCheckResourceAttrSet(dciResourceName, "solution_uid"),
					resource.TestCheckResourceAttrSet(dciResourceName, "a_end_port_uid"),
					resource.TestCheckResourceAttrSet(dciResourceName, "b_end_port_uid"),
					resource.TestCheckResourceAttrSet(dciResourceName, "vxc_uid"),
					resource.TestCheckResourceAttr(dciResourceName, "a_end_diversity_zone", "red"),
					resource.TestCheckResourceAttr(dciResourceName, "b_end_diversity_zone", "red"),
					checkDCIHolds(name, costCentre),
					checkDCIZonesMatchPorts(),
				),
			},
			{
				ResourceName:                         dciResourceName,
				ImportState:                          true,
				ImportStateVerify:                    true,
				ImportStateVerifyIdentifierAttribute: "solution_uid",
				ImportStateIdFunc: func(state *terraform.State) (string, error) {
					return state.RootModule().Resources[dciResourceName].Primary.Attributes["solution_uid"], nil
				},
				ImportStateVerifyIgnore: []string{"provisioning_status"},
			},
			// The update sets the state from the plan, so checkDCIHolds reads the API to check the change was made.
			// The zones left out of the configuration keep the zones the Ports are in.
			{
				Config: updated.config(),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(dciResourceName, plancheck.ResourceActionUpdate),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(dciResourceName, "name", nameNew),
					resource.TestCheckResourceAttr(dciResourceName, "cost_centre", costCentreNew),
					resource.TestCheckResourceAttr(dciResourceName, "a_end_diversity_zone", "red"),
					resource.TestCheckResourceAttr(dciResourceName, "b_end_diversity_zone", "red"),
					checkDCIHolds(nameNew, costCentreNew),
				),
			},
			{
				Config:      speedChanged.config(),
				ExpectError: refused,
			},
			{
				Config:      locationsChanged.config(),
				ExpectError: refused,
			},
			{
				Config:      termChanged.config(),
				ExpectError: refused,
			},
			{
				Config:      autoRenewChanged.config(),
				ExpectError: refused,
			},
			{
				Config:      zoneChanged.config(),
				ExpectError: refused,
			},
		},
	})
}

// TestAccMegaportDCI_CostCentreRemoval checks that removing cost_centre from the configuration keeps the current value,
// and that an empty cost_centre clears it. It orders the DCI without diversity zones,
// and checks that the state shows the zone each Port was placed in.
func TestAccMegaportDCI_CostCentreRemoval(t *testing.T) {
	t.Parallel()
	defer acquireAccTestSlot(t)()
	locations := findVXCPortTestLocations(t, 2)
	name := RandomTestName()
	costCentre := RandomTestName()
	noCostCentre := ""

	created := dciAccValues{name: name, costCentre: &costCentre, aEnd: locations[0], bEnd: locations[1], speed: 1000, term: 12}
	removed := created
	removed.costCentre = nil
	cleared := created
	cleared.costCentre = &noCostCentre
	placedZone := regexp.MustCompile("^(red|blue)$")

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDCICanceled,
		Steps: []resource.TestStep{
			{
				Config: created.config(),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(dciResourceName, "cost_centre", costCentre),
					checkDCIHolds(name, costCentre),
					// The configuration names no zone, so Megaport places each Port, and the state shows where.
					// Both locations offer a zone at this speed, so neither is empty.
					resource.TestMatchResourceAttr(dciResourceName, "a_end_diversity_zone", placedZone),
					resource.TestMatchResourceAttr(dciResourceName, "b_end_diversity_zone", placedZone),
					checkDCIZonesMatchPorts(),
				),
			},
			// Removing cost_centre from the configuration keeps the current value.
			{
				Config: removed.config(),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectEmptyPlan(),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(dciResourceName, "cost_centre", costCentre),
					checkDCIHolds(name, costCentre),
				),
			},
			// An empty cost_centre clears it.
			{
				Config: cleared.config(),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(dciResourceName, plancheck.ResourceActionUpdate),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(dciResourceName, "cost_centre", ""),
					checkDCIHolds(name, ""),
				),
			},
		},
	})
}

// TestAccMegaportDCI_MemberRefused orders a DCI, imports its A-End Port into a megaport_port and its VXC into a megaport_vxc,
// and checks that both show the DCI as their Solution. It checks that a change to them, and their removal from the configuration,
// fail at plan time and cancel nothing. It then removes them from state with removed blocks, which the check allows,
// so that the destroy cancels the DCI as a whole.
func TestAccMegaportDCI_MemberRefused(t *testing.T) {
	t.Parallel()
	defer acquireAccTestSlot(t)()
	locations := findVXCPortTestLocations(t, 2)
	name := RandomTestName()
	costCentre := RandomTestName()
	dci := dciAccValues{name: name, costCentre: &costCentre, aEnd: locations[0], bEnd: locations[1], speed: 1000, term: 12}

	// The names differ from the names of the DCI's members, so the plan after each import changes them.
	members := dci.config() + fmt.Sprintf(`
	resource "megaport_port" "member" {
		product_name           = %q
		port_speed             = 1000
		location_id            = data.megaport_location.a_end.id
		contract_term_months   = 12
		marketplace_visibility = false
	}
	resource "megaport_vxc" "member" {
		product_name         = %q
		rate_limit           = 1000
		contract_term_months = 12
		a_end = {
			requested_product_uid = megaport_dci.dci.a_end_port_uid
		}
		b_end = {
			requested_product_uid = megaport_dci.dci.b_end_port_uid
		}
	}`, RandomTestName(), RandomTestName())
	forgotten := dci.config() + `
	removed {
		from = megaport_port.member
		lifecycle {
			destroy = false
		}
	}
	removed {
		from = megaport_vxc.member
		lifecycle {
			destroy = false
		}
	}`
	refused := regexp.MustCompile(`(?s)(Port belongs to a DCI.*VXC belongs to a DCI|VXC belongs to a DCI.*Port belongs to a DCI)`)

	// importMember imports the member of the DCI that attr names, and checks that it shows the DCI as its Solution.
	importMember := func(resourceName, attr string) resource.TestStep {
		var dciUID, uid string
		return resource.TestStep{
			Config:             members,
			ResourceName:       resourceName,
			ImportState:        true,
			ImportStatePersist: true,
			ImportStateIdFunc: func(state *terraform.State) (string, error) {
				rs, ok := state.RootModule().Resources[dciResourceName]
				if !ok {
					return "", fmt.Errorf("resource %s not found in state", dciResourceName)
				}
				dciUID = rs.Primary.Attributes["solution_uid"]
				uid = rs.Primary.Attributes[attr]
				return uid, nil
			},
			ImportStateCheck: func(states []*terraform.InstanceState) error {
				for _, st := range states {
					if st.Attributes["product_uid"] != uid {
						continue
					}
					if got := st.Attributes["solution_uid"]; got != dciUID {
						return fmt.Errorf("imported %s has solution_uid %q, want %q", resourceName, got, dciUID)
					}
					if got := st.Attributes["solution_type"]; got != megaport.SolutionTypeDCI {
						return fmt.Errorf("imported %s has solution_type %q, want %q", resourceName, got, megaport.SolutionTypeDCI)
					}
					return nil
				}
				return fmt.Errorf("imported %s %s not among the %d states", resourceName, uid, len(states))
			},
		}
	}

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDCICanceled,
		Steps: []resource.TestStep{
			{
				Config: dci.config(),
				Check:  checkDCIHolds(name, costCentre),
			},
			importMember("megaport_port.member", "a_end_port_uid"),
			importMember("megaport_vxc.member", "vxc_uid"),
			// The configuration changes both members.
			{
				Config:      members,
				ExpectError: refused,
			},
			// Leaving the members out of the configuration plans their deletion.
			{
				Config:      dci.config(),
				ExpectError: refused,
			},
			// Removing the members from state calls no plan for them, so the check allows it, and nothing is canceled.
			{
				Config: forgotten,
				Check:  checkDCIHolds(name, costCentre),
			},
		},
	})
}

// checkDCIZonesMatchPorts fails when a diversity zone in state is not the zone its Port is in.
// The state takes the zones from the DCI, so the Ports are read to check where they were ordered or placed.
func checkDCIZonesMatchPorts() resource.TestCheckFunc {
	return func(state *terraform.State) error {
		rs, ok := state.RootModule().Resources[dciResourceName]
		if !ok {
			return fmt.Errorf("resource %s not found in state", dciResourceName)
		}
		client, err := getTestClient()
		if err != nil {
			return err
		}
		for _, end := range []string{"a_end", "b_end"} {
			portUID := rs.Primary.Attributes[end+"_port_uid"]
			zone := rs.Primary.Attributes[end+"_diversity_zone"]
			port, err := client.PortService.GetPort(context.Background(), portUID)
			if err != nil {
				return fmt.Errorf("could not read Port %s: %w", portUID, err)
			}
			if port.DiversityZone != zone {
				return fmt.Errorf("Port %s is in the diversity zone %q, and %s_diversity_zone is %q", portUID, port.DiversityZone, end, zone)
			}
		}
		return nil
	}
}

// checkDCIHolds fails when the DCI the API reports is not an active DCI with the given name and cost centre,
// or when one of its Ports or its VXC has a different cost centre. The API sets the cost centre on every member.
func checkDCIHolds(name, costCentre string) resource.TestCheckFunc {
	return func(state *terraform.State) error {
		rs, ok := state.RootModule().Resources[dciResourceName]
		if !ok {
			return fmt.Errorf("resource %s not found in state", dciResourceName)
		}
		client, err := getTestClient()
		if err != nil {
			return err
		}
		ctx := context.Background()

		uid := rs.Primary.Attributes["solution_uid"]
		solution, err := client.SolutionService.GetSolution(ctx, uid)
		if err != nil {
			return fmt.Errorf("could not read DCI %s: %w", uid, err)
		}
		if !solution.Active || solution.Type != megaport.SolutionTypeDCI {
			return fmt.Errorf("DCI %s has active %t and type %q, want an active %s", uid, solution.Active, solution.Type, megaport.SolutionTypeDCI)
		}
		if solution.Name != name || solution.ServiceLevelReference != costCentre {
			return fmt.Errorf("DCI %s has name %q and cost centre %q, want %q and %q",
				uid, solution.Name, solution.ServiceLevelReference, name, costCentre)
		}

		for _, attr := range []string{"a_end_port_uid", "b_end_port_uid"} {
			portUID := rs.Primary.Attributes[attr]
			port, err := client.PortService.GetPort(ctx, portUID)
			if err != nil {
				return fmt.Errorf("could not read Port %s of DCI %s: %w", portUID, uid, err)
			}
			if port.CostCentre != costCentre {
				return fmt.Errorf("Port %s of DCI %s has cost centre %q, want %q", portUID, uid, port.CostCentre, costCentre)
			}
		}
		vxcUID := rs.Primary.Attributes["vxc_uid"]
		vxc, err := client.VXCService.GetVXC(ctx, vxcUID)
		if err != nil {
			return fmt.Errorf("could not read VXC %s of DCI %s: %w", vxcUID, uid, err)
		}
		if vxc.CostCentre != costCentre {
			return fmt.Errorf("VXC %s of DCI %s has cost centre %q, want %q", vxcUID, uid, vxc.CostCentre, costCentre)
		}
		return nil
	}
}

// testAccCheckDCICanceled checks that every DCI in state is inactive, with both its Ports and its VXC decommissioned.
// GetSolution still reads a canceled DCI.
func testAccCheckDCICanceled(state *terraform.State) error {
	client, err := getTestClient()
	if err != nil {
		return err
	}
	ctx := context.Background()

	for _, rs := range state.RootModule().Resources {
		if rs.Type != "megaport_dci" {
			continue
		}
		uid := rs.Primary.Attributes["solution_uid"]
		solution, err := client.SolutionService.GetSolution(ctx, uid)
		if err != nil {
			return fmt.Errorf("could not read DCI %s after destroy: %w", uid, err)
		}
		if solution.Active {
			return fmt.Errorf("DCI %s is still active after destroy", uid)
		}

		// The cancel decommissions every member before it answers. A member left CANCELLED is still live:
		// its network-side terminate failed, while the DCI reads inactive.
		for _, attr := range []string{"a_end_port_uid", "b_end_port_uid"} {
			portUID := rs.Primary.Attributes[attr]
			if portUID == "" {
				continue
			}
			port, err := client.PortService.GetPort(ctx, portUID)
			if err != nil {
				return fmt.Errorf("could not read Port %s of DCI %s after destroy: %w", portUID, uid, err)
			}
			if port.ProvisioningStatus != megaport.STATUS_DECOMMISSIONED {
				return fmt.Errorf("Port %s of DCI %s has status %s after destroy, want %s", portUID, uid, port.ProvisioningStatus, megaport.STATUS_DECOMMISSIONED)
			}
		}
		if vxcUID := rs.Primary.Attributes["vxc_uid"]; vxcUID != "" {
			vxc, err := client.VXCService.GetVXC(ctx, vxcUID)
			if err != nil {
				return fmt.Errorf("could not read VXC %s of DCI %s after destroy: %w", vxcUID, uid, err)
			}
			if vxc.ProvisioningStatus != megaport.STATUS_DECOMMISSIONED {
				return fmt.Errorf("VXC %s of DCI %s has status %s after destroy, want %s", vxcUID, uid, vxc.ProvisioningStatus, megaport.STATUS_DECOMMISSIONED)
			}
		}
	}
	return nil
}
