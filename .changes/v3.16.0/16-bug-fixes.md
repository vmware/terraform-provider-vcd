* NSX-V `vcd_lb_*`, `vcd_nsxv_firewall_rule`, `vcd_nsxv_dnat` and `vcd_nsxv_snat` resources that were
  deleted outside Terraform are now removed from state instead of failing every plan. Other errors,
  such as an HTTP 503 from VCD, are reported and leave the state untouched ([#16](https://github.com/schubergphilis/terraform-provider-vcd/pull/16))
* `vcd_edgegateway` is no longer removed from state when VCD returns a transient error while it is
  read, and an update now fails when the edge gateway cannot be retrieved instead of reporting
  success ([#16](https://github.com/schubergphilis/terraform-provider-vcd/pull/16))
* Fix a provider crash when updating an NSX-V firewall rule or load balancer object whose
  configuration cannot be converted, and when reading `vcd_edgegateway_vpn` on an edge gateway
  without IPsec VPN configuration ([#16](https://github.com/schubergphilis/terraform-provider-vcd/pull/16))
