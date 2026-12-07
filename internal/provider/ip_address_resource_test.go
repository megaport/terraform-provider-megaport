package provider

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// getIPAddressTestMetroID returns the metro to order test blocks into. A metro
// ID can't be discovered through the SDK, so it is supplied via the environment
// and the test skips when it is absent.
func getIPAddressTestMetroID(t *testing.T) int {
	t.Helper()
	v := os.Getenv("MEGAPORT_TEST_IP_METRO_ID")
	if v == "" {
		t.Skip("MEGAPORT_TEST_IP_METRO_ID must be set for IP Address acceptance tests")
	}
	id, err := strconv.Atoi(v)
	if err != nil {
		t.Fatalf("MEGAPORT_TEST_IP_METRO_ID must be an integer, got %q: %v", v, err)
	}
	return id
}

func ipAddressConfig(name string, metroID, maskLength int, serviceLevelRef, tags string) string {
	slr := ""
	if serviceLevelRef != "" {
		slr = fmt.Sprintf("    service_level_reference = %q\n", serviceLevelRef)
	}
	return providerConfig + fmt.Sprintf(`
resource "megaport_ip_address" "test" {
    product_name = "%s"
    metro_id     = %d
    ip_family    = "IPV4"
    mask_length  = %d
%s
    resource_tags = {
%s
    }
}
`, name, metroID, maskLength, slr, tags)
}

// TestAccMegaportIPAddress_Basic covers the create, import and in-place update
// lifecycle of an IP Address block.
func TestAccMegaportIPAddress_Basic(t *testing.T) {
	t.Parallel()
	defer acquireAccTestSlot(t)()
	metroID := getIPAddressTestMetroID(t)
	name := RandomTestName()
	nameUpdated := RandomTestName()
	resourceName := "megaport_ip_address.test"

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: ipAddressConfig(name, metroID, 29, "cost-centre-1", `        "key1" = "value1"`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(resourceName, "product_name", name),
					resource.TestCheckResourceAttr(resourceName, "ip_family", "IPV4"),
					resource.TestCheckResourceAttr(resourceName, "mask_length", "29"),
					resource.TestCheckResourceAttr(resourceName, "service_level_reference", "cost-centre-1"),
					resource.TestCheckResourceAttr(resourceName, "resource_tags.key1", "value1"),
					resource.TestCheckResourceAttrSet(resourceName, "product_uid"),
					resource.TestCheckResourceAttrSet(resourceName, "ip_network"),
					resource.TestCheckResourceAttrSet(resourceName, "provisioning_status"),
				),
			},
			{
				ResourceName:                         resourceName,
				ImportState:                          true,
				ImportStateVerify:                    true,
				ImportStateVerifyIdentifierAttribute: "product_uid",
				ImportStateVerifyIgnore:              []string{"provisioning_status"},
				ImportStateIdFunc: func(state *terraform.State) (string, error) {
					rs, ok := state.RootModule().Resources[resourceName]
					if !ok {
						return "", fmt.Errorf("resource not found: %s", resourceName)
					}
					return rs.Primary.Attributes["product_uid"], nil
				},
			},
			{
				Config: ipAddressConfig(nameUpdated, metroID, 29, "cost-centre-2", "        \"key1\" = \"value1-updated\"\n        \"key2\" = \"value2\""),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(resourceName, "product_name", nameUpdated),
					resource.TestCheckResourceAttr(resourceName, "service_level_reference", "cost-centre-2"),
					resource.TestCheckResourceAttr(resourceName, "resource_tags.key1", "value1-updated"),
					resource.TestCheckResourceAttr(resourceName, "resource_tags.key2", "value2"),
				),
			},
		},
	})
}

// TestAccMegaportIPAddress_InvalidMaskLength checks that a mask length invalid
// for the IP family is rejected at plan time, before any order is placed.
func TestAccMegaportIPAddress_InvalidMaskLength(t *testing.T) {
	t.Parallel()
	defer acquireAccTestSlot(t)()
	name := RandomTestName()

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				// /20 is not a valid IPV4 mask (24-30); the plan fails before any API call.
				Config:      ipAddressConfig(name, 1, 20, "", `        "key1" = "value1"`),
				ExpectError: regexp.MustCompile("Invalid mask length for IP family"),
			},
		},
	})
}

// TestAccMegaportIPAddress_ForceNew checks that changing a fixed field (the mask
// length) replaces the block rather than updating it in place.
func TestAccMegaportIPAddress_ForceNew(t *testing.T) {
	t.Parallel()
	defer acquireAccTestSlot(t)()
	metroID := getIPAddressTestMetroID(t)
	name := RandomTestName()
	resourceName := "megaport_ip_address.test"

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: ipAddressConfig(name, metroID, 29, "", `        "key1" = "value1"`),
				Check:  resource.TestCheckResourceAttr(resourceName, "mask_length", "29"),
			},
			{
				Config: ipAddressConfig(name, metroID, 30, "", `        "key1" = "value1"`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(resourceName, plancheck.ResourceActionReplace),
					},
				},
				Check: resource.TestCheckResourceAttr(resourceName, "mask_length", "30"),
			},
		},
	})
}
