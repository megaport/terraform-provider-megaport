package provider

import (
	"context"
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

func TestAccMegaportMVEAruba_Basic(t *testing.T) {
	t.Parallel()
	defer acquireAccTestSlot(t)()
	locationID, _ := findMVETestLocation(t, 4)
	mveName := RandomTestName()
	mveKey := RandomTestName()
	mveNameNew := RandomTestName()
	costCentre := RandomTestName()
	costCentreNew := RandomTestName()
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: providerConfig + fmt.Sprintf(`
				data "megaport_location" "test_location" {
					id = %d
				}

				data "megaport_mve_images" "aruba" {
  					vendor_filter = "Aruba"
  					id_filter = %d
				}

				resource "megaport_mve" "mve" {
                    product_name  = "%s"
                    location_id = data.megaport_location.test_location.id
                    contract_term_months        = 1
					cost_centre = "%s"
					diversity_zone = "red"

                    vendor_config = {
                        vendor = "aruba"
                        product_size = "SMALL"
						mve_label = "MVE 2/8"
                        image_id = data.megaport_mve_images.aruba.mve_images.0.id
						account_name = "%s"
						account_key = "%s"
						system_tag = "Preconfiguration-aruba-test-1"
                    }

					resource_tags = {
						"key1" = "value1"
						"key2" = "value2"
					}

					vnics = [{
						description = "Data Plane"
					},
					{
						description = "Control Plane"
					},
					{
						description = "Management Plane"
					},
					{
						description = "Extra Plane"
					}
					]
                  }`, locationID, MVEArubaImageID, mveName, costCentre, mveName, mveKey),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("megaport_mve.mve", "product_name", mveName),
					resource.TestCheckResourceAttr("megaport_mve.mve", "cost_centre", costCentre),
					resource.TestCheckResourceAttr("megaport_mve.mve", "product_type", "MVE"),
					resource.TestCheckResourceAttr("megaport_mve.mve", "contract_term_months", "1"),
					resource.TestCheckResourceAttr("megaport_mve.mve", "vendor", "ARUBA"),
					resource.TestCheckResourceAttr("megaport_mve.mve", "mve_size", "SMALL"),
					resource.TestCheckResourceAttr("megaport_mve.mve", "resource_tags.key1", "value1"),
					resource.TestCheckResourceAttr("megaport_mve.mve", "resource_tags.key2", "value2"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "product_uid"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "product_id"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "provisioning_status"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "create_date"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "created_by"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "market"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "location_id"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "company_uid"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "company_name"),
					resource.TestCheckResourceAttr("megaport_mve.mve", "diversity_zone", "red"),
				),
			},
			// ImportState testing
			{
				ResourceName:                         "megaport_mve.mve",
				ImportState:                          true,
				ImportStateVerify:                    true,
				ImportStateVerifyIdentifierAttribute: "product_uid",
				ImportStateIdFunc: func(state *terraform.State) (string, error) {
					resourceName := "megaport_mve.mve"
					var rawState map[string]string
					for _, m := range state.Modules {
						if len(m.Resources) > 0 {
							if v, ok := m.Resources[resourceName]; ok {
								rawState = v.Primary.Attributes
							}
						}
					}
					return rawState["product_uid"], nil
				},
				ImportStateVerifyIgnore: []string{"last_updated", "contract_start_date", "contract_end_date", "live_date", "vendor_config", "resources", "provisioning_status"},
			},
			// Update Testing
			{
				Config: providerConfig + fmt.Sprintf(`
				data "megaport_location" "test_location" {
					id = %d
				}
				data "megaport_mve_images" "aruba" {
  					vendor_filter = "Aruba"
  					id_filter = %d
				}
				// Use mixed casing on vendor/size to verify the provider treats them
				// case-insensitively and does NOT force a destroy+recreate.
				resource "megaport_mve" "mve" {
                    product_name  = "%s"
					cost_centre = "%s"
                    location_id = data.megaport_location.test_location.id
                    contract_term_months        = 1
					diversity_zone = "red"

					resource_tags = {
						"key1updated" = "value1updated"
						"key2updated" = "value2updated"
					}

                    vendor_config = {
                        vendor = "aRuBa"
                        product_size = "SmAlL"
						mve_label = "MVE 2/8"
                        image_id = data.megaport_mve_images.aruba.mve_images.0.id
						account_name = "%s"
						account_key = "%s"
						system_tag = "Preconfiguration-aruba-test-1"
                    }

					vnics = [{
						description = "Data Plane"
					},
					{
						description = "Control Plane"
					},
					{
						description = "Management Plane"
					},
					{
						description = "Extra Plane"
					}
					]
                  }`, locationID, MVEArubaImageID, mveNameNew, costCentreNew, mveName, mveKey),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("megaport_mve.mve", plancheck.ResourceActionUpdate),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("megaport_mve.mve", "product_name", mveNameNew),
					resource.TestCheckResourceAttr("megaport_mve.mve", "cost_centre", costCentreNew),
					resource.TestCheckResourceAttr("megaport_mve.mve", "product_type", "MVE"),
					resource.TestCheckResourceAttr("megaport_mve.mve", "contract_term_months", "1"),
					resource.TestCheckResourceAttr("megaport_mve.mve", "vendor", "ARUBA"),
					resource.TestCheckResourceAttr("megaport_mve.mve", "mve_size", "SMALL"),
					resource.TestCheckResourceAttr("megaport_mve.mve", "diversity_zone", "red"),
					resource.TestCheckResourceAttr("megaport_mve.mve", "resource_tags.key1updated", "value1updated"),
					resource.TestCheckResourceAttr("megaport_mve.mve", "resource_tags.key2updated", "value2updated"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "product_uid"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "product_id"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "provisioning_status"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "create_date"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "created_by"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "market"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "location_id"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "company_uid"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "company_name"),
				),
			},
			// ImportState testing after the casing-only update
			{
				ResourceName:                         "megaport_mve.mve",
				ImportState:                          true,
				ImportStateVerify:                    true,
				ImportStateVerifyIdentifierAttribute: "product_uid",
				ImportStateIdFunc: func(state *terraform.State) (string, error) {
					resourceName := "megaport_mve.mve"
					var rawState map[string]string
					for _, m := range state.Modules {
						if len(m.Resources) > 0 {
							if v, ok := m.Resources[resourceName]; ok {
								rawState = v.Primary.Attributes
							}
						}
					}
					return rawState["product_uid"], nil
				},
				ImportStateVerifyIgnore: []string{"last_updated", "contract_start_date", "contract_end_date", "live_date", "vendor_config", "resources", "provisioning_status"},
			},
		},
	})
}

