resource "megaport_ip_address" "example" {
  product_name = "Megaport IP Address Example"
  metro_id     = 1
  ip_family    = "IPV4"
  mask_length  = 29

  contract_term_months = 12

  resource_tags = {
    environment = "production"
  }
}
