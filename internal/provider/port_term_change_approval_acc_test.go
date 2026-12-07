package provider

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	megaport "github.com/megaport/megaportgo"
)

// TestAccMegaportSinglePort_TermChangeApproval raises a port term with the
// managed account's own key, which the stack holds for partner approval.
// It checks the plan stays clean while pending, then after an approve and a reject.
func TestAccMegaportSinglePort_TermChangeApproval(t *testing.T) {
	managedAccountUID := os.Getenv("MEGAPORT_TEST_MANAGED_ACCOUNT_UID")
	managedAccessKey := os.Getenv("MEGAPORT_TEST_MANAGED_ACCESS_KEY")
	managedSecretKey := os.Getenv("MEGAPORT_TEST_MANAGED_SECRET_KEY")
	if managedAccountUID == "" || managedAccessKey == "" || managedSecretKey == "" {
		t.Skip("managed account UID and key not set")
	}

	defer acquireAccTestSlot(t)()
	ctx := context.Background()

	managed := newApprovalTestClient(t, managedAccessKey, managedSecretKey)
	partner, err := getTestClient()
	if err != nil {
		t.Fatal(err)
	}

	locationID, _ := findPortTestLocation(t, 1000)
	portName := RandomTestName()
	managedProvider := fmt.Sprintf(`
provider "megaport" {
  environment           = "staging"
  access_key            = "%s"
  secret_key            = "%s"
  accept_purchase_terms = true
}
`, managedAccessKey, managedSecretKey)
	port := func(term int) string {
		return fmt.Sprintf(`
data "megaport_location" "test_location" {
  id = %d
}
resource "megaport_port" "port" {
  product_name           = "%s"
  port_speed             = 1000
  location_id            = data.megaport_location.test_location.id
  contract_term_months   = %d
  marketplace_visibility = false
}`, locationID, portName, term)
	}

	var portUID string
	savePortUID := func(s *terraform.State) error {
		portUID = s.RootModule().Resources["megaport_port.port"].Primary.Attributes["product_uid"]
		return nil
	}
	waitLive := func(*terraform.State) error {
		deadline := time.Now().Add(20 * time.Minute)
		for time.Now().Before(deadline) {
			p, err := managed.PortService.GetPort(ctx, portUID)
			if err != nil {
				return err
			}
			if p.ProvisioningStatus == "LIVE" {
				return nil
			}
			time.Sleep(5 * time.Second)
		}
		return fmt.Errorf("port %s did not reach LIVE", portUID)
	}
	act := func(action, comment string) func() {
		return func() {
			p, err := managed.PortService.GetPort(ctx, portUID)
			if err != nil {
				t.Fatal(err)
			}
			status := megaport.OrderApprovalStatusPending
			termChange := megaport.OrderApprovalTypeTermChange
			list, err := partner.OrderApprovalService.ListOrderApprovals(ctx, &megaport.ListOrderApprovalsRequest{
				Status:     &status,
				Type:       &termChange,
				ServiceIDs: []int{p.ID},
			})
			if err != nil {
				t.Fatalf("partner list approvals: %v", err)
			}
			if len(list.OrderApprovals) != 1 {
				t.Fatalf("partner sees %d pending term change approvals for port %d, want 1", len(list.OrderApprovals), p.ID)
			}
			// megaportgo sends `comments`, but megalith reads `comment`.
			u := partner.BaseURL.JoinPath("v3", "order_approvals", list.OrderApprovals[0].UID, action).String()
			req, err := partner.NewRequest(ctx, http.MethodPost, u, map[string]string{"comment": comment})
			if err != nil {
				t.Fatal(err)
			}
			resp, err := partner.Do(ctx, req, nil)
			if err != nil {
				t.Fatalf("partner %s: %v", action, err)
			}
			_ = resp.Body.Close()
		}
	}
	apiTermIs := func(want int) resource.TestCheckFunc {
		return func(*terraform.State) error {
			p, err := managed.PortService.GetPort(ctx, portUID)
			if err != nil {
				return err
			}
			if p.ContractTermMonths != want {
				return fmt.Errorf("API term is %d, want %d", p.ContractTermMonths, want)
			}
			return nil
		}
	}

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			// The order goes through X-Call-Context, which the approval gate skips.
			{
				Config: managedAccountProviderConfig(managedAccountUID) + port(1),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("megaport_port.port", "company_uid", managedAccountUID),
					savePortUID,
					waitLive,
				),
			},
			// The managed key's raise goes to approval. The framework fails the step on a non-empty plan after apply.
			{
				Config: managedProvider + port(12),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("megaport_port.port", "contract_term_months", "12"),
					apiTermIs(1),
				),
			},
			{
				PreConfig: act("approve", ""),
				Config:    managedProvider + port(12),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("megaport_port.port", "contract_term_months", "12"),
					apiTermIs(12),
				),
			},
			{
				Config: managedProvider + port(24),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("megaport_port.port", "contract_term_months", "24"),
					apiTermIs(12),
				),
			},
			// After the reject, the refresh reads 12 back and the plan shows the raise again.
			{
				PreConfig:          act("reject", "tf-acc rejects the raise"),
				Config:             managedProvider + port(24),
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
			// Back on X-Call-Context, so the destroy's cancel skips approval too.
			{
				Config: managedAccountProviderConfig(managedAccountUID) + port(12),
			},
		},
	})
}

func newApprovalTestClient(t *testing.T, accessKey, secretKey string) *megaport.Client {
	t.Helper()
	opts := []megaport.ClientOpt{
		megaport.WithEnvironment(megaport.EnvironmentStaging),
		megaport.WithCredentials(accessKey, secretKey),
	}
	overrides, err := clientURLOverrides()
	if err != nil {
		t.Fatal(err)
	}
	client, err := megaport.New(nil, append(opts, overrides...)...)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Authorize(context.Background()); err != nil {
		t.Fatal(err)
	}
	return client
}