// TestAccMegaportMVEAruba_CostCentreRemoval creates the MVE with the latest
// release, then checks that a rename without cost_centre keeps it and that
// cost_centre = "" clears it.
func TestAccMegaportMVEAruba_CostCentreRemoval(t *testing.T) {
	t.Parallel()
	defer acquireAccTestSlot(t)()
	locationID, _ := findMVETestLocation(t, 4)
	mveName := RandomTestName()
	mveNameNew := RandomTestName()
	mveKey := RandomTestName()
	costCentreName := RandomTestName()

	configFor := func(name, costCentreLine string) string {
		return providerConfig + fmt.Sprintf(`
				data "megaport_location" "test_location" {
					id = %d
				}
				data "megaport_mve_images" "aruba" {
					vendor_filter = "Aruba"
					id_filter = %d
				}
				resource "megaport_mve" "mve" {
					product_name = "%s"
					location_id = data.megaport_location.test_location.id
					contract_term_months = 1
					%s
					diversity_zone = "red"
					vendor_config = {
						vendor = "aruba"
						product_size = "SMALL"
						mve_label = "MVE 2/8"
						image_id = data.megaport_mve_images.aruba.mve_images.0.id
						account_name = "%s"
						account_key = "%s"
						system_tag = "Preconfiguration-aruba-test-1"
					}
					resource_tags = {
						"key1" = "value1"
					}
					vnics = [{
						description = "Data Plane"
					},
					{
						description = "Control Plane"
					},
					{
						description = "Management Plane"
					},
					{
						description = "Extra Plane"
					}]
				}`, locationID, MVEArubaImageID, name, costCentreLine, mveName, mveKey)
	}
	withCostCentre := fmt.Sprintf("cost_centre = %q", costCentreName)

	resource.Test(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				ExternalProviders: map[string]resource.ExternalProvider{
					"megaport": {Source: "megaport/megaport"},
				},
				Config: configFor(mveName, withCostCentre),
				Check:  resource.TestCheckResourceAttr("megaport_mve.mve", "cost_centre", costCentreName),
			},
			{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Config:                   configFor(mveName, withCostCentre),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
			{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Config:                   configFor(mveNameNew, ""),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("megaport_mve.mve", plancheck.ResourceActionUpdate),
						plancheck.ExpectKnownValue("megaport_mve.mve", tfjsonpath.New("cost_centre"), knownvalue.StringExact(costCentreName)),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("megaport_mve.mve", "product_name", mveNameNew),
					resource.TestCheckResourceAttr("megaport_mve.mve", "cost_centre", costCentreName),
					testAccCheckMVECostCentre("megaport_mve.mve", costCentreName),
				),
			},
			{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Config:                   configFor(mveNameNew, `cost_centre = ""`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("megaport_mve.mve", "cost_centre", ""),
					testAccCheckMVECostCentre("megaport_mve.mve", ""),
				),
			},
		},
	})
}

// testAccCheckMVECostCentre reads the MVE from the API, not from state.
func testAccCheckMVECostCentre(name, want string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		rs, ok := s.RootModule().Resources[name]
		if !ok {
			return fmt.Errorf("%s not found in state", name)
		}
		client, err := getTestClient()
		if err != nil {
			return err
		}
		mve, err := client.MVEService.GetMVE(context.Background(), rs.Primary.Attributes["product_uid"])
		if err != nil {
			return fmt.Errorf("could not read MVE %s: %w", rs.Primary.Attributes["product_uid"], err)
		}
		if mve.CostCentre != want {
			return fmt.Errorf("MVE %s has cost centre %q, want %q", mve.UID, mve.CostCentre, want)
		}
		return nil
	}
}

// TestAccMegaportMVEAruba_PromoCode exercises promo_code on megaport_mve
// against the v1.8.0 ordering endpoint. State tracks the config-supplied
// value.
func TestAccMegaportMVEAruba_PromoCode(t *testing.T) {
	t.Parallel()
	defer acquireAccTestSlot(t)()
	locationID, _ := findMVETestLocation(t, 4)
	mveName := RandomTestName()
	mveKey := RandomTestName()
	initialPromo := testPromoCode()
	const otherPromo = "tf-acc-test-promo-other"

	configFor := func(promoLine string) string {
		return providerConfig + fmt.Sprintf(`
		data "megaport_location" "test_location" {
			id = %d
		}
		data "megaport_mve_images" "aruba" {
			vendor_filter = "Aruba"
			id_filter = %d
		}
		resource "megaport_mve" "mve" {
			product_name         = "%s"
			location_id          = data.megaport_location.test_location.id
			contract_term_months = 1
			%s
			vendor_config = {
				vendor       = "aruba"
				product_size = "SMALL"
				mve_label    = "MVE 2/8"
				image_id     = data.megaport_mve_images.aruba.mve_images.0.id
				account_name = "%s"
				account_key  = "%s"
				system_tag   = "Preconfiguration-aruba-test-1"
			}
			vnics = [{
				description = "Data Plane"
			},
			{
				description = "Control Plane"
			},
			{
				description = "Management Plane"
			},
			{
				description = "Extra Plane"
			}]
		}`, locationID, MVEArubaImageID, mveName, promoLine, mveName, mveKey)
	}

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: configFor(fmt.Sprintf(`promo_code = "%s"`, initialPromo)),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("megaport_mve.mve", "promo_code", initialPromo),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "product_uid"),
				),
			},
			{
				Config: configFor(fmt.Sprintf(`promo_code = "%s"`, otherPromo)),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("megaport_mve.mve", "promo_code", otherPromo),
				),
			},
			{
				Config: configFor(""),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr("megaport_mve.mve", "promo_code"),
				),
			},
		},
	})
}

