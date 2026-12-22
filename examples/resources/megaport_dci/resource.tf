resource "megaport_dci" "dci" {
  name                 = "Megaport DCI Example"
  a_end_location_id    = 6
  b_end_location_id    = 3
  a_end_diversity_zone = "red"
  b_end_diversity_zone = "blue"
  speed                = 10000
  contract_term_months = 12
  auto_renew           = true
  cost_centre          = "Megaport DCI Example"
}
