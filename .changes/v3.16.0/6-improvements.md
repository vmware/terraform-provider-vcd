* Resources `vcd_vapp_vm` and `vcd_vm` support a new field `power_cycle_on_placement_policy_change`. When it is
  `true`, a change of `placement_policy_id` powers off the VM before the change is applied, for example to move
  between hosts with a different CPU vendor, and powers it on again according to `power_on`. The field can be set
  in the same apply as the placement policy change, and respects `prevent_update_power_off`
  ([#6](https://github.com/schubergphilis/terraform-provider-vcd/pull/6))