func TestAccMegaportMVEAruba_ContractTermUpdate(t *testing.T) {
	t.Parallel()
	defer acquireAccTestSlot(t)()
	locationID, _ := findMVETestLocation(t, 4)
	mveName := RandomTestName()
	mveKey := RandomTestName()
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: providerConfig + fmt.Sprintf(`
				data "megaport_location" "test_location" {
					id = %d
				}
				data "megaport_mve_images" "aruba" {
					vendor_filter = "Aruba"
					id_filter = %d
				}
				resource "megaport_mve" "mve" {
					product_name = "%s"
					location_id = data.megaport_location.test_location.id
					contract_term_months = 12
					diversity_zone = "red"
					vendor_config = {
						vendor = "aruba"
						product_size = "SMALL"
						mve_label = "MVE 2/8"
						image_id = data.megaport_mve_images.aruba.mve_images.0.id
						account_name = "%s"
						account_key = "%s"
						system_tag = "Preconfiguration-aruba-test-1"
					}
					vnics = [{
						description = "Data Plane"
					},
					{
						description = "Control Plane"
					},
					{
						description = "Management Plane"
					},
					{
						description = "Extra Plane"
					}]
				}`, locationID, MVEArubaImageID, mveName, mveName, mveKey),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("megaport_mve.mve", "contract_term_months", "12"),
					waitForProvisioningStatus("megaport_mve.mve"),
				),
			},
			{
				Config: providerConfig + fmt.Sprintf(`
				data "megaport_location" "test_location" {
					id = %d
				}
				data "megaport_mve_images" "aruba" {
					vendor_filter = "Aruba"
					id_filter = %d
				}
				resource "megaport_mve" "mve" {
					product_name = "%s"
					location_id = data.megaport_location.test_location.id
					contract_term_months = 24
					diversity_zone = "red"
					vendor_config = {
						vendor = "aruba"
						product_size = "SMALL"
						mve_label = "MVE 2/8"
						image_id = data.megaport_mve_images.aruba.mve_images.0.id
						account_name = "%s"
						account_key = "%s"
						system_tag = "Preconfiguration-aruba-test-1"
					}
					vnics = [{
						description = "Data Plane"
					},
					{
						description = "Control Plane"
					},
					{
						description = "Management Plane"
					},
					{
						description = "Extra Plane"
					}]
				}`, locationID, MVEArubaImageID, mveName, mveName, mveKey),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("megaport_mve.mve", "contract_term_months", "24"),
				),
			},
		},
	})
}

// TestAccMegaportMVEAruba_VnicDescriptionUpdate exercises ESD-1201:
// editing only vnics[*].description must update the MVE in place
// (product_uid preserved), while changing the vNIC count still plans a
// replacement.
func TestAccMegaportMVEAruba_VnicDescriptionUpdate(t *testing.T) {
	t.Parallel()
	defer acquireAccTestSlot(t)()
	locationID, _ := findMVETestLocation(t, 2)
	mveName := RandomTestName()
	mveKey := RandomTestName()

	configWithVnics := func(vnics string) string {
		return providerConfig + fmt.Sprintf(`
			data "megaport_location" "test_location" {
				id = %d
			}
			data "megaport_mve_images" "aruba" {
				vendor_filter = "Aruba"
				id_filter = %d
			}
			resource "megaport_mve" "mve" {
				product_name = "%s"
				location_id = data.megaport_location.test_location.id
				contract_term_months = 12
				diversity_zone = "red"
				vendor_config = {
					vendor = "aruba"
					product_size = "SMALL"
					mve_label = "MVE 2/8"
					image_id = data.megaport_mve_images.aruba.mve_images.0.id
					account_name = "%s"
					account_key = "%s"
					system_tag = "Preconfiguration-aruba-test-1"
				}
				vnics = %s
			}`, locationID, MVEArubaImageID, mveName, mveName, mveKey, vnics)
	}

	twoVnics := `[
		{ description = "Data Plane" },
		{ description = "Control Plane" }
	]`
	twoVnicsRenamed := `[
		{ description = "Data Plane Renamed" },
		{ description = "Control Plane Renamed" }
	]`
	threeVnics := `[
		{ description = "Data Plane Renamed" },
		{ description = "Control Plane Renamed" },
		{ description = "Management Plane" }
	]`

	var originalUID string

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: configWithVnics(twoVnics),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("megaport_mve.mve", "vnics.0.description", "Data Plane"),
					resource.TestCheckResourceAttr("megaport_mve.mve", "vnics.1.description", "Control Plane"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "product_uid"),
					waitForProvisioningStatus("megaport_mve.mve"),
					func(s *terraform.State) error {
						rs, ok := s.RootModule().Resources["megaport_mve.mve"]
						if !ok {
							return fmt.Errorf("megaport_mve.mve not found in state")
						}
						originalUID = rs.Primary.Attributes["product_uid"]
						return nil
					},
				),
			},
			// Rename both vNIC descriptions — must NOT replace.
			{
				Config: configWithVnics(twoVnicsRenamed),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("megaport_mve.mve", "vnics.0.description", "Data Plane Renamed"),
					resource.TestCheckResourceAttr("megaport_mve.mve", "vnics.1.description", "Control Plane Renamed"),
					func(s *terraform.State) error {
						rs, ok := s.RootModule().Resources["megaport_mve.mve"]
						if !ok {
							return fmt.Errorf("megaport_mve.mve not found in state")
						}
						if originalUID == "" {
							return fmt.Errorf("originalUID was not captured in step 1")
						}
						postRenameUID := rs.Primary.Attributes["product_uid"]
						if postRenameUID != originalUID {
							return fmt.Errorf("MVE was replaced (product_uid changed) when only vNIC descriptions changed; want in-place update. before=%s after=%s", originalUID, postRenameUID)
						}
						return nil
					},
				),
			},
			// Plan-only to confirm no drift after the in-place update.
			{
				Config:   configWithVnics(twoVnicsRenamed),
				PlanOnly: true,
			},
			// Add a vNIC: the plan must replace the MVE. Plan-only, so the test
			// never needs room for a second MVE at the location.
			{
				Config:             configWithVnics(threeVnics),
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("megaport_mve.mve", plancheck.ResourceActionReplace),
					},
				},
			},
		},
	})
}

