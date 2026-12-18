* `vcd_nsxt_distributed_firewall_rule` now checks after a create that the rule exists and is above
  `above_rule_id`, and removes and creates it again when another writer to the same VDC Group
  overwrote the rule list at the same time. The new rule is identified by a temporary marker in its
  description, so rules of other writers are never taken over or removed, and a rule that cannot be
  removed or configured is kept in state
  ([#8](https://github.com/schubergphilis/terraform-provider-vcd/pull/8))
