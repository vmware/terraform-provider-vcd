* `vcd_vapp_vm` and `vcd_vm` no longer wait the full `network_dhcp_wait_seconds` on every refresh for
  DHCP NICs that already have an IP in state. A refresh only waits briefly for guest tools to report
  the IP and keeps the known IP when nothing is reported. The known IP is not reused when the NIC's
  MAC address, network or IP allocation mode changed, and Create and Update still wait the full time
  ([#7](https://github.com/schubergphilis/terraform-provider-vcd/pull/7))