func TestAccMegaportMVEFortinet_Basic(t *testing.T) {
	t.Parallel()
	defer acquireAccTestSlot(t)()
	sshPublicKey := mveTestSSHPublicKey(t)
	locationID, imageID, _ := findMVEFortinetTestLocation(t)
	mveName := RandomTestName()
	mveNameNew := RandomTestName()
	costCentre := RandomTestName()
	costCentreNew := RandomTestName()
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: providerConfig + fmt.Sprintf(`
				data "megaport_location" "test_location" {
					id = %d
				}

				data "megaport_mve_images" "fortinet" {
					vendor_filter = "Fortinet"
					id_filter     = %d
				}

				resource "megaport_mve" "mve" {
					product_name         = "%s"
					location_id          = data.megaport_location.test_location.id
					contract_term_months = 1
					cost_centre          = "%s"
					diversity_zone       = "red"

					resource_tags = {
						"key1" = "value1"
						"key2" = "value2"
					}

					vendor_config = {
						vendor         = "fortinet"
						product_size   = "MEDIUM"
						mve_label      = "MVE 4/16"
						image_id       = data.megaport_mve_images.fortinet.mve_images.0.id
						ssh_public_key = "%s"
					}

					vnics = [
						{ description = "Data Plane" },
						{ description = "Control Plane" },
						{ description = "Management Plane" },
						{ description = "Extra Plane" },
					]
				}`, locationID, imageID, mveName, costCentre, sshPublicKey),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("megaport_mve.mve", "product_name", mveName),
					resource.TestCheckResourceAttr("megaport_mve.mve", "cost_centre", costCentre),
					resource.TestCheckResourceAttr("megaport_mve.mve", "product_type", "MVE"),
					resource.TestCheckResourceAttr("megaport_mve.mve", "contract_term_months", "1"),
					resource.TestCheckResourceAttr("megaport_mve.mve", "vendor", "FORTINET"),
					resource.TestCheckResourceAttr("megaport_mve.mve", "mve_size", "MEDIUM"),
					resource.TestCheckResourceAttr("megaport_mve.mve", "resource_tags.key1", "value1"),
					resource.TestCheckResourceAttr("megaport_mve.mve", "resource_tags.key2", "value2"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "product_uid"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "product_id"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "provisioning_status"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "create_date"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "created_by"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "market"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "location_id"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "company_uid"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "company_name"),
					resource.TestCheckResourceAttr("megaport_mve.mve", "diversity_zone", "red"),
				),
			},
			// ImportState testing
			{
				ResourceName:                         "megaport_mve.mve",
				ImportState:                          true,
				ImportStateVerify:                    true,
				ImportStateVerifyIdentifierAttribute: "product_uid",
				ImportStateIdFunc: func(state *terraform.State) (string, error) {
					resourceName := "megaport_mve.mve"
					var rawState map[string]string
					for _, m := range state.Modules {
						if len(m.Resources) > 0 {
							if v, ok := m.Resources[resourceName]; ok {
								rawState = v.Primary.Attributes
							}
						}
					}
					return rawState["product_uid"], nil
				},
				ImportStateVerifyIgnore: []string{"last_updated", "contract_start_date", "contract_end_date", "live_date", "resources", "vendor_config", "provisioning_status"},
			},
			// Update Testing
			{
				Config: providerConfig + fmt.Sprintf(`
				data "megaport_location" "test_location" {
					id = %d
				}

				data "megaport_mve_images" "fortinet" {
					vendor_filter = "Fortinet"
					id_filter     = %d
				}

				resource "megaport_mve" "mve" {
					product_name         = "%s"
					location_id          = data.megaport_location.test_location.id
					contract_term_months = 1
					cost_centre          = "%s"
					diversity_zone       = "red"

					resource_tags = {
						"key1updated" = "value1updated"
						"key2updated" = "value2updated"
					}

					vendor_config = {
						vendor         = "fortinet"
						product_size   = "MEDIUM"
						mve_label      = "MVE 4/16"
						image_id       = data.megaport_mve_images.fortinet.mve_images.0.id
						ssh_public_key = "%s"
					}

					vnics = [
						{ description = "Data Plane" },
						{ description = "Control Plane" },
						{ description = "Management Plane" },
						{ description = "Extra Plane" },
					]
				}`, locationID, imageID, mveNameNew, costCentreNew, sshPublicKey),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("megaport_mve.mve", "product_name", mveNameNew),
					resource.TestCheckResourceAttr("megaport_mve.mve", "cost_centre", costCentreNew),
					resource.TestCheckResourceAttr("megaport_mve.mve", "product_type", "MVE"),
					resource.TestCheckResourceAttr("megaport_mve.mve", "contract_term_months", "1"),
					resource.TestCheckResourceAttr("megaport_mve.mve", "vendor", "FORTINET"),
					resource.TestCheckResourceAttr("megaport_mve.mve", "mve_size", "MEDIUM"),
					resource.TestCheckResourceAttr("megaport_mve.mve", "resource_tags.key1updated", "value1updated"),
					resource.TestCheckResourceAttr("megaport_mve.mve", "resource_tags.key2updated", "value2updated"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "product_uid"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "product_id"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "provisioning_status"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "create_date"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "created_by"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "market"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "location_id"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "company_uid"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "company_name"),
					resource.TestCheckResourceAttr("megaport_mve.mve", "diversity_zone", "red"),
				),
			},
			// ImportState testing after the update
			{
				ResourceName:                         "megaport_mve.mve",
				ImportState:                          true,
				ImportStateVerify:                    true,
				ImportStateVerifyIdentifierAttribute: "product_uid",
				ImportStateIdFunc: func(state *terraform.State) (string, error) {
					resourceName := "megaport_mve.mve"
					var rawState map[string]string
					for _, m := range state.Modules {
						if len(m.Resources) > 0 {
							if v, ok := m.Resources[resourceName]; ok {
								rawState = v.Primary.Attributes
							}
						}
					}
					return rawState["product_uid"], nil
				},
				ImportStateVerifyIgnore: []string{"last_updated", "contract_start_date", "contract_end_date", "live_date", "resources", "vendor_config", "provisioning_status"},
			},
		},
	})
}

