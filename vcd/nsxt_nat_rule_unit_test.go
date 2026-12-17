//go:build unit || ALL

package vcd

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/hashicorp/terraform-plugin-sdk/v2/terraform"
	"github.com/vmware/go-vcloud-director/v3/types/v56"
)

func TestNsxtNatRulePolicyBasedVpnMode(t *testing.T) {
	resource := resourceVcdNsxtNatRule()
	for _, ruleType := range []string{"DNAT", "NO_DNAT"} {
		for _, mode := range []string{"MATCH", "BYPASS"} {
			t.Run(ruleType+"/"+mode, func(t *testing.T) {
				cfg := map[string]interface{}{
					"name": "example", "edge_gateway_id": "edge", "rule_type": ruleType,
					"policy_based_vpn_mode": mode, "firewall_match": "MATCH_INTERNAL_ADDRESS",
				}
				d := schema.TestResourceDataRaw(t, resource.Schema, cfg)
				rule, err := getNsxtNatType(d, nil)
				if err != nil {
					t.Fatal(err)
				}
				if rule.PolicyBasedVpnMode != mode || rule.FirewallMatch != "MATCH_INTERNAL_ADDRESS" {
					t.Fatalf("unexpected request: %+v", rule)
				}
				for _, s := range []*schema.Resource{resource, datasourceVcdNsxtNatRule()} {
					state := schema.TestResourceDataRaw(t, s.Schema, map[string]interface{}{})
					if err := setNsxtNatRuleData(rule, state, nil); err != nil {
						t.Fatal(err)
					}
					if got := state.Get("policy_based_vpn_mode"); got != mode {
						t.Errorf("read %q, want %q", got, mode)
					}
				}
			})
		}
	}
}

func TestNsxtNatRulePolicyBasedVpnModePlan(t *testing.T) {
	resource := resourceVcdNsxtNatRule()
	for _, ruleType := range []string{"DNAT", "NO_DNAT", "SNAT", "NO_SNAT", "REFLEXIVE"} {
		t.Run(ruleType, func(t *testing.T) {
			cfg := map[string]interface{}{"name": "example", "edge_gateway_id": "edge", "rule_type": ruleType}
			if _, err := resource.Diff(context.Background(), nil, terraform.NewResourceConfigRaw(cfg), nil); err != nil {
				t.Fatalf("omitted: %v", err)
			}
			cfg["policy_based_vpn_mode"] = "MATCH"
			_, err := resource.Diff(context.Background(), nil, terraform.NewResourceConfigRaw(cfg), nil)
			allowed := ruleType == "DNAT" || ruleType == "NO_DNAT"
			if (err == nil) != allowed {
				t.Errorf("unexpected plan result: %v", err)
			}
		})
	}
	field := resource.Schema["policy_based_vpn_mode"]
	if _, errors := field.ValidateFunc("invalid", "policy_based_vpn_mode"); len(errors) == 0 {
		t.Error("invalid mode accepted")
	}
}

func TestNsxtNatRulePolicyBasedVpnModeImport(t *testing.T) {
	resource := resourceVcdNsxtNatRule()
	cfg := map[string]interface{}{"name": "example", "edge_gateway_id": "edge", "rule_type": "DNAT"}
	d := schema.TestResourceDataRaw(t, resource.Schema, cfg)
	d.SetId("nat")
	if err := setNsxtNatRuleData(&types.NsxtNatRule{Name: "example", Type: "DNAT", Enabled: true, PolicyBasedVpnMode: "MATCH"}, d, nil); err != nil {
		t.Fatal(err)
	}
	state := d.State()
	for _, mode := range []string{"", "MATCH", "BYPASS"} {
		if mode != "" {
			cfg["policy_based_vpn_mode"] = mode
		}
		diff, err := resource.Diff(context.Background(), state, terraform.NewResourceConfigRaw(cfg), nil)
		if err != nil {
			t.Fatal(err)
		}
		if mode != "BYPASS" {
			if !diff.Empty() {
				t.Errorf("unexpected diff for mode %q: %v", mode, diff)
			}
		} else if diff.Empty() || diff.RequiresNew() || diff.Attributes["policy_based_vpn_mode"] == nil {
			t.Errorf("expected in-place change: %v", diff)
		}
	}
}