func TestAccMegaportMVEImport_WithLifecycleIgnoreChanges(t *testing.T) {
	t.Parallel()
	defer acquireAccTestSlot(t)()
	locationID, _ := findMVETestLocation(t, 2)
	mveName := RandomTestName()
	mveKey := RandomTestName()
	costCentre := RandomTestName()

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			// First create a standard MVE
			{
				Config: providerConfig + fmt.Sprintf(`
                data "megaport_location" "test_location" {
                    id = %d
                }

                data "megaport_mve_images" "aruba" {
                      vendor_filter = "Aruba"
                      id_filter = %d
                }

                resource "megaport_mve" "import_test" {
                    product_name  = "%s"
                    location_id = data.megaport_location.test_location.id
                    contract_term_months = 1
                    cost_centre = "%s"
                    diversity_zone = "red"

                    vendor_config = {
                        vendor = "aruba"
                        product_size = "SMALL"
                        mve_label = "MVE Import Test"
                        image_id = data.megaport_mve_images.aruba.mve_images.0.id
                        account_name = "%s"
                        account_key = "%s"
                        system_tag = "Preconfiguration-aruba-test-1"
                    }

                    vnics = [{
                        description = "Data Plane"
                    },
                    {
                        description = "Control Plane"
                    }]
                }`, locationID, MVEArubaImageID, mveName, costCentre, mveName, mveKey),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("megaport_mve.import_test", "product_name", mveName),
				),
			},
			// ImportState testing using the standard pattern
			{
				ResourceName:                         "megaport_mve.import_test",
				ImportState:                          true,
				ImportStateVerify:                    true,
				ImportStateVerifyIdentifierAttribute: "product_uid",
				ImportStateIdFunc: func(state *terraform.State) (string, error) {
					resourceName := "megaport_mve.import_test"
					var rawState map[string]string
					for _, m := range state.Modules {
						if len(m.Resources) > 0 {
							if v, ok := m.Resources[resourceName]; ok {
								rawState = v.Primary.Attributes
							}
						}
					}
					return rawState["product_uid"], nil
				},
				ImportStateVerifyIgnore: []string{"last_updated", "contract_start_date", "contract_end_date", "live_date", "vendor_config", "resources", "provisioning_status"},
			},
			// Test a modification with lifecycle.ignore_changes
			{
				Config: providerConfig + fmt.Sprintf(`
                data "megaport_location" "test_location" {
                    id = %d
                }

                data "megaport_mve_images" "aruba" {
                      vendor_filter = "Aruba"
                      id_filter = %d
                }

                resource "megaport_mve" "import_test" {
                    product_name  = "%s-updated"
                    location_id = data.megaport_location.test_location.id
                    contract_term_months = 1
                    cost_centre = "%s-updated"
                    diversity_zone = "red"

                    vendor_config = {
                        vendor = "aruba"
                        product_size = "SMALL"
                        mve_label = "MVE Import Test"
                        image_id = data.megaport_mve_images.aruba.mve_images.0.id
                        account_name = "%s"
                        account_key = "%s"
                        system_tag = "Preconfiguration-aruba-test-1"
                    }

                    vnics = [{
                        description = "Data Plane"
                    },
                    {
                        description = "Control Plane"
                    }]

                    lifecycle {
                        ignore_changes = [vendor_config]
                    }
                }`, locationID, MVEArubaImageID, mveName, costCentre, mveName, mveKey),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("megaport_mve.import_test", "product_name", mveName+"-updated"),
					resource.TestCheckResourceAttr("megaport_mve.import_test", "cost_centre", costCentre+"-updated"),
					resource.TestCheckResourceAttrSet("megaport_mve.import_test", "product_uid"),
				),
			},
		},
	})
}

// TestAccMegaportMVECisco_Basic exercises Cisco FTDv MVE provisioning end-to-end.
// The test uses manage_locally=true so no FMC details are required.
// Required fields per the Megaport API: adminPassword (see mveTestCiscoAdminPassword) and manageLocally.
// Cisco Firewall does not support the "MVE 2/8" size; "MVE 4/16" (MEDIUM) is used.
// The Cisco Firewall requires at least 4 vNICs.
func TestAccMegaportMVECisco_Basic(t *testing.T) {
	t.Parallel()
	defer acquireAccTestSlot(t)()
	locationID, imageID, _ := findMVECiscoTestLocation(t)
	mveName := RandomTestName()
	mveNameNew := RandomTestName()
	costCentre := RandomTestName()
	costCentreNew := RandomTestName()
	// Generate once and reuse across create + update steps so the second
	// apply doesn't show a vendor_config diff (the value is write-only and
	// not stored in state, but reusing it keeps the test config readable).
	adminPassword := mveTestCiscoAdminPassword(t)
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: providerConfig + fmt.Sprintf(`
				data "megaport_location" "test_location" {
					id = %d
				}

				data "megaport_mve_images" "cisco" {
					vendor_filter = "Cisco"
					id_filter     = %d
				}

				resource "megaport_mve" "mve" {
					product_name         = "%s"
					location_id          = data.megaport_location.test_location.id
					contract_term_months = 1
					cost_centre          = "%s"
					diversity_zone       = "red"

					vendor_config = {
						vendor         = "cisco"
						product_size   = "MEDIUM"
						mve_label      = "MVE 4/16"
						image_id       = data.megaport_mve_images.cisco.mve_images.0.id
						manage_locally = true
						admin_password = "%s"
					}

					vnics = [
						{ description = "Data Plane" },
						{ description = "Control Plane" },
						{ description = "Management Plane" },
						{ description = "HA Plane" },
					]
				}`, locationID, imageID, mveName, costCentre, adminPassword),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("megaport_mve.mve", "product_name", mveName),
					resource.TestCheckResourceAttr("megaport_mve.mve", "cost_centre", costCentre),
					resource.TestCheckResourceAttr("megaport_mve.mve", "product_type", "MVE"),
					resource.TestCheckResourceAttr("megaport_mve.mve", "contract_term_months", "1"),
					resource.TestCheckResourceAttr("megaport_mve.mve", "vendor", "CISCO"),
					resource.TestCheckResourceAttr("megaport_mve.mve", "diversity_zone", "red"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "mve_size"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "product_uid"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "product_id"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "provisioning_status"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "create_date"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "created_by"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "market"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "location_id"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "company_uid"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "company_name"),
				),
			},
			// ImportState testing
			{
				ResourceName:                         "megaport_mve.mve",
				ImportState:                          true,
				ImportStateVerify:                    true,
				ImportStateVerifyIdentifierAttribute: "product_uid",
				ImportStateIdFunc: func(state *terraform.State) (string, error) {
					resourceName := "megaport_mve.mve"
					var rawState map[string]string
					for _, m := range state.Modules {
						if len(m.Resources) > 0 {
							if v, ok := m.Resources[resourceName]; ok {
								rawState = v.Primary.Attributes
							}
						}
					}
					return rawState["product_uid"], nil
				},
				ImportStateVerifyIgnore: []string{"last_updated", "contract_start_date", "contract_end_date", "live_date", "vendor_config", "resources", "provisioning_status"},
			},
			// Update: rename and change cost centre.
			{
				Config: providerConfig + fmt.Sprintf(`
				data "megaport_location" "test_location" {
					id = %d
				}

				data "megaport_mve_images" "cisco" {
					vendor_filter = "Cisco"
					id_filter     = %d
				}

				resource "megaport_mve" "mve" {
					product_name         = "%s"
					location_id          = data.megaport_location.test_location.id
					contract_term_months = 1
					cost_centre          = "%s"
					diversity_zone       = "red"

					vendor_config = {
						vendor         = "cisco"
						product_size   = "MEDIUM"
						mve_label      = "MVE 4/16"
						image_id       = data.megaport_mve_images.cisco.mve_images.0.id
						manage_locally = true
						admin_password = "%s"
					}

					vnics = [
						{ description = "Data Plane" },
						{ description = "Control Plane" },
						{ description = "Management Plane" },
						{ description = "HA Plane" },
					]
				}`, locationID, imageID, mveNameNew, costCentreNew, adminPassword),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("megaport_mve.mve", "product_name", mveNameNew),
					resource.TestCheckResourceAttr("megaport_mve.mve", "cost_centre", costCentreNew),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "product_uid"),
				),
			},
		},
	})
}

// TestAccMegaportMVEPaloAlto_Basic exercises Palo Alto VM-Series MVE provisioning
// end-to-end. Required fields per the Megaport API: adminPasswordHash (sha256crypt
// format) and sshPublicKey (RSA 2048 bit). The SSH key is generated freshly per
// test run via mveTestSSHPublicKey — no external setup needed.
func TestAccMegaportMVEPaloAlto_Basic(t *testing.T) {
	t.Parallel()
	defer acquireAccTestSlot(t)()
	sshPublicKey := mveTestSSHPublicKey(t)
	locationID, imageID, _ := findMVEPaloAltoTestLocation(t)
	mveName := RandomTestName()
	mveNameNew := RandomTestName()
	costCentre := RandomTestName()
	costCentreNew := RandomTestName()
	// Generate once and reuse across create + update steps. admin_password_hash
	// is stored in state (not write-only), so using different values would
	// trigger an unintended vendor_config replace on the update step.
	adminPasswordHash := mveTestPaloAltoAdminPasswordHash(t)
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: providerConfig + fmt.Sprintf(`
				data "megaport_location" "test_location" {
					id = %d
				}

				data "megaport_mve_images" "palo_alto" {
					vendor_filter = "Palo Alto"
					id_filter     = %d
				}

				resource "megaport_mve" "mve" {
					product_name         = "%s"
					location_id          = data.megaport_location.test_location.id
					contract_term_months = 1
					cost_centre          = "%s"
					diversity_zone       = "red"

					vendor_config = {
						vendor              = "palo_alto"
						product_size        = "MEDIUM"
						mve_label           = "MVE 4/16"
						image_id            = data.megaport_mve_images.palo_alto.mve_images.0.id
						admin_password_hash = "%s"
						ssh_public_key      = "%s"
					}

					vnics = [
						{ description = "Management" },
						{ description = "Data" },
					]
				}`, locationID, imageID, mveName, costCentre, adminPasswordHash, sshPublicKey),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("megaport_mve.mve", "product_name", mveName),
					resource.TestCheckResourceAttr("megaport_mve.mve", "cost_centre", costCentre),
					resource.TestCheckResourceAttr("megaport_mve.mve", "product_type", "MVE"),
					resource.TestCheckResourceAttr("megaport_mve.mve", "contract_term_months", "1"),
					resource.TestCheckResourceAttr("megaport_mve.mve", "vendor", "PALO_ALTO"),
					resource.TestCheckResourceAttr("megaport_mve.mve", "diversity_zone", "red"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "mve_size"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "product_uid"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "product_id"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "provisioning_status"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "create_date"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "created_by"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "market"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "location_id"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "company_uid"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "company_name"),
				),
			},
			// ImportState testing
			{
				ResourceName:                         "megaport_mve.mve",
				ImportState:                          true,
				ImportStateVerify:                    true,
				ImportStateVerifyIdentifierAttribute: "product_uid",
				ImportStateIdFunc: func(state *terraform.State) (string, error) {
					resourceName := "megaport_mve.mve"
					var rawState map[string]string
					for _, m := range state.Modules {
						if len(m.Resources) > 0 {
							if v, ok := m.Resources[resourceName]; ok {
								rawState = v.Primary.Attributes
							}
						}
					}
					return rawState["product_uid"], nil
				},
				ImportStateVerifyIgnore: []string{"last_updated", "contract_start_date", "contract_end_date", "live_date", "vendor_config", "resources", "provisioning_status"},
			},
			// Update: rename and change cost centre.
			{
				Config: providerConfig + fmt.Sprintf(`
				data "megaport_location" "test_location" {
					id = %d
				}

				data "megaport_mve_images" "palo_alto" {
					vendor_filter = "Palo Alto"
					id_filter     = %d
				}

				resource "megaport_mve" "mve" {
					product_name         = "%s"
					location_id          = data.megaport_location.test_location.id
					contract_term_months = 1
					cost_centre          = "%s"
					diversity_zone       = "red"

					vendor_config = {
						vendor              = "palo_alto"
						product_size        = "MEDIUM"
						mve_label           = "MVE 4/16"
						image_id            = data.megaport_mve_images.palo_alto.mve_images.0.id
						admin_password_hash = "%s"
						ssh_public_key      = "%s"
					}

					vnics = [
						{ description = "Management" },
						{ description = "Data" },
					]
				}`, locationID, imageID, mveNameNew, costCentreNew, adminPasswordHash, sshPublicKey),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("megaport_mve.mve", "product_name", mveNameNew),
					resource.TestCheckResourceAttr("megaport_mve.mve", "cost_centre", costCentreNew),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "product_uid"),
				),
			},
		},
	})
}

// checkMVEComputedPresent asserts every attribute in mveComputedWithoutModifier
// is in state. An MVE with no live date reads back an empty one, so presence is
// the check here, not a non-empty value. TestCheckResourceAttrSet rejects both.
func checkMVEComputedPresent(name string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		rs, ok := s.RootModule().Resources[name]
		if !ok {
			return fmt.Errorf("%s not found in state", name)
		}
		for _, attribute := range mveComputedWithoutModifier {
			if _, ok := rs.Primary.Attributes[attribute]; !ok {
				return fmt.Errorf("%s: %s is missing from state", name, attribute)
			}
		}
		return nil
	}
}

// An MVE that drops the vnics attribute has to plan clean afterwards, with no
// lifecycle block in the configuration.
func TestAccMegaportMVEAruba_VnicsRemoval(t *testing.T) {
	t.Parallel()
	defer acquireAccTestSlot(t)()
	locationID, _ := findMVETestLocation(t, 2)
	mveName := RandomTestName()
	mveNameRenamed := RandomTestName()
	mveKey := RandomTestName()

	config := func(name, vnics string) string {
		return providerConfig + fmt.Sprintf(`
	data "megaport_location" "test_location" {
		id = %d
	}

	data "megaport_mve_images" "aruba" {
		vendor_filter = "Aruba"
		id_filter     = %d
	}

	resource "megaport_mve" "mve" {
		product_name         = "%s"
		location_id          = data.megaport_location.test_location.id
		contract_term_months = 1
		diversity_zone       = "red"

		vendor_config = {
			vendor       = "aruba"
			product_size = "SMALL"
			mve_label    = "MVE 2/8"
			image_id     = data.megaport_mve_images.aruba.mve_images.0.id
			account_name = "%s"
			account_key  = "%s"
			system_tag   = "Preconfiguration-aruba-test-1"
		}
%s
	}
	`, locationID, MVEArubaImageID, name, mveName, mveKey, vnics)
	}

	withVnics := config(mveName, `
		vnics = [
			{
				description = "Data Plane"
			},
			{
				description = "Control Plane"
			}
		]`)

	// The migrated configuration. No vnics, no lifecycle block, and no empty
	// list either.
	migrated := func(name string) string { return config(name, "") }

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			// A create populates every computed attribute the removal plan
			// later marks unknown.
			{
				Config: withVnics,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("megaport_mve.mve", "vnics.#", "2"),
					resource.TestCheckResourceAttr("megaport_mve.mve", "vnics.0.description", "Data Plane"),
					resource.TestCheckResourceAttr("megaport_mve.mve", "vnics.1.description", "Control Plane"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "product_uid"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "provisioning_status"),
					resource.TestCheckResourceAttrSet("megaport_mve.mve", "last_updated"),
					checkMVEComputedPresent("megaport_mve.mve"),
				),
			},
			// Dropping vnics converges. The no-op action is what proves the MVE
			// keeps its product_uid: a replacement would plan as Replace. The
			// test framework then plans again after the apply and fails the
			// step on a non-empty plan.
			{
				Config: migrated(mveName),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("megaport_mve.mve", plancheck.ResourceActionNoop),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("megaport_mve.mve", "product_name", mveName),
					resource.TestCheckResourceAttr("megaport_mve.mve", "vnics.#", "2"),
					checkMVEComputedPresent("megaport_mve.mve"),
				),
			},
			// The next two plans stay empty as well.
			{
				Config:   migrated(mveName),
				PlanOnly: true,
			},
			{
				Config:   migrated(mveName),
				PlanOnly: true,
			},
			// A real change still refreshes the computed attributes. Pinning
			// them here would fail the apply with an inconsistent result.
			{
				Config: migrated(mveNameRenamed),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectUnknownValue("megaport_mve.mve", tfjsonpath.New("last_updated")),
						plancheck.ExpectUnknownValue("megaport_mve.mve", tfjsonpath.New("provisioning_status")),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("megaport_mve.mve", "product_name", mveNameRenamed),
					checkMVEComputedPresent("megaport_mve.mve"),
				),
			},
		},
	})
}

// mveMarketplaceVisibilityConfig renders an Aruba MVE. An empty visibility
// leaves marketplace_visibility out of the configuration.
func mveMarketplaceVisibilityConfig(locationID int, mveName, mveKey, visibility string) string {
	attr := ""
	if visibility != "" {
		attr = "marketplace_visibility = " + visibility
	}
	return providerConfig + fmt.Sprintf(`
		data "megaport_location" "test_location" {
			id = %d
		}
		data "megaport_mve_images" "aruba" {
			vendor_filter = "Aruba"
			id_filter = %d
		}
		resource "megaport_mve" "mve" {
			product_name = "%s"
			location_id = data.megaport_location.test_location.id
			contract_term_months = 1
			diversity_zone = "red"
			%s
			vendor_config = {
				vendor = "aruba"
				product_size = "SMALL"
				mve_label = "MVE 2/8"
				image_id = data.megaport_mve_images.aruba.mve_images.0.id
				account_name = "%s"
				account_key = "%s"
				system_tag = "Preconfiguration-aruba-test-1"
			}
			vnics = [
				{ description = "Data Plane" },
				{ description = "Control Plane" }
			]
		}`, locationID, MVEArubaImageID, mveName, attr, mveName, mveKey)
}

// TestAccMegaportMVEAruba_MarketplaceVisibility covers a configured value on
// create and an in-place update that does not replace the MVE.
func TestAccMegaportMVEAruba_MarketplaceVisibility(t *testing.T) {
	t.Parallel()
	defer acquireAccTestSlot(t)()
	locationID, _ := findMVETestLocation(t, 2)
	mveName := RandomTestName()
	mveKey := RandomTestName()

	var originalUID string

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: mveMarketplaceVisibilityConfig(locationID, mveName, mveKey, "true"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("megaport_mve.mve", "marketplace_visibility", "true"),
					waitForProvisioningStatus("megaport_mve.mve"),
					func(s *terraform.State) error {
						rs, ok := s.RootModule().Resources["megaport_mve.mve"]
						if !ok {
							return fmt.Errorf("megaport_mve.mve not found in state")
						}
						originalUID = rs.Primary.Attributes["product_uid"]
						return nil
					},
				),
			},
			// Plan-only to confirm no drift after create.
			{
				Config:   mveMarketplaceVisibilityConfig(locationID, mveName, mveKey, "true"),
				PlanOnly: true,
			},
			// Changing the value must update in place.
			{
				Config: mveMarketplaceVisibilityConfig(locationID, mveName, mveKey, "false"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("megaport_mve.mve", plancheck.ResourceActionUpdate),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("megaport_mve.mve", "marketplace_visibility", "false"),
					func(s *terraform.State) error {
						rs, ok := s.RootModule().Resources["megaport_mve.mve"]
						if !ok {
							return fmt.Errorf("megaport_mve.mve not found in state")
						}
						if rs.Primary.Attributes["product_uid"] != originalUID {
							return fmt.Errorf("MVE was replaced when only marketplace_visibility changed. before=%s after=%s", originalUID, rs.Primary.Attributes["product_uid"])
						}
						return nil
					},
				),
			},
			// Plan-only to confirm no drift after the in-place update.
			{
				Config:   mveMarketplaceVisibilityConfig(locationID, mveName, mveKey, "false"),
				PlanOnly: true,
			},
		},
	})
}

// TestAccMegaportMVEAruba_MarketplaceVisibilityUnset covers an MVE ordered
// without the attribute. State records the API's value and the next plan is empty.
func TestAccMegaportMVEAruba_MarketplaceVisibilityUnset(t *testing.T) {
	t.Parallel()
	defer acquireAccTestSlot(t)()
	locationID, _ := findMVETestLocation(t, 2)
	mveName := RandomTestName()
	mveKey := RandomTestName()

	config := mveMarketplaceVisibilityConfig(locationID, mveName, mveKey, "")

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("megaport_mve.mve", "marketplace_visibility", "false"),
				),
			},
			// Plan-only to confirm no drift after create.
			{
				Config:   config,
				PlanOnly: true,
			},
		},
	})
}
